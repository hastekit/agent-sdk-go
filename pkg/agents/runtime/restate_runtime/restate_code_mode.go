package restate_runtime

import (
	"context"

	"github.com/hastekit/agent-sdk-go/pkg/agents/codemode"
	restate "github.com/restatedev/sdk-go"
)

// restateCodeRunner evaluates code mode's scripts in run steps, so a replay
// reads where each evaluation stopped rather than repeating it. The journal
// holds only that, not the results the evaluation was given.
type restateCodeRunner struct {
	restateCtx restate.WorkflowContext
	runner     codemode.Runner
}

func newRestateCodeRunner(ctx restate.WorkflowContext) func(codemode.Runner) codemode.Runner {
	return func(runner codemode.Runner) codemode.Runner {
		return &restateCodeRunner{restateCtx: ctx, runner: runner}
	}
}

func (r *restateCodeRunner) Run(_ context.Context, run *codemode.Run) (*codemode.Step, error) {
	return restate.Run(r.restateCtx, func(ctx restate.RunContext) (*codemode.Step, error) {
		return r.runner.Run(ctx, run)
	}, restate.WithName("EvaluateCode"))
}
