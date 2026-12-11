package agui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/google/uuid"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentconfig"
	"github.com/hastekit/agent-sdk-go/pkg/agents/attachments"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/mcpclient"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/routines"
)

type options struct {
	routineService     *routines.Service
	routineScheduler   routines.Scheduler
	a2aBaseURL         string
	a2aHandlerOptions  func(agentName, namespace string) []a2asrv.RequestHandlerOption
	a2aAuthorizer      agents.A2AAuthorizer
	attachmentStore    attachments.UploadStore
	attachmentMaxBytes int64
	mcpClient          *mcpclient.Client
	mcpOptions         []mcpclient.HandlerOption
	agentConfigs       bool
	agentConfigOptions []agentconfig.HandlerOption
	namespaceResolver  NamespaceResolver
	principalResolver  PrincipalResolver
	senderID           string
	fullHistory        bool
	keepalive          time.Duration
}

// WithRoutines enables routine management APIs and the embedded UI. The optional
// scheduler exposes execution status and Run now; callers own its startup and
// shutdown. Manual runs require the scheduler to be running in this process.
// Routines use WithNamespaceResolver, like agent runs. Protect management routes
// with application authorization middleware.
func WithRoutines(service *routines.Service, schedulers ...routines.Scheduler) Option {
	return func(o *options) {
		o.routineService = service
		o.routineScheduler = nil
		if len(schedulers) > 0 {
			o.routineScheduler = schedulers[0]
		}
	}
}

// WithAttachmentStore enables upload/download endpoints and owned file references.
// Give the same store to the agent's middleware.NewAttachmentMiddleware, which resolves
// the references on their way to the model. Files live under the handler's
// namespace (see WithNamespaceResolver), the same one its runs read them under.
func WithAttachmentStore(store attachments.UploadStore) Option {
	return func(o *options) { o.attachmentStore = store }
}

// WithMCPClient mounts the connector listing and OAuth routes under /mcp (see
// mcpclient.NewHandler). Pass the agents' whole mcpclient.Client and its OAuth
// provider through mcpclient.WithOAuth. The handler always uses AG-UI's
// authenticated namespace resolver. A host whose store keeps users' own
// servers serves the routes that change them itself.
func WithMCPClient(client *mcpclient.Client, handlerOptions ...mcpclient.HandlerOption) Option {
	return func(o *options) { o.mcpClient = client; o.mcpOptions = handlerOptions }
}

// mcpRoutes reports whether WithMCPClient gave the /mcp routes a client.
func (o options) mcpRoutes() bool { return o.mcpClient != nil }

// WithAgentConfigs mounts /agent-configs, where each namespace manages the
// agents it creates at run time (see agentconfig.NewHandler), in the store of
// the registry given to NewHandler — so what users write is what it runs:
//
//	registry, err := agentconfig.NewRegistry(builder, builtIns, userStore, codeAgents)
//	agui.NewHandler(registry, agui.WithAgentConfigs())
//
// The registry must be an *agentconfig.Registry with a store; NewHandler
// panics otherwise. Its Validate checks each config first — refusing names a
// code or built-in agent holds and anything the Builder cannot run — unless
// the options supply a validator of their own, and its Choices serves
// /agent-choices for the embedded UI's agent editor. The routes always use
// AG-UI's namespace resolver, and never write built-ins. Protect management
// routes with application authorization middleware.
func WithAgentConfigs(handlerOptions ...agentconfig.HandlerOption) Option {
	return func(o *options) { o.agentConfigs = true; o.agentConfigOptions = handlerOptions }
}

const agentConfigRegistryPanic = "agui: WithAgentConfigs needs an *agentconfig.Registry with a store"

// WithAttachmentUploadLimit bounds each HTTP upload (default 20 MiB).
func WithAttachmentUploadLimit(n int64) Option {
	return func(o *options) { o.attachmentMaxBytes = n }
}

// Option configures the AG-UI handler.
type Option func(*options)

// NamespaceResolver derives a namespace from a request, typically using identity
// placed in its context by authentication middleware. It must be safe for
// concurrent requests. Returning an empty or whitespace-only namespace selects
// "default". Returning an error rejects the request with HTTP 403.
type NamespaceResolver func(*http.Request) (string, error)

