package restate_runtime

import (
	"context"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	restate "github.com/restatedev/sdk-go"
)

type RestatePrompt struct {
	restateCtx    restate.WorkflowContext
	wrappedPrompt agents.SystemPromptProvider
}

// NewRestatePrompt makes the prompt a durable step. With no instruction and
// no prompt middleware it is nil, so the agent uses its default prompt, as it
// does in process.
func NewRestatePrompt(restateCtx restate.WorkflowContext, instruction agents.SystemPromptProvider, middlewares ...agents.PromptMiddleware) agents.SystemPromptProvider {
	wrapped := agents.WrapPromptProvider(instruction, middlewares...)
	if wrapped == nil {
		return nil
	}
	return &RestatePrompt{restateCtx: restateCtx, wrappedPrompt: wrapped}
}

func (r *RestatePrompt) GetPrompt(ctx context.Context, deps *agents.Dependencies) (string, error) {
	return restate.Run(r.restateCtx, func(ctx restate.RunContext) (string, error) {
		return r.wrappedPrompt.GetPrompt(ctx, deps)
	}, restate.WithName("GetPrompt"))
}
