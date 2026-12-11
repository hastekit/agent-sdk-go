package restate_runtime

import (
	"context"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	restate "github.com/restatedev/sdk-go"
)

type RestateConversationSummarizer struct {
	restateCtx        restate.WorkflowContext
	wrappedSummarizer history.HistorySummarizer
	provider          llm.Provider
	providerConfigKey string
	middlewares       []agents.ModelCallMiddleware
}

// NewRestateConversationSummarizer runs the summarizer as one durable step.
// Its model call is the run's: to provider, through middlewares, inside the
// step.
func NewRestateConversationSummarizer(restateCtx restate.WorkflowContext, wrappedSummarizer history.HistorySummarizer, provider llm.Provider, providerConfigKey string, middlewares ...agents.ModelCallMiddleware) *RestateConversationSummarizer {
	return &RestateConversationSummarizer{
		restateCtx:        restateCtx,
		wrappedSummarizer: wrappedSummarizer,
		provider:          provider,
		providerConfigKey: providerConfigKey,
		middlewares:       middlewares,
	}
}

func (t *RestateConversationSummarizer) Summarize(ctx context.Context, msgIdToRunId map[string]string, msgs []messages.Message, contextTokens int, model history.ModelCaller) (*history.SummaryResult, error) {
	// The loop's caller goes through the LLM proxy, a step of its own, which
	// cannot run inside this one: make the same call directly here.
	call := agents.ModelCallOf(model)
	return restate.Run(t.restateCtx, func(ctx restate.RunContext) (*history.SummaryResult, error) {
		// The step's context inherits no values; see RestateLLM.invoke.
		runCtx := gateway.WithProviderConfigKey(ctx, t.providerConfigKey)
		var caller history.ModelCaller
		if t.provider != nil {
			caller = agents.NewModelCaller(agents.WrapLLM(t.provider), t.middlewares, call)
		}
		return t.wrappedSummarizer.Summarize(runCtx, msgIdToRunId, msgs, contextTokens, caller)
	})
}

func (t *RestateConversationSummarizer) ShouldSummarize(ctx context.Context, ids map[string]string, msgs []messages.Message, tokens int) (bool, error) {
	return t.wrappedSummarizer.ShouldSummarize(ctx, ids, msgs, tokens)
}
