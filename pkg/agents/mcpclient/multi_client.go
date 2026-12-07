package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
)

// Client manages an agent's MCP servers, read from a Store. It is safe to
// share across agents, and reads its store at discovery and execution time,
// so servers added at run time appear on the next run.
//
// Servers are taken in the store's order. A run may turn off or narrow any
// server not marked AlwaysOn (agents.MCPSelection). An invalid, duplicate, or
// colliding server fails only its own connector.
//
//	store, err := mcpclient.NewFileStore("./mcp.json")
//	client := mcpclient.NewClient(store, mcpclient.WithCredentials(provider))
type Client struct {
	store       Store
	only        map[string]ToolFilter
	credentials CredentialProvider
	cache       SchemaCache
}

// ClientOption configures NewClient.
type ClientOption func(*Client)

// WithCredentials supplies shared credential resolution; OAuth settings live in ServerConfig.
func WithCredentials(provider CredentialProvider) ClientOption {
	return func(c *Client) { c.credentials = provider }
}

// WithSchemaCache supplies optional shared discovery caching.
func WithSchemaCache(cache SchemaCache) ClientOption {
	return func(c *Client) { c.cache = cache }
}

// NewClient reads servers from store; a nil store has none.
func NewClient(store Store, options ...ClientOption) *Client {
	client := &Client{store: store}
	for _, option := range options {
		if option != nil {
			option(client)
		}
	}
	return client
}

// catalog is one resolved view of the definitions visible to a namespace.
type catalog struct {
	// names holds every listed server's name once, in the store's order.
	names []string
	// configs holds usable definitions by name.
	configs map[string]ServerConfig
	// invalid holds definitions that cannot be used, by name. They are
	// reported as failed connectors rather than failing the whole catalog.
	invalid map[string]error
	// owners holds each listed server's Namespace, by name.
	owners map[string]string
}

// listServerConfigs resolves one catalog before doing network I/O. A store
// failure is an error; an invalid or duplicate definition fails only its own
// connector.
func (c *Client) listServerConfigs(ctx context.Context, namespace string, runContext map[string]any) (catalog, error) {
	if err := ctx.Err(); err != nil {
		return catalog{}, err
	}
	result := catalog{configs: map[string]ServerConfig{}, invalid: map[string]error{}, owners: map[string]string{}}
	if c.store == nil {
		return result, nil
	}
	listed, err := c.store.ListServerConfigs(ctx, namespace, runContext)
	if err != nil {
		return catalog{}, fmt.Errorf("list MCP server configurations: %w", err)
	}
	for _, config := range c.picked(listed) {
		// A store never hands one namespace's servers to another.
		if config.Namespace != "" && config.Namespace != namespace {
			return catalog{}, errors.New("MCP store returned a server from another namespace")
		}
		// A name listed twice is ambiguous, whichever copy is valid.
		if _, exists := result.configs[config.Name]; exists || result.invalid[config.Name] != nil {
			delete(result.configs, config.Name)
			result.invalid[config.Name] = fmt.Errorf("duplicate MCP server %q", config.Name)
			continue
		}
		result.names = append(result.names, config.Name)
		result.owners[config.Name] = config.Namespace
		if err := validateServerConfig(config); err != nil {
			result.invalid[config.Name] = err
			continue
		}
		copy, err := cloneServerConfig(config)
		if err != nil {
			result.invalid[config.Name] = err
			continue
		}
		result.configs[config.Name] = copy
	}
	return result, nil
}

// ListedServer is one of a client's servers, as a UI offering them shows it.
type ListedServer struct {
	Name string `json:"name"`
	// AlwaysOn reports a server no run can turn off or narrow.
	AlwaysOn bool `json:"always_on"`
}

// ServerLister is an MCP client that can list the servers it has for a
// namespace without connecting to any. Client implements it.
type ServerLister interface {
	ListServers(ctx context.Context, namespace string, runContext map[string]any) ([]ListedServer, error)
}