// WithNamespaceResolver resolves the namespace once per API request, after route
// matching (so PathValue is available). A nil resolver uses "default". Errors
// never fall back to the default namespace. Authentication and authorization
// remain the application's responsibility.
func WithNamespaceResolver(resolve NamespaceResolver) Option {
	return func(o *options) { o.namespaceResolver = resolve }
}

// PrincipalResolver names who a request's run acts for, typically from
// identity that authentication middleware placed on the request. It must be
// safe for concurrent requests. Returning an error rejects the request with
// HTTP 403.
type PrincipalResolver func(*http.Request) (agents.Principal, error)

// WithPrincipalResolver resolves the principal once per API request. A run the
// request starts carries it as AgentInput.Principal, to its model calls, tool
// calls, sub-agents and background runs. A nil resolver leaves runs without one.
func WithPrincipalResolver(resolve PrincipalResolver) Option {
	return func(o *options) { o.principalResolver = resolve }
}

// WithSenderID sets the sender attribution for messages POSTed by
// AG-UI clients (default "user").
func WithSenderID(id string) Option {
	return func(o *options) { o.senderID = id }
}

// WithFullHistory forwards the client's complete message list into
// the run instead of extracting only the new trailing turn. Use this
// when the agent has no conversation persistence and the AG-UI
// client is the source of truth for history. With persistence
// enabled (the SDK default) this would duplicate prior turns in the
// thread on every POST.
func WithFullHistory() Option {
	return func(o *options) { o.fullHistory = true }
}

// WithKeepalive sets the SSE keep-alive comment interval (default
// 15s; below the common 30-60s idle timeout of reverse proxies).
func WithKeepalive(d time.Duration) Option {
	return func(o *options) { o.keepalive = d }
}

