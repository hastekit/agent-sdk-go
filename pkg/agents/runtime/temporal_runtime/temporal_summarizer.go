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
	// ModelName is the config's model, for a worker that resolves its LLM
	// per run. Empty for an agent with one LLM.
	ModelName string `json:"model_name,omitempty"`
}

// SummaryLLM resolves the LLM a summary's call goes to, from
// SummaryCall.ModelName.
type SummaryLLM func(modelName string) (llm.Provider, error)

type TemporalConversationSummarizer struct {
	wrappedSummarizer history.HistorySummarizer
	llm               SummaryLLM
	middlewares       []agents.ModelCallMiddleware
}

// NewTemporalConversationSummarizer runs the summarizer as an activity. Its
// model call is the run's: to the LLM llm resolves, through middlewares.
func NewTemporalConversationSummarizer(wrappedSummarizer history.HistorySummarizer, llm SummaryLLM, middlewares ...agents.ModelCallMiddleware) *TemporalConversationSummarizer {
	return &TemporalConversationSummarizer{wrappedSummarizer: wrappedSummarizer, llm: llm, middlewares: middlewares}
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
	if t.llm != nil {
		resolved, err := t.llm(call.ModelName)
		if err != nil {
			return nil, err
		}
		caller = agents.NewModelCaller(agents.WrapLLM(resolved), t.middlewares, call.Call)
	}
	return t.wrappedSummarizer.Summarize(ctx, msgIdToRunId, msgs, contextTokens, caller)
}

type TemporalConversationSummarizerProxy struct {
	workflowCtx       workflow.Context
	prefix            string
	modelName         string
	wrappedSummarizer history.HistorySummarizer
}

// NewTemporalConversationSummarizerProxy schedules the summarizer activity.
// modelName is the config's model where the worker resolves its LLM per run,
// and empty otherwise.
func NewTemporalConversationSummarizerProxy(workflowCtx workflow.Context, prefix string, summarizer history.HistorySummarizer, modelName string) history.HistorySummarizer {
	return &TemporalConversationSummarizerProxy{
		workflowCtx:       workflowCtx,
		prefix:            prefix,
		modelName:         modelName,
		wrappedSummarizer: summarizer,
	}
}

func (t *TemporalConversationSummarizerProxy) Summarize(ctx context.Context, msgIdToRunId map[string]string, msgs []messages.Message, contextTokens int, llm history.ModelCaller) (*history.SummaryResult, error) {
	var summaryResult *history.SummaryResult
	call := &SummaryCall{Call: agents.ModelCallOf(llm), ModelName: t.modelName}
	err := workflow.ExecuteActivity(t.workflowCtx, t.prefix+"_SummarizerActivity", msgIdToRunId, msgs, contextTokens, call).Get(t.workflowCtx, &summaryResult)
	if err != nil {
		return nil, err
	}

	return summaryResult, nil
}

func (t *TemporalConversationSummarizerProxy) ShouldSummarize(ctx context.Context, ids map[string]string, msgs []messages.Message, tokens int) (bool, error) {
	return t.wrappedSummarizer.ShouldSummarize(ctx, ids, msgs, tokens)
}
