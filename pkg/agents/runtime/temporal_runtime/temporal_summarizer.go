package temporal_runtime

import (
	"context"

	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"go.temporal.io/sdk/workflow"
)

type TemporalConversationSummarizer struct {
	wrappedSummarizer history.HistorySummarizer
}

// NewTemporalConversationSummarizer runs the summarizer as an activity, which
// makes its model call with the summarizer's own LLM.
func NewTemporalConversationSummarizer(wrappedSummarizer history.HistorySummarizer) *TemporalConversationSummarizer {
	return &TemporalConversationSummarizer{wrappedSummarizer: wrappedSummarizer}
}

// Summarize is the activity.
func (t *TemporalConversationSummarizer) Summarize(ctx context.Context, who principal.Principal, msgIdToRunId map[string]string, msgs []messages.Message, contextTokens int) (*history.SummaryResult, error) {
	return t.wrappedSummarizer.Summarize(ctx, who, msgIdToRunId, msgs, contextTokens)
}

// SummarizeForced is the forced-compaction activity.
func (t *TemporalConversationSummarizer) SummarizeForced(ctx context.Context, who principal.Principal, msgIdToRunId map[string]string, msgs []messages.Message, keepFraction float64) (*history.SummaryResult, error) {
	forced, ok := t.wrappedSummarizer.(history.ForcedSummarizer)
	if !ok {
		return nil, nil
	}
	return forced.SummarizeForced(ctx, who, msgIdToRunId, msgs, keepFraction)
}

type TemporalConversationSummarizerProxy struct {
	workflowCtx       workflow.Context
	prefix            string
	wrappedSummarizer history.HistorySummarizer
}

// NewTemporalConversationSummarizerProxy schedules the summarizer activity.
func NewTemporalConversationSummarizerProxy(workflowCtx workflow.Context, prefix string, summarizer history.HistorySummarizer) history.HistorySummarizer {
	return &TemporalConversationSummarizerProxy{
		workflowCtx:       workflowCtx,
		prefix:            prefix,
		wrappedSummarizer: summarizer,
	}
}

func (t *TemporalConversationSummarizerProxy) Summarize(ctx context.Context, who principal.Principal, msgIdToRunId map[string]string, msgs []messages.Message, contextTokens int) (*history.SummaryResult, error) {
	var summaryResult *history.SummaryResult
	err := workflow.ExecuteActivity(t.workflowCtx, t.prefix+"_SummarizerActivity", who, msgIdToRunId, msgs, contextTokens).Get(t.workflowCtx, &summaryResult)
	if err != nil {
		return nil, err
	}
	return summaryResult, nil
}

func (t *TemporalConversationSummarizerProxy) ShouldSummarize(ctx context.Context, ids map[string]string, msgs []messages.Message, tokens int) (bool, error) {
	return t.wrappedSummarizer.ShouldSummarize(ctx, ids, msgs, tokens)
}

// SummarizeForced schedules the forced-compaction activity, for a summarizer
// that can compact on demand.
func (t *TemporalConversationSummarizerProxy) SummarizeForced(ctx context.Context, who principal.Principal, msgIdToRunId map[string]string, msgs []messages.Message, keepFraction float64) (*history.SummaryResult, error) {
	if _, ok := t.wrappedSummarizer.(history.ForcedSummarizer); !ok {
		return nil, nil
	}
	var summaryResult *history.SummaryResult
	err := workflow.ExecuteActivity(t.workflowCtx, t.prefix+"_ForcedSummarizerActivity", who, msgIdToRunId, msgs, keepFraction).Get(t.workflowCtx, &summaryResult)
	if err != nil {
		return nil, err
	}
	return summaryResult, nil
}