func buildOptions(opts []Option) options {
	o := options{
		senderID:  "user",
		keepalive: 15 * time.Second,
	}
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// NewHandler exposes every agent the registry finds for the request's
// namespace over the AG-UI protocol:
//
//	GET  /a2a                                     → A2A agent directory (trailing slash optional)
//	GET  /a2a/{agent}/.well-known/agent-card.json  → A2A discovery card
//	POST /a2a/{agent}                            → A2A 1.0 JSON-RPC (including SSE)
//	GET  /agents                                  → {"agents": ["name", ...]}
//	POST /agents/{agent}/run                      → run the agent; SSE stream of AG-UI events
//	GET  /agents/{agent}/skills                   → the agent's skills: always on, and those a run may turn off
//	GET  /agents/{agent}/mcp                      → {"servers": [{"name", "always_on"}]}: the agent's own MCP servers
//	GET  /agents/{agent}/threads                  → the agent's own stored threads, newest first
//	GET  /agents/{agent}/threads/{thread}/messages → thread history as AG-UI messages
//	GET  /agent-configs                           → the caller's own agent configs (WithAgentConfigs)
//
// An agent's skills come from its agents.SkillClient, configured by the server;
// nothing here uploads or changes them. /agents/{agent}/skills lists them, and
// runs turn the optional ones off with forwardedProps.skills.disable.
//
// The run endpoint accepts the canonical AG-UI RunAgentInput body and
// streams back the canonical event wire format, so any AG-UI client
// (CopilotKit's HttpAgent, raw @ag-ui/client, the embedded UI in
// pkg/agui/web) can point at it directly:
//
//	http.ListenAndServe(":8080", agui.NewHandler(agents.StaticRegistry(registry)))
//
// The stop endpoint (POST /agents/{agent}/stop) ends a run already
// streaming, identified by its thread id in the resolved namespace — a separate request, since the
// run's own connection is busy streaming by then. It goes through the
// agent's broker, so it works from any replica, not only the one holding
// the SSE connection.
//
// The threads endpoints power conversation pickers. Listing requires
// the agent's persistence adapter to implement history.ThreadLister
// (the SDK's in-memory and file adapters do); when it doesn't, the
// listing endpoint answers 501 so clients can hide the picker.
func NewHandler(registry agents.Registry, opts ...Option) http.Handler {
	o := buildOptions(opts)
	mux := http.NewServeMux()
	o.mountA2A(mux, registry)
	o.mountMCPCredentials(mux)
	if o.routineService != nil {
		h := routines.NewHTTPHandler(o.routineService, routines.HTTPConfig{
			Scheduler:         o.routineScheduler,
			NamespaceResolver: o.namespaceResolver,
		})
		mux.Handle("/routines", h)
		mux.Handle("/routines/", h)
	}
	handleFunc := func(pattern string, fn http.HandlerFunc) {
		mux.Handle(pattern, o.withNamespace(fn))
	}
	if o.agentConfigs {
		configs, ok := registry.(*agentconfig.Registry)
		if !ok || configs.Store() == nil {
			panic(agentConfigRegistryPanic)
		}
		handlerOptions := []agentconfig.HandlerOption{
			agentconfig.WithValidator(configs.Validate),
			agentconfig.WithChoices(configs.Choices),
		}
		handlerOptions = append(handlerOptions, o.agentConfigOptions...)
		// Last, so no option can replace the authenticated namespace.
		handlerOptions = append(handlerOptions, agentconfig.WithNamespaceResolver(func(r *http.Request) (string, error) { return requestNamespace(r), nil }))
		h := o.withNamespace(agentconfig.NewHandler(configs.Store(), handlerOptions...))
		mux.Handle("/agent-configs", h)
		mux.Handle("/agent-configs/", h)
		mux.Handle("/agent-choices", h)
	}
	if o.attachmentStore != nil {
		// Uploads and downloads live under this handler's namespace, the same
		// one every run it starts stores and reads attachments under.
		h := o.withNamespace(attachments.NewHTTPHandler(o.attachmentStore, o.attachmentMaxBytes,
			func(r *http.Request) (string, error) { return requestNamespace(r), nil }))
		mux.Handle("/attachments", h)
		mux.Handle("/attachments/", h)
	}

	if o.routineService != nil {
		handleFunc("GET /routines/{id}/threads", func(w http.ResponseWriter, r *http.Request) {
			routine, err := o.routineService.Get(r.Context(), requestNamespace(r), r.PathValue("id"))
			if err != nil {
				if errors.Is(err, routines.ErrNotFound) {
					writeJSONError(w, 404, "routine not found")
				} else {
					writeJSONError(w, 500, "unable to load routine")
				}
				return
			}
			result := []history.ThreadInfo{}
			seen := map[string]bool{}
			supported := false
			// Try the current agent first for legacy rows without agent attribution.
			known, err := registry.AgentNames(r.Context(), requestNamespace(r))
			if err != nil {
				writeJSONError(w, 500, "unable to list agents")
				return
			}
			names := append([]string{routine.Agent}, known...)
			visited := map[string]bool{}
			for _, name := range names {
				if visited[name] {
					continue
				}
				visited[name] = true
				agent, ok, err := registry.Agent(r.Context(), requestNamespace(r), name)
				if err != nil {
					writeJSONError(w, 500, "unable to load agent")
					return
				}
				if !ok {
					continue
				}
				lister := threadLister(agent)
				if lister == nil {
					continue
				}
				supported = true
				threads, err := lister.ListThreads(r.Context(), requestNamespace(r), routine.ID)
				if err != nil {
					writeJSONError(w, 500, "unable to list routine conversations")
					return
				}
				for _, thread := range threads {
					if thread.GroupID != routine.ID || thread.Hidden {
						continue
					}
					if thread.AgentName != "" && thread.AgentName != name {
						continue
					}
					if seen[thread.ThreadID] {
						continue
					}
					seen[thread.ThreadID] = true
					thread.AgentName = name
					result = append(result, thread)
				}
			}
			if !supported {
				writeJSONError(w, 501, "conversation history is not available")
				return
			}
			// Latest occurrence, not most recently edited conversation.
			sort.Slice(result, func(i, j int) bool {
				if result[i].CreatedAt.Equal(result[j].CreatedAt) {
					return result[i].ThreadID > result[j].ThreadID
				}
				return result[i].CreatedAt.After(result[j].CreatedAt)
			})
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(map[string]any{"threads": result})
		})
	}

	handleFunc("GET /agents", func(w http.ResponseWriter, r *http.Request) {
		names, err := registry.AgentNames(r.Context(), requestNamespace(r))
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "unable to list agents")
			return
		}
		if names == nil {
			names = []string{}
		}
		w.Header().Set("Content-Type", "application/json")
		// full_history tells a client whether this server needs the whole
		// conversation on every run. It normally does not — the agent loads
		// the thread itself from ThreadID — so a client that knows this can
		// post just the new turn instead of re-uploading the thread as it
		// grows. Under WithFullHistory there is no stored thread to load
		// from, and the client's list is the only history there is.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"agents":        names,
			"full_history":  o.fullHistory,
			"attachments":   o.attachmentStore != nil,
			"mcp_store":     o.mcpRoutes(),
			"agent_configs": o.agentConfigs,
			"routines":      o.routineService != nil,
		})
	})

	handleFunc("POST /agents/{agent}/run", func(w http.ResponseWriter, r *http.Request) {
		agent, ok := lookupAgent(w, r, registry)
		if !ok {
			return
		}
		serveRun(w, r, agent, o)
	})

	handleFunc("POST /agents/{agent}/stop", func(w http.ResponseWriter, r *http.Request) {
		agent, ok := lookupAgent(w, r, registry)
		if !ok {
			return
		}
		serveStop(w, r, agent)
	})

	handleFunc("GET /agents/{agent}/threads/{thread}/stream", func(w http.ResponseWriter, r *http.Request) {
		agent, ok := lookupAgent(w, r, registry)
		if !ok {
			return
		}
		serveStream(w, r, agent, r.PathValue("thread"), o)
	})

	handleFunc("GET /agents/{agent}/threads/{thread}/tasks/{task}/stream", func(w http.ResponseWriter, r *http.Request) {
		agent, ok := lookupAgent(w, r, registry)
		if !ok {
			return
		}
		serveTaskStream(w, r, agent, r.PathValue("thread"), r.PathValue("task"), o)
	})

	handleFunc("GET /agents/{agent}/runs", func(w http.ResponseWriter, r *http.Request) {
		agent, ok := lookupAgent(w, r, registry)
		if !ok {
			return
		}
		serveRunFeed(w, r, agent, o)
	})

	handleFunc("GET /agents/{agent}/threads", func(w http.ResponseWriter, r *http.Request) {
		agent, ok := lookupAgent(w, r, registry)
		if !ok {
			return
		}
		serveThreads(w, r, agent, o)
	})

	// The agent's skills: "skills" are always on — such as a config's picks —
	// and "optional" the rest, on unless a run turns them off. An agent without
	// a skill store has none.
	handleFunc("GET /agents/{agent}/skills", func(w http.ResponseWriter, r *http.Request) {
		agent, ok := lookupAgent(w, r, registry)
		if !ok {
			return
		}
		always, optional, err := agentSkills(r, agent)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "unable to list skills")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"skills": always, "optional": optional})
	})

	// The agent's own MCP servers, listed without connecting: each with
	// whether a run can turn it off. A global, or a config's pick, is always
	// on; the user's own are on unless a run turns them off. An agent with no
	// MCP client has none; one whose client cannot list its servers answers
	// null, and a client falls back to every server GET /mcp lists.
	handleFunc("GET /agents/{agent}/mcp", func(w http.ResponseWriter, r *http.Request) {
		agent, ok := lookupAgent(w, r, registry)
		if !ok {
			return
		}
		var servers []mcpclient.ListedServer
		switch client := agent.MCPClient().(type) {
		case nil:
			servers = []mcpclient.ListedServer{}
		case mcpclient.ServerLister:
			listed, err := client.ListServers(r.Context(), requestNamespace(r), map[string]any{"Header": collectHeaders(r.Header)})
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "unable to list the agent's connectors")
				return
			}
			servers = append([]mcpclient.ListedServer{}, listed...)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"servers": servers})
	})

	handleFunc("GET /agents/{agent}/threads/{thread}/messages", func(w http.ResponseWriter, r *http.Request) {
		agent, ok := lookupAgent(w, r, registry)
		if !ok {
			return
		}
		serveThreadMessages(w, r, agent, r.PathValue("thread"), o)
	})

	return mux
}

