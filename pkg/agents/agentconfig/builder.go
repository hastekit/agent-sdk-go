package agentconfig

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/mcpclient"
	"github.com/hastekit/agent-sdk-go/pkg/agents/prompts"
	"github.com/hastekit/agent-sdk-go/pkg/agents/skills"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/agents/tools"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
)

// ModelResolver turns a config's model id into a provider, and is the
// allowlist: an id it does not offer is refused with an error wrapping
// ErrInvalid, so a config naming it never runs.
type ModelResolver interface {
	ResolveModel(id string) (llm.Provider, error)
}

// Models is a ModelResolver over a fixed set of models, each bound once at
// setup:
//
//	agentconfig.Models{
//		"OpenAI/gpt-4o-mini": client.Model("OpenAI/gpt-4o-mini"),
//		"Anthropic/claude-sonnet-4-5": client.Model("Anthropic/claude-sonnet-4-5"),
//	}
type Models map[string]llm.Provider

func (m Models) ResolveModel(id string) (llm.Provider, error) {
	if provider := m[id]; provider != nil {
		return provider, nil
	}
	return nil, fmt.Errorf("%w: model %q is not allowed", ErrInvalid, id)
}

// AllowModels is a ModelResolver for the allowed ids, binding each with resolve
// the first time a config uses it and reusing that provider afterwards:
//
//	agentconfig.AllowModels(func(id string) (llm.Provider, error) {
//		return client.Model(id), nil
//	}, "OpenAI/gpt-4o-mini", "OpenAI/gpt-4o")
func AllowModels(resolve func(id string) (llm.Provider, error), allowed ...string) ModelResolver {
	m := &allowedModels{resolve: resolve, allowed: map[string]bool{}, bound: map[string]llm.Provider{}}
	for _, id := range allowed {
		m.allowed[id] = true
	}
	return m
}

type allowedModels struct {
	resolve func(string) (llm.Provider, error)
	allowed map[string]bool
	mu      sync.Mutex
	bound   map[string]llm.Provider
}

