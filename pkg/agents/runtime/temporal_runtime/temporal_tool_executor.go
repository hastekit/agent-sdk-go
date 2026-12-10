package temporal_runtime

import (
	"context"
	"errors"
	"fmt"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

// ToolCancelledErrorType marks the activity failure a stopped tool call
// reports, so the workflow can tell it from a tool that failed on its own.
const ToolCancelledErrorType = "ToolCancelled"

// cancellationError converts a stopped tool call into an activity failure
// Temporal will not retry. Nothing here sets a RetryPolicy, so the server
// default of unlimited attempts applies: a retryable error would re-run
// the tool the user just stopped. Other errors pass through untouched.
func cancellationError(err error) error {
	if agents.IsToolCallAborted(err) {
		return abortError(err)
	}
	if err == nil || !stoppedWork(err) {
		return err
	}
	return temporal.NewNonRetryableApplicationError(err.Error(), ToolCancelledErrorType, nil)
}

// stoppedWork reports whether an error is work the stop unwound — a tool call
// or a streaming model call. Both must reach the runtime as a failure it will
// not retry.
func stoppedWork(err error) bool {
	return errors.Is(err, agents.ErrToolCancelled) || errors.Is(err, agents.ErrModelCallStopped)
}

// wasCancelled reports whether an activity failed because the run was
// stopped. ActivityError wraps the cause, so errors.As reaches it.
func wasCancelled(err error) bool {
	return WasStopped(err)
}

// WasStopped reports whether an activity failed because the run was stopped,
// rather than because the work itself failed. It is exported for workers that
// register activities of their own — a no-code host builds its agents from
// configuration and cannot use this package's, but still has to tell a stop
// from a failure on the way back.
func WasStopped(err error) bool {
	var appErr *temporal.ApplicationError
	return errors.As(err, &appErr) && appErr.Type() == ToolCancelledErrorType
}

// TemporalToolExecutor executes tool calls as Temporal activities.
//
// Stopping is handled inside the activity, where the tool actually runs
// (see TemporalTool.Execute); cancelling from here would end the
// workflow's wait and leave the work running. This side only reads the
// outcome, and stops the round on a cancelled call since the rest would
// only start and cancel themselves. That comes from a journaled activity
// result, so a replay decides the same way.
//
// It holds no middlewares: the middlewares' wraps run inside the tool's activity, on the
// worker, and what comes back is already what the chain made of the call.
type TemporalToolExecutor struct {
	workflowCtx workflow.Context
}

func NewTemporalToolExecutor(workflowCtx workflow.Context) *TemporalToolExecutor {
	return &TemporalToolExecutor{workflowCtx: workflowCtx}
}

// ParallelToolCallsChange is the workflow.GetVersion change id under which
// a batch of read-only calls starts its activities together. A run recorded
// before it replays them one after another, as it ran.
const ParallelToolCallsChange = "parallel-read-only-tool-calls"

// activityStarter is a tool proxy whose call is one activity, which can be
// started without waiting for it.
type activityStarter interface {
	startActivity(params *agents.ToolCall) workflow.Future
}

func (e *TemporalToolExecutor) ExecuteAll(ctx context.Context, executions []agents.ExecutableToolCall) []agents.ToolExecutionResult {
	return agents.RunToolCallBatches(executions, func(batch []agents.ExecutableToolCall) []agents.ToolExecutionResult {
		// A read-only batch starts all its activities, then waits for them in order.
		futures := make([]workflow.Future, len(batch))
		if e.startsTogether(batch) {
			for i, exec := range batch {
				if starter, ok := exec.Tool.(activityStarter); ok {
					futures[i] = starter.startActivity(exec.ToolCall)
				}
			}
		}

		results := make([]agents.ToolExecutionResult, len(batch))
		for i, exec := range batch {
			run := exec.Tool.Execute
			if future := futures[i]; future != nil {
				run = func(context.Context, *agents.ToolCall) (*agents.ToolCallResponse, error) {
					return awaitToolActivity(e.workflowCtx, future)
				}
			}
			resp, err := agents.ExecuteToolWithMiddleware(ctx, nil, exec, run)
			if WasAborted(err) {
				err = fmt.Errorf("%w: %w", agents.ErrToolCallAborted, err)
			}
			results[i] = agents.ToolExecutionResult{
				Response:  resp,
				Err:       err,
				Cancelled: wasCancelled(err),
			}
		}
		return results
	})
}

// startsTogether reports whether the batch has more than one activity to
// start, and the run was not recorded before ParallelToolCallsChange.
func (e *TemporalToolExecutor) startsTogether(batch []agents.ExecutableToolCall) bool {
	starters := 0
	for _, exec := range batch {
		if _, ok := exec.Tool.(activityStarter); ok {
			starters++
		}
	}
	return starters > 1 && workflow.GetVersion(e.workflowCtx, ParallelToolCallsChange, workflow.DefaultVersion, 1) == 1
}