// serveThreads lists the agent's own threads in the handler's namespace,
// newest first: those whose ThreadInfo.AgentName is the agent, since agents
// often share one store. A thread whose agent the adapter cannot tell is
// listed for every agent, as an adapter that never tells is. A group other
// than the default, such as a routine's, is a scope of its own, listed whole
// whichever agent ran each of its threads. Answers 501 when the agent's
// persistence adapter can't enumerate threads.
func serveThreads(w http.ResponseWriter, r *http.Request, agent *agents.Agent, o options) {
	lister := threadLister(agent)
	if lister == nil {
		writeJSONError(w, http.StatusNotImplemented, "the agent's persistence adapter does not support thread listing")
		return
	}
	group := history.NormalizeGroupID(r.URL.Query().Get("group_id"))
	listed, err := lister.ListThreads(r.Context(), requestNamespace(r), group)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "unable to list threads: "+err.Error())
		return
	}
	// Hidden threads (sub-agent conversations, say) are internal; a client
	// asks for them explicitly with include_hidden=true.
	includeHidden := r.URL.Query().Get("include_hidden") == "true"
	threads := make([]history.ThreadInfo, 0, len(listed))
	for _, thread := range listed {
		if thread.Hidden && !includeHidden {
			continue
		}
		if group != history.DefaultGroupID || thread.AgentName == "" || thread.AgentName == agent.Name {
			threads = append(threads, thread)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"threads": threads})
}