func (m *allowedModels) ResolveModel(id string) (llm.Provider, error) {
	if !m.allowed[id] || m.resolve == nil {
		return nil, fmt.Errorf("%w: model %q is not allowed", ErrInvalid, id)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if provider := m.bound[id]; provider != nil {
		return provider, nil
	}
	provider, err := m.resolve(id)
	if err != nil {
		return nil, err
	}
	if provider == nil {
		return nil, fmt.Errorf("%w: model %q resolved to no provider", ErrInvalid, id)
	}
	m.bound[id] = provider
	return provider, nil
}

// Runtime runs config-built agents durably, through one generic workflow that
// takes a Snapshot as input. sdk.TemporalRuntime and sdk.RestateRuntime
// implement it. The Builder binds each agent it builds to the runtime's run
// for that agent's snapshot, through the plain agents.AgentOptions.Runtime
// field.
type Runtime interface {
	// StreamBroker is the broker the workflows publish on, which agents built
	// for this runtime must stream from.
	StreamBroker() agents.StreamBroker
	// Bind returns the runtime that runs snapshot.
	Bind(snapshot *Snapshot) agents.Runtime
}

// Dependencies are what configs choose among, held in code. Only Models is
// required. Where configs are stored is the Registry's concern, not the
// Builder's: a Builder only builds the snapshots it is handed, so durable
// workers, which take each run's snapshot as input, never read a store.
type Dependencies struct {
	// Models allowlists the model ids configs may name.
	Models ModelResolver

	// Skills is the whole catalog configs pick skills from, such as a
	// skills.FSStore. Each agent sees only its picks, always on.
	Skills skills.Store

	// MCP is the whole catalog configs pick MCP servers from: global ones and
	// each namespace's own. Each agent sees only its picks, through
	// mcpclient.Client.Only, sharing the client's credentials and caches.
	MCP *mcpclient.Client

	// Tools is the catalog configs pick tools from, by key. A catalog tool is
	// shared by every agent that names it, so it must be safe for concurrent
	// calls. A catalog tool may be an agents.BackgroundTool: locally its task
	// is waited on in process; durable runtimes wait in a workflow or service
	// of their own, found by the same key, and deliver into the task's
	// snapshot.
	Tools map[string]agents.Tool

	// History persists every config-built agent's conversations. Nil keeps
	// them in memory, shared by every agent the Builder builds.
	History *history.CommonConversationManager

	// Middlewares wrap every config-built agent's model, tool, history and
	// prompt calls.
	Middlewares []agents.Middleware

	// ClientTools configures how runs wait for tools the client runs itself.
	ClientTools agents.ClientToolOptions

	// PromptOptions render every Instruction. Nil uses
	// prompts.WithResolver(prompts.DefaultResolvers()...).
	PromptOptions []prompts.PromptOption

	// StreamBroker is the broker local runs stream on. A durable Runtime
	// supplies its own; nil without one uses an in-memory broker.
	StreamBroker agents.StreamBroker

	// Runtime runs built agents durably. Nil runs them in process.
	Runtime Runtime
}

// Builder turns snapshots into plain agents.Agent values from code-side
// Dependencies. It looks nothing up by name: a Registry resolves the snapshot
// and hands it over. Building is plain construction, so nothing is cached. It
// is safe for concurrent use.
//
// Durable workers use the same Builder to rebuild each dependency from the
// part of a config an activity carries — see Model, Tool, Prompt, SkillClient
// and MCPClient — so the worker and the caller must be given equal
// Dependencies.
type Builder struct {
	deps    Dependencies
	broker  agents.StreamBroker
	history *history.CommonConversationManager
}

// NewBuilder validates the dependencies and copies the slices and maps it is
// given, so later changes to them do not apply.
func NewBuilder(deps Dependencies) (*Builder, error) {
	if deps.Models == nil {
		return nil, errors.New("agentconfig: a ModelResolver is required")
	}
	deps.Middlewares = slices.Clone(deps.Middlewares)
	deps.PromptOptions = slices.Clone(deps.PromptOptions)
	deps.Tools = maps.Clone(deps.Tools)
	for name, tool := range deps.Tools {
		if tool == nil || tool.GetToolDescriptor() == nil {
			return nil, fmt.Errorf("agentconfig: catalog tool %q has no descriptor", name)
		}
	}

	broker := deps.StreamBroker
	if deps.Runtime != nil {
		runtimeBroker := deps.Runtime.StreamBroker()
		if runtimeBroker == nil {
			return nil, errors.New("agentconfig: the runtime has no stream broker")
		}
		if broker != nil && broker != runtimeBroker {
			return nil, errors.New("agentconfig: StreamBroker must be the runtime's broker")
		}
		broker = runtimeBroker
	}
	if broker == nil {
		broker = streambroker.NewMemoryStreamBroker()
	}

	historyManager := deps.History
	if historyManager == nil {
		historyManager = history.NewConversationManager(history.NewInMemoryConversationPersistence())
	}

	return &Builder{deps: deps, broker: broker, history: historyManager}, nil
}

// StreamBroker is the broker built agents stream on.
func (b *Builder) StreamBroker() agents.StreamBroker { return b.broker }

// History persists every built agent's conversations.
func (b *Builder) History() *history.CommonConversationManager { return b.history }

// Middlewares wrap every built agent's calls.
func (b *Builder) Middlewares() []agents.Middleware { return slices.Clone(b.deps.Middlewares) }

// ClientTools configures client-run tools for every built agent.
func (b *Builder) ClientTools() agents.ClientToolOptions { return b.deps.ClientTools }

// Build turns a snapshot into a plain agent: agents.NewAgent for every config
// in the graph, handoffs wired between them, the root bound to the durable
// Runtime when there is one.
func (b *Builder) Build(snapshot *Snapshot) (*agents.Agent, error) {
	if err := snapshot.Check(snapshot.Namespace); err != nil {
		return nil, err
	}

	built := make(map[string]*agents.Agent, len(snapshot.Agents))
	for _, name := range slices.Sorted(maps.Keys(snapshot.Agents)) {
		options, err := b.AgentOptions(snapshot.Agents[name])
		if err != nil {
			return nil, err
		}
		options.Tools = append(options.Tools, b.SubAgentTools(snapshot, name)...)
		if name == snapshot.Root && b.deps.Runtime != nil {
			options.Runtime = b.deps.Runtime.Bind(snapshot)
		}
		built[name] = agents.NewAgent(options)
	}
	// Edges after every node exists, so a cycle — a specialist that hands
	// back — wires like any other edge.
	for _, name := range slices.Sorted(maps.Keys(snapshot.Agents)) {
		for _, h := range snapshot.Agents[name].Handoffs {
			if target := built[h.Name]; target != nil {
				built[name].AddHandoffs(agents.NewHandoff(h.Name, h.Description, target))
			}
		}
	}
	return built[snapshot.Root], nil
}

// SubAgentTools are the tools that call the snapshot's agent name's sub-agents,
// in the config's order, each a tools.AgentTool named by SubAgent.ToolName —
// a tools.AsyncAgentTool, which is an agents.BackgroundTool, for an Async one.
// A call builds the sub-agent from the snapshot as it was frozen (see
// Snapshot.Sub) and runs it in the snapshot's namespace, on a thread of its
// own that shares the caller's session, on the Builder's Runtime when there is
// one: durably, in a run of its own. Durable runtimes that run tools in steps
// of their own build these there; nothing here does I/O until a call.
func (b *Builder) SubAgentTools(snapshot *Snapshot, name string) []agents.Tool {
	var result []agents.Tool
	for _, sub := range snapshot.Agents[name].SubAgents {
		target, ok := snapshot.Agents[sub.Name]
		if !ok {
			continue
		}
		// An agent listed as its own sub-agent spawns a fresh copy of itself,
		// which is not offered the tool again: copies do not nest.
		self := sub.Name == name
		description := sub.Description
		if description == "" && self {
			description = agents.SelfSpawnDescription
		}
		if description == "" {
			description = target.Description
		}
		if description == "" {
			description = "Ask " + target.Name + " to help with part of the task."
		}
		options := []tools.AgentToolOption{tools.WithoutTracing}
		mode := sub.contextMode()
		if self {
			options = append(options, tools.TopLevelOnly)
			// A fresh copy per call, as agents.AgentOptions.SelfSpawn gives
			// by default, unless the config says otherwise.
			if sub.ContextMode == "" {
				mode = tools.SubAgentContextModeNone
			}
		}
		// The shell stands in for the sub-agent, so it shares its history and
		// broker: the tool looks there for a run already going on the
		// sub-agent's thread, and an async call's wait for the run its message
		// started.
		shell := agents.NewAgent(&agents.AgentOptions{
			Name:         target.Name,
			History:      b.history,
			StreamBroker: b.broker,
			Runtime:      &subAgentRun{builder: b, snapshot: snapshot.Sub(target.Name)},
		})
		if sub.Async {
			result = append(result, tools.NewAsyncAgentTool(sub.ToolName(), description, shell, mode, options...))
			continue
		}
		result = append(result, tools.NewAgentTool(sub.ToolName(), description, shell, mode, options...))
	}
	return result
}

// SubAgentTool is the snapshot's agent name's sub-agent tool called toolName,
// as SubAgentTools builds it. Durable runtimes rebuild a sub-agent tool with it
// in the step that runs a call, or waits for an async call's task.
func (b *Builder) SubAgentTool(snapshot *Snapshot, name, toolName string) (agents.Tool, error) {
	for _, tool := range b.SubAgentTools(snapshot, name) {
		if function := tool.GetToolDescriptor().ToolUnion.OfFunction; function != nil && function.Name == toolName {
			return tool, nil
		}
	}
	return nil, fmt.Errorf("%w: %q has no sub-agent %q", ErrInvalid, name, toolName)
}

// subAgentRun is the runtime of a sub-agent tool's shell agent: it runs the
// real sub-agent in its place.
//
// It runs in the namespace its snapshot was resolved for, where its picks of
// the namespace's skills and connectors are. The rest of the run is the
// tool's, as for any sub-agent: a hidden thread of its own, parented to the
// calling thread, in the caller's group and session — so it works on the
// caller's attachments and sandbox, but not its history.
type subAgentRun struct {
	builder  *Builder
	snapshot *Snapshot
}

func (s *subAgentRun) RegisterAgent(*agents.AgentOptions) error { return nil }
func (s *subAgentRun) StreamBroker() agents.StreamBroker        { return s.builder.broker }

func (s *subAgentRun) Run(ctx context.Context, _ *agents.Agent, in *agents.AgentInput) (*agents.AgentOutput, error) {
	agent, err := s.builder.Build(s.snapshot)
	if err != nil {
		return nil, err
	}
	run := *in
	// A sub-agent runs in the namespace its snapshot was resolved for, which
	// is its caller's.
	run.Principal = in.Principal.Clone()
	if run.Principal.Namespace == "" {
		run.Principal.Namespace = s.snapshot.Namespace
	}
	if err := s.snapshot.Check(run.Principal.Namespace); err != nil {
		return nil, err
	}
	return agent.ExecuteWithoutTrace(ctx, &run)
}

// AgentOptions resolves one config's dependencies into plain options, with no
// handoffs or sub-agents: wiring those needs the whole graph. Durable runtimes
// that wrap real dependencies in their own proxies, as Restate's does, start
// from these.
func (b *Builder) AgentOptions(cfg Config) (*agents.AgentOptions, error) {
	if err := Validate(cfg); err != nil {
		return nil, err
	}
	provider, err := b.Model(cfg.Model)
	if err != nil {
		return nil, err
	}
	tools := make([]agents.Tool, 0, len(cfg.Tools))
	for _, name := range cfg.Tools {
		tool, err := b.Tool(name)
		if err != nil {
			return nil, err
		}
		tools = append(tools, tool)
	}
	copy, err := clone(cfg) // the agent keeps its own parameters
	if err != nil {
		return nil, err
	}
	output, err := cfg.OutputSchema()
	if err != nil {
		return nil, err
	}
	options := &agents.AgentOptions{
		Name:          cfg.Name,
		LLM:           provider,
		Instruction:   b.Prompt(cfg.Instruction),
		Parameters:    copy.Parameters,
		Output:        output,
		Tools:         tools,
		History:       b.history,
		Middlewares:   b.Middlewares(),
		ClientTools:   b.deps.ClientTools,
		StickyHandoff: cfg.StickyHandoff,
		StreamBroker:  b.broker,
	}
	if cfg.MaxLoops > 0 {
		options.MaxLoops = &copy.MaxLoops
	}
	if client := b.SkillClient(cfg.Skills); client != nil {
		options.SkillClient = client
	}
	if client := b.MCPClient(cfg.MCP); client != nil {
		options.MCPClient = client
	}
	return options, nil
}

// Validate checks that cfg can run here: its shape, its model on the
// allowlist and its tools in the catalog. Skills and MCP picks are not
// checked, since those catalogs change at run time and an absent pick is
// ignored; nor are handoff targets, which may be created later.
func (b *Builder) Validate(cfg Config) error {
	if err := Validate(cfg); err != nil {
		return err
	}
	if _, err := b.Model(cfg.Model); err != nil {
		return err
	}
	taken := map[string]bool{}
	for _, name := range cfg.Tools {
		tool, err := b.Tool(name)
		if err != nil {
			return err
		}
		if function := tool.GetToolDescriptor().ToolUnion.OfFunction; function != nil {
			taken[function.Name] = true
		}
	}
	for _, sub := range cfg.SubAgents {
		if taken[sub.ToolName()] {
			return fmt.Errorf("%w: %s: sub-agent %q would be a tool named %q, which a picked tool already is", ErrInvalid, cfg.Name, sub.Name, sub.ToolName())
		}
	}
	return nil
}

// Model resolves a model id through the allowlist.
func (b *Builder) Model(id string) (llm.Provider, error) {
	provider, err := b.deps.Models.ResolveModel(id)
	if err != nil {
		return nil, err
	}
	if provider == nil {
		return nil, fmt.Errorf("%w: model %q resolved to no provider", ErrInvalid, id)
	}
	return provider, nil
}

// Tool returns the catalog's tool by key.
func (b *Builder) Tool(name string) (agents.Tool, error) {
	if tool := b.deps.Tools[name]; tool != nil {
		return tool, nil
	}
	return nil, fmt.Errorf("%w: tool %q is not in the catalog", ErrInvalid, name)
}

// ToolNames lists the catalog's keys, for a UI offering them.
func (b *Builder) ToolNames() []string { return slices.Sorted(maps.Keys(b.deps.Tools)) }

// Prompt renders an instruction with the Builder's prompt options.
func (b *Builder) Prompt(instruction string) agents.SystemPromptProvider {
	if instruction == "" {
		instruction = DefaultInstruction
	}
	options := b.deps.PromptOptions
	if options == nil {
		options = []prompts.PromptOption{prompts.WithResolver(prompts.DefaultResolvers()...)}
	}
	return prompts.New(instruction, options...)
}

// SkillClient reaches a config's skills: the named ones and no others, every
// one always on. A run cannot turn a pick off; to give the agent another
// skill, edit its config. It returns nil when the config picks none or there
// is no skill catalog.
func (b *Builder) SkillClient(names []string) agents.SkillClient {
	if len(names) == 0 || b.deps.Skills == nil {
		return nil
	}
	return skills.NewClient(pickedSkills{store: b.deps.Skills, names: names})
}

// pickedSkills lists a config's picks from the catalog, each always on, and
// reads nothing else.
type pickedSkills struct {
	store skills.Store
	names []string
}

func (s pickedSkills) ListSkills(ctx context.Context, who agents.Principal) ([]agents.Skill, error) {
	listed, err := s.store.ListSkills(ctx, who)
	if err != nil {
		return nil, err
	}
	picked := make([]agents.Skill, 0, len(s.names))
	for _, skill := range listed {
		if slices.Contains(s.names, skill.Name) {
			skill.AlwaysOn = true
			picked = append(picked, skill)
		}
	}
	return picked, nil
}

func (s pickedSkills) ReadSkill(ctx context.Context, who agents.Principal, name, file string) (string, error) {
	if !slices.Contains(s.names, name) {
		return "", fmt.Errorf("skill %q is not one of the agent's", name)
	}
	return s.store.ReadSkill(ctx, who, name, file)
}

// MCPClient reaches a config's connectors: the picked ones and no others,
// global or the namespace's alike, each narrowed to its picked tools and
// always on. It returns nil when the config picks none or there is no MCP
// catalog.
func (b *Builder) MCPClient(picks map[string]mcpclient.ToolFilter) agents.MCPClient {
	if len(picks) == 0 || b.deps.MCP == nil {
		return nil
	}
	return alwaysOnConnectors{client: b.deps.MCP.Only(picks)}
}

// alwaysOnConnectors keeps every server on whatever a run selects, since each
// is one of the config's picks. A user's own server is still the user's: its
// grants and checks stay its owner's.
type alwaysOnConnectors struct{ client *mcpclient.Client }

func (c alwaysOnConnectors) ListTools(ctx context.Context, who agents.Principal, _ ...agents.MCPSelection) ([]agents.ConnectorStatus, []agents.Tool, error) {
	return c.client.ListTools(ctx, who)
}

func (c alwaysOnConnectors) CallTool(ctx context.Context, descriptor *agents.BaseTool, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
	return c.client.CallTool(ctx, descriptor, call)
}

// ListServers lists the agent's servers without connecting, every one always
// on, as a UI offering them shows them.
func (c alwaysOnConnectors) ListServers(ctx context.Context, who agents.Principal) ([]mcpclient.ListedServer, error) {
	listed, err := c.client.ListServers(ctx, who)
	for i := range listed {
		listed[i].AlwaysOn = true
	}
	return listed, err
}

var _ mcpclient.ServerLister = alwaysOnConnectors{}
