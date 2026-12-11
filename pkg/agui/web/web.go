// Package web embeds a ready-made browser chat client for the AG-UI
// protocol and serves it alongside the protocol endpoints.
//
// The static UI is embedded into the binary via go:embed, so importing
// this package needs no Node toolchain and no separate frontend deploy.
// Serve mirrors http.ListenAndServe:
//
//	registry := hastekit.NewRegistry()
//	registry.Register(agent)
//	if err := web.Serve(":8080", agents.StaticRegistry(registry)); err != nil { log.Fatal(err) }
//
// Then open http://localhost:8080. The default UI (index.html) is a
// CopilotKit chat: it lists registered agents, shows a sidebar of
// prior conversations to resume, streams assistant text/reasoning/
// tool calls live, and renders approval cards inline for human-in-the-
// loop pauses.
//
// The CopilotKit UI is a Vite/React build whose output is committed to
// static/ (see ui/ for the source and rebuild steps). CopilotKit v2
// cannot be loaded from a public ESM CDN — its dependency graph breaks
// esm.sh/jsDelivr — so it is bundled; to keep the embedded weight down
// (~3MB rather than ~17MB) the build swaps CopilotKit's heavy markdown
// renderer (Shiki + Mermaid + Cytoscape) for a lightweight one.
//
// Handler returns the same surface as an http.Handler for mounting
// into an existing server:
//
//	GET  /                            → embedded CopilotKit chat UI
//	GET  /api/agui/a2a/ → A2A agent directory
//	GET  /api/agui/a2a/{agent}/.well-known/agent-card.json → A2A discovery card
//	POST /api/agui/a2a/{agent} → A2A 1.0 JSON-RPC (including SSE)
//	GET  /api/agui/agents             → registered agent names
//	POST /api/agui/agents/{name}/run  → AG-UI run endpoint (SSE)
//	POST /api/agui/agents/{name}/stop → stop a run in flight
//	GET  /api/agui/agents/{name}/threads                   → the agent's own conversations
//	GET  /api/agui/agents/{name}/threads/{thread}/messages → thread history
//	GET  /api/agui/agents/{name}/threads/{thread}/stream   → rejoin a run in flight
//	GET  /api/agui/agents/{name}/threads/{thread}/tasks/{task}/stream → a background task's progress
//
// A thread streams on the same channel every turn, so the stream endpoint
// finds a run without the client having kept anything: it replays the run
// so far and then follows it live, which is how a client that reloaded or
// navigated away picks one back up. Last-Event-ID resumes strictly after a
// previously received event; omitting it replays the retained run, even after
// completion. The browser retries interrupted connections with this cursor.
//
// A run posted for a thread that is already running folds into it: the
// server answers 204 and the reply appears on that run's stream. That is
// how a client steers a run in flight — send the new turn and keep reading
// the stream it already has.
//
// The stop endpoint requires {"threadId": …} or ?threadId=… and derives the
// target stream from the resolved namespace. An optional streamId must match
// that target. It answers 202 once the stop is recorded; the run ends on its
// own SSE connection with RUN_FINISHED. With a shared broker the request need
// not reach the replica streaming the run.
//
// The /api/agui/* endpoints speak the canonical AG-UI protocol, so
// external clients (CopilotKit, raw @ag-ui/client) can target them
// too — the embedded UIs are just two consumers.
package web

import (
	"embed"
	"io/fs"
	"net/http"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agui"
)

//go:embed static
var staticFS embed.FS

// APIPrefix is the path the AG-UI protocol endpoints are mounted
// under. The embedded UI is built against it; external AG-UI clients
// should use it too.
const APIPrefix = "/api/agui"

// Handler serves the embedded AG-UI chat client over every agent in
// the registry, with the AG-UI protocol endpoints mounted under
// APIPrefix. Wrap agents built in code with agents.StaticRegistry, or use an
// agentconfig.Registry for agents namespaces create at run time.
// Agents' skills need no option: the UI lists each agent's own and lets the
// user turn the optional ones off.
// Use agui.WithMCPClient(mcpClient, mcpclient.WithOAuth(provider)) to mount connector
// management and OAuth routes under /api/agui/mcp using the chat namespace resolver.
// Use agui.WithRoutines(service, scheduler) to enable routine management at
// /api/agui/routines and the Routines panel. The caller runs the scheduler.
// Use agui.WithAgentConfigs() to enable the Agents panel, where users create,
// edit and chat with agents of their own; the registry is then an
// agentconfig.Registry with a store, holding any code agents too:
//
//	registry, err := agentconfig.NewRegistry(builder, builtIns, userStore, codeAgents)
//	web.Serve(":8080", registry, agui.WithAgentConfigs())
func Handler(registry agents.Registry, opts ...agui.Option) http.Handler {
	mux := http.NewServeMux()
	api := agui.NewHandler(registry, opts...)
	mux.Handle(APIPrefix+"/", http.StripPrefix(APIPrefix, api))

	static, err := fs.Sub(staticFS, "static")
	if err != nil {
		// Unreachable: the embed directive guarantees the directory
		// exists at compile time.
		panic(err)
	}
	mux.Handle("/", http.FileServerFS(static))
	return mux
}

// Serve runs the embedded AG-UI chat client on addr, blocking like
// http.ListenAndServe.
// Use agui.WithRoutines(service, scheduler) to enable routines APIs and UI.
// The application remains responsible for running and stopping the scheduler.
func Serve(addr string, registry agents.Registry, opts ...agui.Option) error {
	return http.ListenAndServe(addr, Handler(registry, opts...))
}
