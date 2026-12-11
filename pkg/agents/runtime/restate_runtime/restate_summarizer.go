package restate_runtime

import (
	"context"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	restate "github.com/restatedev/sdk-go"
)

type RestateConversationSummarizer struct {
	restateCtx        restate.WorkflowContext
	wrappedSummarizer history.HistorySummarizer
}

func NewRestateConversationSummarizer(restateCtx restate.WorkflowContext, wrappedSummarizer history.HistorySummarizer) *RestateConversationSummarizer {
	return &RestateConversationSummarizer{
		restateCtx:        restateCtx,
		wrappedSummarizer: wrappedSummarizer,
	}
}

func (t *RestateConversationSummarizer) Summarize(ctx context.Context, msgIdToRunId map[string]string, msgs []messages.Message, contextTokens int) (*history.SummaryResult, error) {
	return restate.Run(t.restateCtx, func(runCtx restate.RunContext) (*history.SummaryResult, error) {
		// The step runs in-process: its model call keeps the run's middleware.
		return t.wrappedSummarizer.Summarize(agents.CarryAuxiliaryModelCalls(runCtx, ctx), msgIdToRunId, msgs, contextTokens)
	})
}

func (t *RestateConversationSummarizer) ShouldSummarize(ctx context.Context, ids map[string]string, msgs []messages.Message, tokens int) (bool, error) {
	return t.wrappedSummarizer.ShouldSummarize(ctx, ids, msgs, tokens)
}
