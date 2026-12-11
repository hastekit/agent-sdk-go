package temporal_runtime

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

type auxiliarySummarizer struct{}

func (auxiliarySummarizer) ShouldSummarize(context.Context, map[string]string, []messages.Message, int) (bool, error) {
	return true, nil
}

func (auxiliarySummarizer) Summarize(ctx context.Context, _ map[string]string, _ []messages.Message, _ int) (*history.SummaryResult, error) {
	_, err := agents.ExecuteAuxiliaryModelCall(ctx, agents.ModelCallPurposeSummary, &responses.Request{}, func(context.Context, *responses.Request) (*responses.Response, error) {
		return &responses.Response{}, nil
	})
	return nil, err
}

type purposeWrap struct{ seen *[]string }

func (w purposeWrap) WrapModelCall(next agents.ModelCallFunc) agents.ModelCallFunc {
	return func(ctx context.Context, call *agents.ModelCall, request *responses.Request) (*responses.Response, error) {
		*w.seen = append(*w.seen, call.Purpose+"/"+call.ThreadID)
		return next(ctx, call, request)
	}
}

// The activity runs the summary call through the middleware, with the call the
// workflow sent; without one, as from an older workflow, it skips them.
func TestSummarizerActivityBindsTheRunsCall(t *testing.T) {
	var seen []string
	activity := NewTemporalConversationSummarizer(auxiliarySummarizer{}, purposeWrap{&seen})

	_, err := activity.Summarize(t.Context(), nil, nil, 0, &agents.ModelCall{ThreadID: "thread"})
	require.NoError(t, err)
	_, err = activity.Summarize(t.Context(), nil, nil, 0, nil)
	require.NoError(t, err)

	require.Equal(t, []string{"summary/thread"}, seen)
}