// serveThreadMessages returns a thread's stored history converted to
// the AG-UI message shape, ready for a client to hydrate a chat from.
func serveThreadMessages(w http.ResponseWriter, r *http.Request, agent *agents.Agent, threadID string, o options) {
	manager := agent.History()
	if manager == nil || manager.ConversationPersistenceAdapter == nil {
		writeJSONError(w, http.StatusNotImplemented, "the agent has no conversation persistence")
		return
	}

	namespace := requestNamespace(r)
	opts, err := messagePageOptions(r, namespace, threadID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	page, err := history.LoadTranscriptPage(r.Context(), manager.ConversationPersistenceAdapter, namespace, threadID, opts)
	if err != nil {
		if errors.Is(err, history.ErrInvalidTranscriptCursor) {
			writeJSONError(w, http.StatusBadRequest, err.Error())
		} else {
			writeJSONError(w, http.StatusInternalServerError, "unable to load messages: "+err.Error())
		}
		return
	}
	var latest []history.ConversationMessage
	if page.Latest != nil {
		latest = []history.ConversationMessage{*page.Latest}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"threadId":   threadID,
		"sessionId":  sessionIDFromRows(threadID, latest),
		"messages":   HistoryToMessages(page.Rows),
		"run":        threadRunState(latest),
		"context":    threadContextUsage(latest, agent),
		"nextCursor": nextMessageCursor(namespace, threadID, page.NextBeforeRunID),
		"hasMore":    page.NextBeforeRunID != "",
	})
}

// threadLister returns the agent's persistence adapter as a
// history.ThreadLister, or nil when listing isn't supported.
func threadLister(agent *agents.Agent) history.ThreadLister {
	manager := agent.History()
	if manager == nil {
		return nil
	}
	if lister, ok := manager.ConversationPersistenceAdapter.(history.ThreadLister); ok {
		return lister
	}
	return nil
}

// AgentHandler exposes a single agent's AG-UI run endpoint. Every
// POST, regardless of path, runs the agent — so it can be mounted
// anywhere on an existing mux:
//
//	mux.Handle("POST /my-agent/run", agui.AgentHandler(agent))
//
// It has no stop endpoint: every POST here starts a run, leaving no path
// to carry one. Mount NewHandler for that, or call agent.Stop with the
// run's stream id from a route of your own.
func AgentHandler(agent *agents.Agent, opts ...Option) http.Handler {
	o := buildOptions(opts)
	return o.withNamespace(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "POST a RunAgentInput to run the agent")
			return
		}
		serveRun(w, r, agent, o)
	}))
}

