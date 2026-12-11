package temporal_runtime

import (
	"context"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"go.temporal.io/sdk/workflow"
)

// SummaryCall is the run's model call as the workflow sends it to the
// summarizer activity, which makes it there.
type SummaryCall struct {
	Call *agents.ModelCall `json:"call"`
	// Model is the config's model id, for a worker that resolves its model
	// per run. Empty for an agent with one model.
	Model string `json:"model,omitempty"`
}

// SummaryModel resolves the provider a summary's call goes to. model is
// SummaryCall.Model.
type SummaryModel func(model string) (llm.Provider, error)

type TemporalConversationSummarizer struct {
	wrappedSummarizer history.HistorySummarizer
	model             SummaryModel
	middlewares       []agents.ModelCallMiddleware
}

// NewTemporalConversationSummarizer runs the summarizer as an activity. Its
// model call is the run's: to model's provider, through middlewares.
func NewTemporalConversationSummarizer(wrappedSummarizer history.HistorySummarizer, model SummaryModel, middlewares ...agents.ModelCallMiddleware) *TemporalConversationSummarizer {
	return &TemporalConversationSummarizer{wrappedSummarizer: wrappedSummarizer, model: model, middlewares: middlewares}
}

// Summarize is the activity. call is nil from a workflow started before the
// workflow sent one; the summary is then made for nobody in particular.
func (t *TemporalConversationSummarizer) Summarize(ctx context.Context, msgIdToRunId map[string]string, msgs []messages.Message, contextTokens int, call *SummaryCall) (*history.SummaryResult, error) {
	if call == nil {
		call = &SummaryCall{}
	}
	if call.Call == nil {
		call.Call = &agents.ModelCall{Purpose: agents.ModelCallPurposeSummary}
	}
	var caller history.ModelCaller
	if t.model != nil {
		provider, err := t.model(call.Model)
		if err != nil {
			return nil, err
		}
		caller = agents.NewModelCaller(agents.WrapLLM(provider), t.middlewares, call.Call)
	}
	return t.wrappedSummarizer.Summarize(ctx, msgIdToRunId, msgs, contextTokens, caller)
}

type TemporalConversationSummarizerProxy struct {
	workflowCtx       workflow.Context
	prefix            string
	model             string
	wrappedSummarizer history.HistorySummarizer
}

// NewTemporalConversationSummarizerProxy schedules the summarizer activity.
// model is the config's model id where the worker resolves one per run, and
// empty otherwise.
func NewTemporalConversationSummarizerProxy(workflowCtx workflow.Context, prefix string, summarizer history.HistorySummarizer, model string) history.HistorySummarizer {
	return &TemporalConversationSummarizerProxy{
		workflowCtx:       workflowCtx,
		prefix:            prefix,
		model:             model,
		wrappedSummarizer: summarizer,
	}
}

func (t *TemporalConversationSummarizerProxy) Summarize(ctx context.Context, msgIdToRunId map[string]string, msgs []messages.Message, contextTokens int, model history.ModelCaller) (*history.SummaryResult, error) {
	var summaryResult *history.SummaryResult
	call := &SummaryCall{Call: agents.ModelCallOf(model), Model: t.model}
	err := workflow.ExecuteActivity(t.workflowCtx, t.prefix+"_SummarizerActivity", msgIdToRunId, msgs, contextTokens, call).Get(t.workflowCtx, &summaryResult)
	if err != nil {
		return nil, err
	}

	return summaryResult, nil
}

func (t *TemporalConversationSummarizerProxy) ShouldSummarize(ctx context.Context, ids map[string]string, msgs []messages.Message, tokens int) (bool, error) {
	return t.wrappedSummarizer.ShouldSummarize(ctx, ids, msgs, tokens)
}
