package temporal_runtime

import (
	"context"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/codemode"
	"go.temporal.io/sdk/workflow"
)

// temporalCodeRunner evaluates code mode's scripts in local activities. An
// evaluation is short, but too long for a workflow task when a script does not
// end, and is not to be repeated by a replay. A local activity records its
// result and not its input, which carries every earlier result of the script's
// calls and would grow the history with the square of their number.
type temporalCodeRunner struct {
	workflowCtx workflow.Context
	runner      codemode.Runner
}

func newTemporalCodeRunner(ctx workflow.Context, options *agents.CodeModeOptions) func(codemode.Runner) codemode.Runner {
	return func(runner codemode.Runner) codemode.Runner {
		timeout := options.Timeout
		if timeout <= 0 {
			timeout = codemode.DefaultTimeout
		}
		if ctx != nil {
			// The runner enforces the timeout; this is for one that hangs.
			ctx = workflow.WithLocalActivityOptions(ctx, workflow.LocalActivityOptions{ScheduleToCloseTimeout: 2*timeout + 10*time.Second})
		}
		return &temporalCodeRunner{workflowCtx: ctx, runner: runner}
	}
}

func (r *temporalCodeRunner) Run(_ context.Context, run *codemode.Run) (*codemode.Step, error) {
	var step *codemode.Step
	err := workflow.ExecuteLocalActivity(r.workflowCtx, r.EvaluateCode, run).Get(r.workflowCtx, &step)
	return step, err
}

// EvaluateCode is the local activity. Its name is recorded in history.
func (r *temporalCodeRunner) EvaluateCode(ctx context.Context, run *codemode.Run) (*codemode.Step, error) {
	return r.runner.Run(ctx, run)
}
