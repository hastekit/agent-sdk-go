package agents_test

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

// decliningLLM declines every request, as a gateway middleware over budget does.
type decliningLLM struct{ calls int }

func (d *decliningLLM) NewStreamingResponses(context.Context, *agents.ModelCall, *responses.Request, func(*responses.ResponseChunk)) (*responses.Response, error) {
	d.calls++
	return nil, &llm.DeclinedError{Reply: "This account has run out of AI credits."}
}

// A turn the gateway declines is answered with its reply in the model's
// place; the run ends normally, not in an error.
func TestDeclinedTurnIsAnsweredWithItsReply(t *testing.T) {
	model := &decliningLLM{}
	agent := agents.NewAgent(&agents.AgentOptions{Name: "main"}).WithLLM(model)

	out := runAgent(t, agent, &agents.AgentInput{Principal: agents.Principal{Namespace: "test"}, ThreadID: "thread-declined", Message: userMessage("hi")})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	require.Equal(t, 1, model.calls, "a declined request is not retried")
	require.Contains(t, requestText(t, &responses.Request{Input: responses.InputUnion{OfInputMessageList: out.Output}}), "run out of AI credits")
}

// A call made outside the loop gets the error, to decide for itself.
func TestDeclinedCallModelReturnsTheError(t *testing.T) {
	agent := agents.NewAgent(&agents.AgentOptions{Name: "main"}).WithLLM(&decliningLLM{})
	_, err := agent.CallModel(t.Context(), &agents.ModelCall{Purpose: "one-off"}, &responses.Request{})
	declined, ok := llm.AsDeclined(err)
	require.True(t, ok, "err = %v", err)
	require.Contains(t, declined.Reply, "AI credits")
}
