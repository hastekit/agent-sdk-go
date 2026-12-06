package agui

import (
	"net/http"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
)

// lookupAgent resolves the {agent} path value in the request's namespace,
// answering the request itself when there is no agent to hand back.
func lookupAgent(w http.ResponseWriter, r *http.Request, registry agents.Registry) (*agents.Agent, bool) {
	agent, ok, err := registry.Agent(r.Context(), requestNamespace(r), r.PathValue("agent"))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "unable to load agent")
		return nil, false
	}
	if !ok || agent == nil {
		writeJSONError(w, http.StatusNotFound, "agent not found")
		return nil, false
	}
	return agent, true
}
