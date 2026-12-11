package mcpclient

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
)

// HandlerOption configures trusted identity resolution and optional OAuth
// routes.
type HandlerOption func(*handlerOptions)

type handlerOptions struct {
	namespace func(*http.Request) (string, error)
	principal func(*http.Request) (agents.Principal, error)
	oauth     *OAuthCredentialProvider
}

// WithNamespaceResolver supplies the authenticated subject used by agent runs.
// Never derive this identity from an untrusted query parameter or request body.
func WithNamespaceResolver(resolve func(*http.Request) (string, error)) HandlerOption {
	return func(options *handlerOptions) { options.namespace = resolve }
}

// WithPrincipalResolver names who a request acts for, as the agent runs that
// use these connectors name it, so a Store or CredentialProvider sees the same
// scope when a user connects as when a run connects. An error refuses the
// request.
func WithPrincipalResolver(resolve func(*http.Request) (agents.Principal, error)) HandlerOption {
	return func(options *handlerOptions) { options.principal = resolve }
}

// WithOAuth enables authorization routes using the same provider as the MCP client.
func WithOAuth(provider *OAuthCredentialProvider) HandlerOption {
	return func(options *handlerOptions) { options.oauth = provider }
}

// ConnectorInfo is the public catalog entry returned by the HTTP handler.
// Secrets, headers, environment variables, and OAuth application settings are never returned.
type ConnectorInfo struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
	Transport string `json:"transport,omitempty"`
	// ReadOnly marks a server no namespace owns (an empty Namespace). One a
	// namespace owns is its to change, through whatever routes the host
	// serves for them.
	ReadOnly bool `json:"readOnly"`
	// AlwaysOn marks a server no run can turn off or narrow.
	AlwaysOn bool `json:"alwaysOn"`
	OAuth    bool `json:"oauth"`
	// Error explains why the definition is unusable.
	Error string `json:"error,omitempty"`
	// Connected reports whether the requester has authorized an OAuth server. It is
	// set only when the handler serves OAuth routes, so a client can offer connect.
	Connected *bool `json:"connected,omitempty"`
}

// NewHandler serves GET / and optional OAuth GET /{server}/connect,
// GET /{server}/callback and POST /{server}/callback routes; the POST finishes
// an attempt the app's own page relays (see OAUTH.md). Mount with
// http.StripPrefix.
//
// It lists the requester's catalog, so pass the agents' whole client, not one
// narrowed with Only. It never writes definitions: a host whose store keeps
// each namespace's own servers serves routes to change them itself, checking
// each with ValidateServerConfig and revoking a removed server's grant with
// OAuthCredentialProvider.Disconnect. Without a namespace resolver requests
// fail closed. Authorizations in progress are sealed into their OAuth states,
// so a callback may reach any process whose provider has the same
// AuthorizationKey.
func NewHandler(client *Client, options ...HandlerOption) http.Handler {
	settings := handlerOptions{}
	for _, option := range options {
		if option != nil {
			option(&settings)
		}
	}
	if client == nil {
		client = NewClient(nil)
	}
	h := &configHandler{client: client, options: settings}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", h.list)
	if settings.oauth != nil {
		oauth := &oauthHandler{provider: settings.oauth, client: h.client, scope: h.scope}
		mux.HandleFunc("GET /{server}/connect", oauth.connect)
		mux.HandleFunc("GET /{server}/callback", oauth.callback)
		mux.HandleFunc("POST /{server}/callback", oauth.complete)
	}
	return mux
}

type configHandler struct {
	client  *Client
	options handlerOptions
}

// scope is who the request acts for and its namespace, which must not be empty.
func (h *configHandler) scope(r *http.Request) (agents.Scope, error) {
	if h.options.namespace == nil {
		return agents.Scope{}, errors.New("MCP handler requires an authenticated namespace resolver")
	}
	namespace, err := h.options.namespace(r)
	if err != nil {
		return agents.Scope{}, err
	}
	if strings.TrimSpace(namespace) == "" {
		return agents.Scope{}, errors.New("MCP handler resolved an empty namespace")
	}
	scope := agents.Scope{Namespace: namespace}
	if h.options.principal != nil {
		if scope.Principal, err = h.options.principal(r); err != nil {
			return agents.Scope{}, err
		}
	}
	return scope, nil
}

func (h *configHandler) list(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	scope, err := h.scope(r)
	if err != nil {
		http.Error(w, "Unable to resolve authenticated namespace", http.StatusForbidden)
		return
	}
	namespace := scope.Namespace
	resolved, err := h.client.listServerConfigs(r.Context(), scope)
	if err != nil {
		http.Error(w, "Unable to read MCP configuration", http.StatusInternalServerError)
		return
	}

	// Return safe summaries rather than serializing configuration secrets to
	// the browser. Unusable records stay visible, with why.
	result := make([]ConnectorInfo, 0, len(resolved.names))
	for _, name := range resolved.names {
		config, valid := resolved.configs[name]
		if !valid {
			owner := resolved.owners[name]
			result = append(result, ConnectorInfo{Name: name, Namespace: owner, ReadOnly: owner == "", Error: resolved.invalid[name].Error()})
			continue
		}
		info := ConnectorInfo{
			Name: config.Name, Namespace: config.Namespace, Transport: config.Transport,
			ReadOnly: config.Namespace == "", AlwaysOn: config.AlwaysOn, OAuth: config.Authorization != nil,
		}
		if h.options.oauth != nil && config.Authorization != nil {
			_, err := h.options.oauth.store.Load(r.Context(), namespace, OAuthCredentialKey(config))
			connected := err == nil
			info.Connected = &connected
		}
		result = append(result, info)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