// serveStop stops a thread in the resolved namespace. threadId is required in
// the JSON body or query. An optional streamId must match the server-derived ID;
// a raw stream ID alone can never select a cancellation target.
func serveStop(w http.ResponseWriter, r *http.Request, agent *agents.Agent) {
	var body struct {
		ThreadID string `json:"threadId"`
		StreamID string `json:"streamId"`
	}
	if r.Body != nil {
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeJSONError(w, http.StatusBadRequest, "invalid stop request")
			return
		}
		var extra any
		if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
			writeJSONError(w, http.StatusBadRequest, "invalid stop request")
			return
		}
	}
	query := r.URL.Query()
	threadID := body.ThreadID
	if threadID == "" {
		threadID = query.Get("threadId")
	}
	if strings.TrimSpace(threadID) == "" {
		writeJSONError(w, http.StatusBadRequest, "threadId is required")
		return
	}
	// Reject conflicting body/query identifiers instead of silently ignoring one.
	for _, value := range query["threadId"] {
		if value != threadID {
			writeJSONError(w, http.StatusBadRequest, "conflicting threadId")
			return
		}
	}
	streamID := agents.StreamIDForThread(requestNamespace(r), threadID)
	supplied := append([]string{body.StreamID}, query["streamId"]...)
	for _, value := range supplied {
		if value != "" && value != streamID {
			writeJSONError(w, http.StatusForbidden, "streamId does not match the thread in the resolved namespace")
			return
		}
	}

	if err := agent.Stop(r.Context(), streamID); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "unable to stop run: "+err.Error())
		return
	}

	// Accepted, not OK: the run winds down on its own connection, and a
	// stream id with no run behind it is recorded just the same.

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{"threadId": threadID, "streamId": streamID, "stopping": true})
}

// serveStream attaches to a thread's run without starting one, and
// follows it to completion. It is how a client that navigated away — or
// one that never held the run's stream id — picks the run back up: the
// channel is derived from the thread, and the broker replays what the run
// has emitted so far before live chunks continue.
//
// Last-Event-ID (or lastEventId in the query) resumes after that event.
// Without a cursor, replay starts from the retained opening event, including
// completed runs. A thread with no live run or retained replay answers 204.
func serveStream(w http.ResponseWriter, r *http.Request, agent *agents.Agent, threadID string, o options) {
	if threadID == "" {
		writeJSONError(w, http.StatusBadRequest, "thread id is required")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	ctx := r.Context()
	streamID := agents.StreamIDForThread(requestNamespace(r), threadID)

	rawCursor := r.Header.Get("Last-Event-ID")
	if queryCursor := r.URL.Query().Get("lastEventId"); queryCursor != "" {
		if rawCursor != "" && rawCursor != queryCursor {
			writeJSONError(w, http.StatusBadRequest, "conflicting Last-Event-ID values")
			return
		}
		rawCursor = queryCursor
	}
	cursor, err := parseEventCursor(rawCursor)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if cursor != nil && cursor.Stream != streamID {
		writeJSONError(w, http.StatusBadRequest, "Last-Event-ID belongs to another stream")
		return
	}
	var replay []*responses.ResponseChunk
	if reader, ok := agent.StreamBroker().(agents.StreamReplayReader); ok {
		replay, err = reader.Replay(ctx, streamID)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "unable to read stream replay")
			return
		}
	} else if cursor != nil {
		writeJSONError(w, http.StatusNotImplemented, "stream broker does not support resumable replay")
		return
	}
	if cursor != nil {
		if err := validateReplay(replay, threadID, streamID, cursor); err != nil {
			writeJSONError(w, http.StatusGone, errReplayUnavailable.Error())
			return
		}
	}
	if len(replay) == 0 {
		active, err := waitForRunChange(ctx, agent.StreamBroker(), streamID, false, watchWait(r, 0))
		if err != nil {
			if ctx.Err() == nil {
				writeJSONError(w, http.StatusInternalServerError, "unable to check run: "+err.Error())
			}
			return
		}
		if !active {
			w.Header().Set("X-Stream-Id", streamID)
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}

	chunks, err := agent.StreamBroker().Subscribe(ctx, streamID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "unable to join run: "+err.Error())
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // nginx
	w.Header().Set("X-Stream-Id", streamID)
	w.Header().Set("X-Agui-Thread-Id", threadID)
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	pumpEvents(w, r, chunks, threadID, streamID, cursor, o.keepalive, nil)
}

