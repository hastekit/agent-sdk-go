package agui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/stretchr/testify/require"
)

// The request's context becomes the run's typed turn context. The handler
// neither renders it onto the message nor copies it into the run context: the
// agent does the first, for every caller, and nothing needs the second.
func TestRequestContextBecomesTheTurnsContext(t *testing.T) {
	received := make(chan *agents.AgentInput, 1)
	a := agents.NewAgent(&agents.AgentOptions{Name: "Helper", Runtime: namespaceRuntime(func(_ context.Context, in *agents.AgentInput) (*agents.AgentOutput, error) {
		received <- in
		return &agents.AgentOutput{}, nil
	})})
	body := `{"threadId":"thread","messages":[{"id":"m","role":"user","content":"hello"}],
		"context":[{"description":"channelId","value":"ch-1"}],"forwardedProps":{"threadId":"thread"}}`
	w := httptest.NewRecorder()
	AgentHandler(a).ServeHTTP(w, httptest.NewRequest("POST", "/custom", strings.NewReader(body)))
	require.Equal(t, 200, w.Code, w.Body.String())

	in := <-received
	require.Equal(t, []agents.ContextItem{{Description: "channelId", Value: "ch-1"}}, in.Context)
	require.Empty(t, in.InheritedContext)
	require.NotContains(t, in.RunContext, "Context")
	require.Contains(t, in.RunContext, "ForwardedProps")
	turn := in.Message.Messages[0].OfInputMessage
	require.NotNil(t, turn)
	require.Len(t, turn.Content, 1, "the agent renders the context block, not the handler")
}

// The host names each turn's sender and settles its context per request, with
// no handler built per user and no request body rewritten.
func TestSenderAndContextAreResolvedPerRequest(t *testing.T) {
	received := make(chan *agents.AgentInput, 2)
	a := agents.NewAgent(&agents.AgentOptions{Name: "Helper", Runtime: namespaceRuntime(func(_ context.Context, in *agents.AgentInput) (*agents.AgentOutput, error) {
		received <- in
		return &agents.AgentOutput{}, nil
	})})
	h := AgentHandler(a,
		WithSenderResolver(func(r *http.Request) (string, error) {
			if r.Header.Get("X-User") == "" {
				return "", errors.New("no session")
			}
			return r.Header.Get("X-User"), nil
		}),
		WithContextResolver(func(r *http.Request, threadID string, items []agents.ContextItem) ([]agents.ContextItem, error) {
			if threadID == "broken" {
				return nil, errors.New("store down")
			}
			return append(items, agents.ContextItem{Description: "userEmail", Value: r.Header.Get("X-User")}), nil
		}))
	serve := func(user, thread string) int {
		body := `{"threadId":"` + thread + `","messages":[{"id":"m","role":"user","content":"hello"}],"context":[{"description":"page","value":"/schedule"}]}`
		req := httptest.NewRequest("POST", "/custom", strings.NewReader(body))
		if user != "" {
			req.Header.Set("X-User", user)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code
	}

	for _, user := range []string{"ada@acme.io", "grace@acme.io"} {
		require.Equal(t, 200, serve(user, "thread-"+user))
		in := <-received
		require.Equal(t, user, in.Message.SenderID)
		require.Equal(t, []agents.ContextItem{{Description: "page", Value: "/schedule"}, {Description: "userEmail", Value: user}}, in.Context)
	}
	require.Equal(t, http.StatusForbidden, serve("", "thread"))
	require.Equal(t, http.StatusInternalServerError, serve("ada@acme.io", "broken"))
	require.Empty(t, received, "a refused request starts nothing")
}