// ListServers lists the servers the client has for namespace — the same ones
// ListTools would connect to with no selection, unusable ones included — in
// the store's order, without connecting.
func (c *Client) ListServers(ctx context.Context, namespace string, runContext map[string]any) ([]ListedServer, error) {
	resolved, err := c.listServerConfigs(ctx, namespace, runContext)
	if err != nil {
		return nil, err
	}
	servers := make([]ListedServer, 0, len(resolved.names))
	for _, name := range resolved.names {
		servers = append(servers, ListedServer{Name: name, AlwaysOn: resolved.configs[name].AlwaysOn})
	}
	return servers, nil
}

var _ ServerLister = (*Client)(nil)

// build configures a lightweight server from the current store definition.
// Network sessions and tool schemas are reused by their existing pool and cache.
func (c *Client) build(ctx context.Context, config ServerConfig) (*server, error) {
	// Build the private transport from one resolved definition.
	options := []serverOption{
		withTransport(config.Transport),
		withHeaders(config.Headers),
		withEnv(config.Env),
		withMeta(config.Meta),
		withToolPrefix(config.ToolPrefix),
		withToolFilter(config.ToolFilter),
		withApprovalRequiredTools(config.ApprovalRequiredTools...),
		withCacheTTL(time.Duration(config.CacheTTLSeconds) * time.Second),
		withDefaultCacheScope(config.DefaultCacheScope),
		withSchemaCache(c.cache),
		withDisableStandaloneSSE(config.DisableStandaloneSSE),
		func(server *server) { server.config = config },
	}
	if config.Transport == TransportStdio {
		options = append(options, withCommand(config.Command[0], config.Command[1:]...))
	}
	if config.DeferredTools != nil {
		options = append(options, withDeferredTools(*config.DeferredTools))
	}

	// A server with a provider of its own uses it; only definitions that request
	// credentials otherwise use the shared provider.
	switch {
	case config.CredentialsProvider != nil:
		options = append(options, withCredentials(config.CredentialsProvider))
	case config.UseCredentials || config.Authorization != nil:
		if c.credentials == nil {
			return nil, errors.New("MCP server requests credentials but no provider is configured")
		}
		options = append(options, withCredentials(c.credentials))
	}

	// Construction keeps no cached copy of the definition.
	return newServer(ctx, config.Name, config.Endpoint, options...)
}

