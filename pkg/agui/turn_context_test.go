package agui

import (
	"context"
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
