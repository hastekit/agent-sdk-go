package temporal_runtime

import (
	"context"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"go.temporal.io/sdk/workflow"
)

type TemporalConversationSummarizer struct {
	wrappedSummarizer history.HistorySummarizer
	middlewares       []agents.ModelCallMiddleware
}

// NewTemporalConversationSummarizer runs the summarizer as an activity, its
// model call through middlewares.
func NewTemporalConversationSummarizer(wrappedSummarizer history.HistorySummarizer, middlewares ...agents.ModelCallMiddleware) *TemporalConversationSummarizer {
	return &TemporalConversationSummarizer{wrappedSummarizer: wrappedSummarizer, middlewares: middlewares}
}

// Summarize is the activity. call is the run's, as the workflow bound it; nil
// from a workflow started before it was sent.
func (t *TemporalConversationSummarizer) Summarize(ctx context.Context, msgIdToRunId map[string]string, msgs []messages.Message, contextTokens int, call *agents.ModelCall) (*history.SummaryResult, error) {
	if call != nil {
		ctx = agents.WithAuxiliaryModelCalls(ctx, t.middlewares, call)
	}
	return t.wrappedSummarizer.Summarize(ctx, msgIdToRunId, msgs, contextTokens)
}

type TemporalConversationSummarizerProxy struct {
	workflowCtx       workflow.Context
	prefix            string
	wrappedSummarizer history.HistorySummarizer
}

func NewTemporalConversationSummarizerProxy(workflowCtx workflow.Context, prefix string, summarizer history.HistorySummarizer) history.HistorySummarizer {
	return &TemporalConversationSummarizerProxy{
		workflowCtx:       workflowCtx,
		prefix:            prefix,
		wrappedSummarizer: summarizer,
	}
}

func (t *TemporalConversationSummarizerProxy) Summarize(ctx context.Context, msgIdToRunId map[string]string, msgs []messages.Message, contextTokens int) (*history.SummaryResult, error) {
	var summaryResult *history.SummaryResult
	err := workflow.ExecuteActivity(t.workflowCtx, t.prefix+"_SummarizerActivity", msgIdToRunId, msgs, contextTokens, agents.AuxiliaryModelCall(ctx)).Get(t.workflowCtx, &summaryResult)
	if err != nil {
		return nil, err
	}

	return summaryResult, nil
}

func (t *TemporalConversationSummarizerProxy) ShouldSummarize(ctx context.Context, ids map[string]string, msgs []messages.Message, tokens int) (bool, error) {
	return t.wrappedSummarizer.ShouldSummarize(ctx, ids, msgs, tokens)
}