// runIDOf returns the run id a lifecycle chunk carries, or "" for chunks
// that belong to no run yet.
func runIDOf(chunk *responses.ResponseChunk) string {
	switch {
	case chunk.OfRunCreated != nil:
		return chunk.OfRunCreated.RunState.Id
	case chunk.OfRunInProgress != nil:
		return chunk.OfRunInProgress.RunState.Id
	case chunk.OfRunFailed != nil:
		return chunk.OfRunFailed.RunState.Id
	case chunk.OfRunCompleted != nil:
		return chunk.OfRunCompleted.RunState.Id
	case chunk.OfRunPaused != nil:
		return chunk.OfRunPaused.RunState.Id
	}
	return ""
}

// serveRun decodes a RunAgentInput, executes the agent, and pumps the
// chunk stream through the translator onto the response as AG-UI SSE.
// RUN_STARTED is emitted first; RUN_FINISHED/RUN_ERROR is always last
// (synthesised if the stream closes without a terminal chunk).
func serveRun(w http.ResponseWriter, r *http.Request, agent *agents.Agent, o options) {
	var input RunAgentInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid AG-UI request body: "+err.Error())
		return
	}
	if err := input.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	// The thread ID is the session of a new thread; one with history keeps
	// its own, which the run settles from the history it loads. Attachments
	// are validated against the session before the run, so only a turn that
	// carries some looks it up here. Bookkeeping before the run exists stays
	// out of the trace: see untraced.
	sessionID := input.ThreadID
	if hasAttachments(input.Messages) {
		resolved, err := attachmentSessionID(untraced(r.Context()), agent, requestNamespace(r), input.ThreadID)
		if err != nil {
			slog.ErrorContext(r.Context(), "agui: resolving the thread's session", slog.String("thread_id", input.ThreadID), slog.Any("error", err))
			writeJSONError(w, http.StatusInternalServerError, "unable to resolve conversation")
			return
		}
		sessionID = resolved
	}
	if err := validateMessageAttachments(r.Context(), requestNamespace(r), sessionID, input.Messages, o.attachmentStore); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid or inaccessible message attachments")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	// runID identifies the AG-UI logical run, used in AG-UI event
	// payloads. Distinct from the broker stream id below.
	runID := input.RunID
	if runID == "" {
		runID = uuid.NewString()
	}

	sdkMessages := input.NewTurnSDKMessages()
	if o.fullHistory {
		sdkMessages = input.ToSDKMessages()
	}

	// Surface the AG-UI grounding context to the model as a content
	// block on the user message, wrapped in <context></context>, in
	// addition to exposing it to prompt templates via RunContext below.
	appendContextBlock(sdkMessages, input.Context)

	// A thread always streams on the same channel, so a client that
	// reconnects can find the run without having kept the id.
	streamID := agents.StreamIDForThread(requestNamespace(r), input.ThreadID)

	// A client returning its tools' results: see answeringToolOutputs.
	if !o.fullHistory && onlyToolOutputs(sdkMessages) {
		kept, err := answeringToolOutputs(untraced(r.Context()), agent, requestNamespace(r), input.ThreadID, streamID, sdkMessages)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "unable to check the thread's paused tools: "+err.Error())
			return
		}
		if len(kept) == 0 {
			w.Header().Set("X-Stream-Id", streamID)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		sdkMessages = kept
	}
	turn := messages.New(o.senderID, sdkMessages)

	// A turn arriving while the thread is already running folds into that
	// run rather than starting a second one on the same channel. 204: the
	// caller gets no stream of its own — the live run's stream, which it
	// can rejoin, is where the answer appears.
	if claimer, ok := agent.StreamBroker().(agents.RunClaimBroker); ok {
		started, err := claimer.EnqueueOrStart(r.Context(), streamID, []history.Message{turn})
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "unable to start run: "+err.Error())
			return
		}
		if !started {
			w.Header().Set("X-Stream-Id", streamID)
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}

	// This request starts the run, so the thread is settled: tool messages
	// answering the client tools it is paused on become the resolutions that
	// resume them. See resolveClientTools.
	resolved, err := resolveClientTools(untraced(r.Context()), agent, requestNamespace(r), input.ThreadID, turn.Messages)
	if err != nil {
		// Give back the claim, or the thread would look busy with no run on it.
		_ = agent.StreamBroker().Close(context.WithoutCancel(r.Context()), streamID)
		writeJSONError(w, http.StatusInternalServerError, "unable to read the thread's paused tools: "+err.Error())
		return
	}
	turn.Messages = resolved

	selection, _ := input.SkillSelection() // validated before claiming the run
	mcpSelection, _ := input.MCPSelection()
	in := &agents.AgentInput{
		Skills:      selection,
		MCP:         mcpSelection,
		ClientTools: input.ClientTools(),
		Namespace:   requestNamespace(r),
		RunID:       runID,
		ThreadID:    input.ThreadID,
		SessionID:   sessionID,
		StreamID:    streamID,
		Message:     turn,
		Principal:   requestPrincipal(r),
		// Fold AG-UI context into the prompt RunContext. forwardedProps
		// and state land at top-level keys so prompt templates can
		// reach them via {{State.x}} / {{ForwardedProps.y}}.
		GroupID: history.DefaultGroupID,
		RunContext: map[string]any{
			"Context":        contextFromAGUI(input.Context),
			"ForwardedProps": input.ForwardedProps,
			"State":          input.State,
			"Header":         collectHeaders(r.Header),
		},
	}

	ctx := r.Context()
	handle, err := agent.Execute(ctx, in)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "unable to execute agent: "+err.Error())
		return
	}

	// SSE headers MUST be set before the first write — anything added
	// after the first flush is silently dropped.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // nginx
	w.Header().Set("X-Stream-Id", handle.StreamID)
	w.Header().Set("X-Agui-Run-Id", runID)
	w.Header().Set("X-Agui-Thread-Id", input.ThreadID)
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	pumpEvents(w, r, handle.Chunks, input.ThreadID, handle.StreamID, nil, o.keepalive, func() error {
		_, err := handle.Wait(ctx)
		return err
	})
}

