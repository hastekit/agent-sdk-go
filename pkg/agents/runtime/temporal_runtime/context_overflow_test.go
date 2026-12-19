package temporal_runtime_test

import (
	"context"
	"errors"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/runtime/temporal_runtime"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
)

// overflowProvider refuses every request as too long for the model.
type overflowProvider struct {
	llm.Provider
	calls int
}

func (p *overflowProvider) NewStreamingResponses(context.Context, *responses.Request) (chan *responses.ResponseChunk, error) {
	p.calls++
	return nil, &llm.APIError{StatusCode: 400, Message: "prompt is too long: 210000 tokens > 200000 maximum"}
}

// An overflow would be refused again on every retry, and activity retries are
// unlimited by default: it must come back typed and final, for the workflow to
// compact instead.
func TestTemporalLLMActivityReportsContextOverflow(t *testing.T) {
	provider := &overflowProvider{}
	worker := temporal_runtime.NewTemporalLLM(provider, streambroker.NewMemoryStreamBroker())

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestActivityEnvironment()
	env.RegisterActivity(worker.NewStreamingResponsesActivity)
	_, err := env.ExecuteActivity(worker.NewStreamingResponsesActivity, &responses.Request{}, &agents.ModelCall{})

	var appErr *temporal.ApplicationError
	require.True(t, errors.As(err, &appErr))
	require.True(t, appErr.NonRetryable(), "an overflow must not be retried")
	require.Equal(t, temporal_runtime.ContextOverflowErrorType, appErr.Type())
	require.Equal(t, 1, provider.calls)
}
