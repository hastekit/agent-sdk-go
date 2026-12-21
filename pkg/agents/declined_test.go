package agents_test

import (
	"context"
	"strings"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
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

// decliningProvider is a gateway whose middleware declines every request.
type decliningProvider struct{ llm.Provider }

func (decliningProvider) NewStreamingResponses(context.Context, *responses.Request) (chan *responses.ResponseChunk, error) {
	return nil, &llm.DeclinedError{Reply: "This account has run out of AI credits."}
}

// A declined turn's reply reaches the stream as a message, not only the
// transcript, so a client watching the run sees it.
func TestDeclinedTurnStreamsItsReply(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	agent := agents.NewAgent(&agents.AgentOptions{Name: "main", StreamBroker: broker}).WithLLM(agents.WrapLLM(decliningProvider{}))

	out := runAgent(t, agent, &agents.AgentInput{Principal: agents.Principal{Namespace: "test"}, ThreadID: "thread-declined-stream", StreamID: "stream-declined", Message: userMessage("hi")})
	requireStatus(t, out, agentstate.RunStatusCompleted)

	chunks, err := broker.Subscribe(context.Background(), "stream-declined")
	require.NoError(t, err)
	var streamed strings.Builder
	var opened, closed string
	for chunk := range chunks {
		switch {
		case chunk.OfOutputItemAdded != nil && chunk.OfOutputItemAdded.Item.Type == "message":
			opened = chunk.OfOutputItemAdded.Item.Id
		case chunk.OfOutputTextDelta != nil:
			streamed.WriteString(chunk.OfOutputTextDelta.Delta)
		case chunk.OfOutputItemDone != nil && chunk.OfOutputItemDone.Item.Type == "message":
			closed = chunk.OfOutputItemDone.Item.Id
		}
	}
	require.Equal(t, "This account has run out of AI credits.", streamed.String())
	require.NotEmpty(t, opened)
	require.Equal(t, opened, closed)
	require.Contains(t, requestText(t, &responses.Request{Input: responses.InputUnion{OfInputMessageList: out.Output}}), "run out of AI credits")
}

// A declined call outside the loop streams nothing and returns the error.
func TestDeclinedCallModelStreamsNothing(t *testing.T) {
	published := 0
	_, err := agents.InvokeModelCall(t.Context(), decliningProvider{}, &agents.ModelCall{Purpose: "summary"}, &responses.Request{}, func(*responses.ResponseChunk) { published++ })
	_, ok := llm.AsDeclined(err)
	require.True(t, ok, "err = %v", err)
	require.Zero(t, published)
}