// appendContextBlock renders the AG-UI grounding context as a
// <context></context> text block and appends it to the last user
// message's content, so the model sees it inline with the turn. It is
// a no-op when there is no context or no user message to attach it to.
func appendContextBlock(msgs []responses.InputMessageUnion, items []InputContext) {
	block := contextBlock(items)
	if block == "" {
		return
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		im := msgs[i].OfInputMessage
		if im == nil || im.Role != constants.RoleUser {
			continue
		}
		im.Content = append(im.Content, responses.InputContentUnion{
			OfInputText: &responses.InputTextContent{Text: block},
		})
		return
	}
}

// contextBlock formats the AG-UI context list as a single
// <context></context> string, one "description: value" line per item.
// Returns "" when there is nothing to render.
func contextBlock(items []InputContext) string {
	var b strings.Builder
	for _, c := range items {
		if c.Description == "" && c.Value == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		if c.Description != "" {
			b.WriteString(c.Description)
			b.WriteString(": ")
		}
		b.WriteString(c.Value)
	}
	if b.Len() == 0 {
		return ""
	}
	return "<context>\n" + b.String() + "\n</context>"
}

// contextFromAGUI turns the AG-UI context list into a description→value
// map suitable for prompt template substitution.
func contextFromAGUI(items []InputContext) map[string]any {
	out := make(map[string]any, len(items))
	for _, c := range items {
		if c.Description == "" {
			continue
		}
		out[c.Description] = c.Value
	}
	return out
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": msg})
}

func collectHeaders(headers http.Header) map[string]string {
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		if name, ok := agents.RunContextHeaderName(k); ok && len(v) > 0 {
			out[name] = v[0]
		}
	}
	return out
}

// AgentSkill is one of an agent's skills, as /agents/{agent}/skills lists it.
type AgentSkill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// agentSkills splits the skills the agent has in the request's namespace into
// those always on and those a run may turn off.
func agentSkills(r *http.Request, agent *agents.Agent) (always, optional []AgentSkill, err error) {
	catalog, err := agent.ListSkills(r.Context(), requestNamespace(r), map[string]any{"Header": collectHeaders(r.Header)}, agents.SkillSelection{})
	if err != nil {
		return nil, nil, err
	}
	always, optional = []AgentSkill{}, []AgentSkill{}
	for _, skill := range catalog {
		listed := AgentSkill{Name: skill.Name, Description: skill.Description}
		if skill.AlwaysOn {
			always = append(always, listed)
		} else {
			optional = append(optional, listed)
		}
	}
	return always, optional, nil
}
