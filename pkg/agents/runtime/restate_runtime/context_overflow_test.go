package restate_runtime

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	restate "github.com/restatedev/sdk-go"
	"github.com/stretchr/testify/require"
)

type overflowProvider struct {
	llm.Provider
	calls int
}

func (p *overflowProvider) NewStreamingResponses(context.Context, *responses.Request) (chan *responses.ResponseChunk, error) {
	p.calls++
	return nil, &llm.APIError{StatusCode: 400, Message: "prompt is too long: 210000 tokens > 200000 maximum"}
}

// An overflow is terminal for the step, with its own code, so the workflow
// compacts instead of Restate replaying the same refused request.
func TestRestateLLMStepReportsContextOverflow(t *testing.T) {
	provider := &overflowProvider{}
	worker := NewRestateLLM(nil, provider, nil, "stream").(*RestateLLM)

	_, err := worker.invoke(context.Background(), &agents.ModelCall{}, &responses.Request{}, func(*responses.ResponseChunk) {})

	require.True(t, restate.IsTerminalError(err), "an overflow must not be retried")
	require.EqualValues(t, ContextOverflowErrorCode, restate.ErrorCode(err))
	require.Equal(t, 1, provider.calls)
}
