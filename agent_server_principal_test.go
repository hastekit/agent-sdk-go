package sdk

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/stretchr/testify/require"
)

// recordingRuntime hands each run's input to received.
type recordingRuntime struct {
	broker   agents.StreamBroker
	received chan *agents.AgentInput
}

func (recordingRuntime) RegisterAgent(*agents.AgentOptions) error { return nil }

func (r recordingRuntime) StreamBroker() agents.StreamBroker { return r.broker }

func (r recordingRuntime) Run(_ context.Context, _ *agents.Agent, in *agents.AgentInput) (*agents.AgentOutput, error) {
	r.received <- in
	return &agents.AgentOutput{Status: agentstate.RunStatusCompleted}, nil
}

// The agent server takes who a run acts for from the request's
// authentication; a principal in the body is never believed.
func TestHTTPHandlerResolvesThePrincipalAndIgnoresTheBodys(t *testing.T) {
	runtime := recordingRuntime{broker: streambroker.NewMemoryStreamBroker(), received: make(chan *agents.AgentInput, 1)}
	registry := NewRegistry()
	require.NoError(t, registry.Register(agents.NewAgent(&agents.AgentOptions{Name: "helper", Runtime: runtime})))
	body := `{"namespace":"someone-elses","thread_id":"thread","principal":{"id":"someone-else"}}`
	serve := func(h *HTTPHandler, user string) int {
		req := httptest.NewRequest("POST", "/?agent=helper", strings.NewReader(body))
		if user != "" {
			req.Header.Set("X-User", user)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code
	}

	// Without a resolver the run acts for nobody, whatever the body says.
	require.Equal(t, http.StatusOK, serve(NewHTTPHandler(registry), ""))
	in := <-runtime.received
	require.True(t, in.Principal.IsZero())
	require.Equal(t, "default", in.Namespace, "the body cannot pick the namespace either")

	resolved := NewHTTPHandler(registry, WithHTTPPrincipalResolver(func(r *http.Request) (agents.Principal, error) {
		if r.Header.Get("X-User") == "" {
			return agents.Principal{}, errors.New("no session")
		}
		return agents.Principal{ID: r.Header.Get("X-User"), Namespace: "acme-ada", Attributes: map[string]string{"tenant": "acme"}}, nil
	}))
	require.Equal(t, http.StatusOK, serve(resolved, "ada@acme.io"))
	in = <-runtime.received
	require.Equal(t, agents.Principal{ID: "ada@acme.io", Namespace: "acme-ada", Attributes: map[string]string{"tenant": "acme"}}, in.Principal)
	require.Equal(t, "acme-ada", in.Namespace)

	require.Equal(t, http.StatusForbidden, serve(resolved, ""))
	require.Empty(t, runtime.received, "a refused request starts nothing")
}