// ListTools returns statuses and tools only for connectors enabled for this run.
// A store failure aborts listing; an individual connector failure does not.
func (c *Client) ListTools(ctx context.Context, namespace string, runContext map[string]any, selection ...agents.MCPSelection) ([]agents.ConnectorStatus, []agents.Tool, error) {
	// Selection is optional for direct callers and explicit for agent runs.
	var selected agents.MCPSelection
	if len(selection) > 1 {
		return nil, nil, errors.New("MCP listing accepts at most one selection")
	}
	if len(selection) == 1 {
		selected = selection[0]
	}
	resolved, err := c.listServerConfigs(ctx, namespace, runContext)
	if err != nil {
		return nil, nil, err
	}

	// Servers go in the store's order, which keeps prompts and durable
	// activity results deterministic: on a tool-name clash, the earlier keeps it.
	names := resolved.names
	statuses := make([]agents.ConnectorStatus, 0, len(names))
	tools := []agents.Tool{}
	exposed := map[string]bool{}

	// Disabled servers need no credentials, connection, or tool listing.
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		config, valid := resolved.configs[name]
		// A run may turn off any server that is not always on.
		if !config.AlwaysOn && slices.Contains(selected.Disable, name) {
			continue
		}
		if !valid {
			err := fmt.Errorf("invalid MCP server configuration: %w", resolved.invalid[name])
			logUnavailable(ctx, namespace, name, err)
			statuses = append(statuses, agents.FailedConnectorStatus(name, err))
			continue
		}

		// A misconfiguration fails only that connector.
		server, err := c.build(ctx, config)
		if err != nil {
			logUnavailable(ctx, namespace, name, err)
			statuses = append(statuses, agents.FailedConnectorStatus(name, err))
			continue
		}

		// Preserve per-connector failures as status while other connectors continue.
		listed, err := server.ListTools(ctx, namespace, runContext)
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if err != nil {
			logUnavailable(ctx, namespace, name, err)
			statuses = append(statuses, agents.FailedConnectorStatus(name, err))
			continue
		}

		// Narrow configured tools and retain the server name for execution.
		var bound []agents.Tool
		var conflict string
		claimed := map[string]bool{}
		// Like Disable, a run narrows only servers that are not always on: an
		// always-on server keeps every tool its configuration allows.
		var selection agents.MCPToolSelection
		if !config.AlwaysOn {
			selection = selected.Tools[name]
		}
		for _, tool := range listed {
			descriptor := tool.GetToolDescriptor()
			if descriptor == nil || descriptor.ToolUnion.OfFunction == nil {
				continue
			}
			original := descriptor.Name
			if original == "" {
				original = descriptor.ToolUnion.OfFunction.Name
			}
			if !selectedTool(selection, original) {
				continue
			}
			public := descriptor.ToolUnion.OfFunction.Name
			if exposed[public] || claimed[public] {
				conflict = public
				break
			}
			claimed[public] = true
			copy := *descriptor
			copy.Meta = maps.Clone(descriptor.Meta)
			copy.MCPServerName = name
			bound = append(bound, &boundTool{BaseTool: &copy, client: c})
		}

		// Tool names change upstream without a config edit, so a connector that
		// collides is dropped on its own rather than failing the run.
		if conflict != "" {
			logUnavailable(ctx, namespace, name, fmt.Errorf("tool %q conflicts with another connector", conflict))
			statuses = append(statuses, agents.FailedConnectorStatus(name, fmt.Errorf("tool %q conflicts with another connector; configure a distinct tool prefix", conflict)))
			continue
		}
		for public := range claimed {
			exposed[public] = true
		}
		tools = append(tools, bound...)
		statuses = append(statuses, agents.ConnectedConnectorStatus(name, len(bound)))
		slog.InfoContext(ctx, "MCP server ready", slog.String("server", name), slog.String("namespace", namespace), slog.Int("tools", len(bound)))
	}
	return statuses, tools, nil
}

// logUnavailable logs a server a listing could not use, and why: its run goes
// on without its tools.
func logUnavailable(ctx context.Context, namespace, name string, err error) {
	slog.WarnContext(ctx, "MCP server unavailable", slog.String("server", name), slog.String("namespace", namespace), slog.Any("error", err))
}

func selectedTool(selection agents.MCPToolSelection, name string) bool {
	return (len(selection.Include) == 0 || slices.Contains(selection.Include, "*") || slices.Contains(selection.Include, name)) && !slices.Contains(selection.Exclude, "*") && !slices.Contains(selection.Exclude, name)
}

// CallTool re-resolves the namespace's definition at execution time without serializing secrets.
// Calls use the current store configuration, including edits made after discovery.
func (c *Client) CallTool(ctx context.Context, descriptor *agents.BaseTool, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
	if descriptor == nil || descriptor.MCPServerName == "" || call == nil {
		return nil, errors.New("MCP call requires a tool with a server name and a tool call")
	}

	// Resolve the current configuration for the authoritative execution namespace.
	resolved, err := c.listServerConfigs(ctx, call.Namespace, call.RunContext)
	if err != nil {
		return nil, err
	}
	config, exists := resolved.configs[descriptor.MCPServerName]
	if !exists {
		if err := resolved.invalid[descriptor.MCPServerName]; err != nil {
			return nil, fmt.Errorf("invalid MCP server configuration: %w", err)
		}
		return nil, errors.New("MCP server is no longer configured")
	}
	server, err := c.build(ctx, config)
	if err != nil {
		return nil, err
	}

	// Every tool executes through the same configured transport.
	return server.CallToolDirect(ctx, call.RunContext, descriptor, call)
}

type boundTool struct {
	*agents.BaseTool
	client *Client
}

func (t *boundTool) Execute(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
	return t.client.CallTool(ctx, t.BaseTool, call)
}

var _ agents.MCPClient = (*Client)(nil)
