package agui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/mcpclient"
	"github.com/stretchr/testify/require"
)

const helloRun = `{"threadId":"thread","messages":[{"id":"m","role":"user","content":"hello"}]}`

// The run a request starts acts for whoever the resolver names; without a
// resolver, for nobody.
func TestPrincipalResolverNamesWhoTheRunActsFor(t *testing.T) {
	// A principal that names no namespace acts in "default".
	who := agents.Principal{ID: "ada@acme.io", Namespace: "default", Attributes: map[string]string{"tenant": "acme"}}
	for _, tc := range []struct {
		name    string
		options []Option
		want    agents.Principal
	}{
		{name: "none", want: agents.Principal{Namespace: "default"}},
		{name: "resolved", want: who, options: []Option{WithPrincipalResolver(func(r *http.Request) (agents.Principal, error) {
			return agents.Principal{ID: r.Header.Get("X-User"), Attributes: map[string]string{"tenant": r.Header.Get("X-Tenant")}}, nil
		})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			received := make(chan agents.Principal, 1)
			a := agents.NewAgent(&agents.AgentOptions{Name: "Helper", Runtime: namespaceRuntime(func(_ context.Context, in *agents.AgentInput) (*agents.AgentOutput, error) {
				received <- in.Principal
				return &agents.AgentOutput{}, nil
			})})
			r := httptest.NewRequest("POST", "/custom", strings.NewReader(helloRun))
			r.Header.Set("X-Tenant", "acme")
			r.Header.Set("X-User", "ada@acme.io")
			w := httptest.NewRecorder()
			AgentHandler(a, tc.options...).ServeHTTP(w, r)
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Equal(t, tc.want, <-received)
		})
	}
}

// A request whose principal cannot be resolved starts nothing.
func TestPrincipalResolverErrorRejectsTheRequest(t *testing.T) {
	started := false
	a := agents.NewAgent(&agents.AgentOptions{Name: "Helper", Runtime: namespaceRuntime(func(context.Context, *agents.AgentInput) (*agents.AgentOutput, error) {
		started = true
		return &agents.AgentOutput{}, nil
	})})
	h := AgentHandler(a, WithPrincipalResolver(func(*http.Request) (agents.Principal, error) {
		return agents.Principal{}, errors.New("no session")
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/custom", strings.NewReader(helloRun)))
	require.Equal(t, http.StatusForbidden, w.Code)
	require.False(t, started)
}

// principalScopeStore records the scope it lists connectors for.
type principalScopeStore struct{ scopes chan agents.Scope }

func (s principalScopeStore) ListServerConfigs(_ context.Context, scope agents.Scope) ([]mcpclient.ServerConfig, error) {
	s.scopes <- scope
	return nil, nil
}

// The connector routes list for the same principal a chat run acts for.
func TestConnectorRoutesSeeTheRequestsPrincipal(t *testing.T) {
	store := principalScopeStore{scopes: make(chan agents.Scope, 1)}
	h := NewHandler(registry{}, WithMCPClient(mcpclient.NewClient(store)),
		WithPrincipalResolver(func(*http.Request) (agents.Principal, error) {
			return agents.Principal{ID: "ada@acme.io", Namespace: "acme-ada", Attributes: map[string]string{"tenant": "acme"}}, nil
		}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/mcp/", nil))
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, agents.Scope{Principal: agents.Principal{ID: "ada@acme.io", Namespace: "acme-ada", Attributes: map[string]string{"tenant": "acme"}}}, <-store.scopes)
}

// A feature the host did not configure answers 501 with why.
func TestUnconfiguredFeaturesSayTheyAreNotEnabled(t *testing.T) {
	h := NewHandler(registry{})
	for path, want := range map[string]string{
		"/attachments":       "file uploads are not enabled",
		"/attachments/abc":   "file uploads are not enabled",
		"/mcp":               "connectors are not enabled",
		"/mcp/gmail/connect": "connectors are not enabled",
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		require.Equal(t, http.StatusNotImplemented, w.Code, path)
		require.Contains(t, w.Body.String(), want, path)
	}
}
