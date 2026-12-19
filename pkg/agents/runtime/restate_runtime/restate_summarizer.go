package restate_runtime

import (
	"context"

	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	restate "github.com/restatedev/sdk-go"
)

type RestateConversationSummarizer struct {
	restateCtx        restate.WorkflowContext
	wrappedSummarizer history.HistorySummarizer
}

// NewRestateConversationSummarizer runs the summarizer as one durable step,
// which makes its model call with the summarizer's own LLM.
func NewRestateConversationSummarizer(restateCtx restate.WorkflowContext, wrappedSummarizer history.HistorySummarizer) *RestateConversationSummarizer {
	return &RestateConversationSummarizer{restateCtx: restateCtx, wrappedSummarizer: wrappedSummarizer}
}

func (t *RestateConversationSummarizer) Summarize(ctx context.Context, who principal.Principal, msgIdToRunId map[string]string, msgs []messages.Message, contextTokens int) (*history.SummaryResult, error) {
	return restate.Run(t.restateCtx, func(ctx restate.RunContext) (*history.SummaryResult, error) {
		return t.wrappedSummarizer.Summarize(ctx, who, msgIdToRunId, msgs, contextTokens)
	})
}

func (t *RestateConversationSummarizer) ShouldSummarize(ctx context.Context, ids map[string]string, msgs []messages.Message, tokens int) (bool, error) {
	return t.wrappedSummarizer.ShouldSummarize(ctx, ids, msgs, tokens)
}

// SummarizeForced runs forced compaction as one durable step, for a summarizer
// that can compact on demand.
func (t *RestateConversationSummarizer) SummarizeForced(ctx context.Context, who principal.Principal, msgIdToRunId map[string]string, msgs []messages.Message, keepFraction float64) (*history.SummaryResult, error) {
	forced, ok := t.wrappedSummarizer.(history.ForcedSummarizer)
	if !ok {
		return nil, nil
	}
	return restate.Run(t.restateCtx, func(ctx restate.RunContext) (*history.SummaryResult, error) {
		return forced.SummarizeForced(ctx, who, msgIdToRunId, msgs, keepFraction)
	}, restate.WithName("SummarizeForced"))
}
