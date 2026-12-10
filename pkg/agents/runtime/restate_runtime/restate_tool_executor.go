package restate_runtime

import (
	"context"
	"errors"
	"fmt"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	restate "github.com/restatedev/sdk-go"
)

// ToolCancelledErrorCode marks the run-step failure a stopped tool call
// reports. Restate errors cross the journal as a code and message, not a
// Go type, so the code is what the handler matches on; 499 is the
// conventional "client closed request". Untyped because restate's Code
// type is in an internal package.
const ToolCancelledErrorCode = 499

// cancellationError converts a stopped tool call into a terminal run-step
// failure. Restate retries the whole invocation on a non-terminal error,
// replaying into this step and re-running the tool the user just stopped.
// Other errors pass through untouched.
func cancellationError(err error) error {
	if agents.IsToolCallAborted(err) {
		return abortError(err)
	}
	if err == nil || !stoppedWork(err) {
		return err
	}
	return restate.TerminalError(err, ToolCancelledErrorCode)
}

// stoppedWork reports whether an error is work the stop unwound — a tool call
// or a streaming model call. Both must reach Restate as a terminal failure it
// will not replay.
func stoppedWork(err error) bool {
	return errors.Is(err, agents.ErrToolCancelled) || errors.Is(err, agents.ErrModelCallStopped)
}

// wasCancelled reports whether a run step failed because of a stop.
func wasCancelled(err error) bool {
	return err != nil && restate.ErrorCode(err) == ToolCancelledErrorCode
}

// RestateToolExecutor executes tool calls as Restate run steps.
//
// Stopping is handled inside the step, where the tool actually runs (see
// RestateTool.Execute); abandoning the step from here would end the
// handler's wait and leave the work running. This side only reads the
// outcome, and stops the round on a cancelled call since the rest would
// only start and cancel themselves. That comes from a journaled step
// result, so a replay decides the same way.
//
// It holds no middlewares: the middlewares' wraps run inside the tool's step, and what
// comes back is already what the chain made of the call.
type RestateToolExecutor struct {
	restateCtx restate.WorkflowContext
}

func NewRestateToolExecutor(restateCtx restate.WorkflowContext) *RestateToolExecutor {
	return &RestateToolExecutor{restateCtx: restateCtx}
}

// runStarter is a tool whose call is one step, which can be started without
// waiting for it.
type runStarter interface {
	startRun(params *agents.ToolCall) restate.RunAsyncFuture[*agents.ToolCallResponse]
}

func (e *RestateToolExecutor) ExecuteAll(ctx context.Context, executions []agents.ExecutableToolCall) []agents.ToolExecutionResult {
	return agents.RunToolCallBatches(executions, func(batch []agents.ExecutableToolCall) []agents.ToolExecutionResult {
		futures := e.startTogether(batch)

		results := make([]agents.ToolExecutionResult, len(batch))
		for i, exec := range batch {
			run := exec.Tool.Execute
			if future := futures[i]; future != nil {
				run = func(context.Context, *agents.ToolCall) (*agents.ToolCallResponse, error) {
					return future.Result()
				}
			}
			resp, err := agents.ExecuteToolWithMiddleware(ctx, nil, exec, run)
			if wasAborted(err) {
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

// startTogether starts the steps of a batch with more than one, and waits
// until all have finished. A call with no future runs when it is reached.
func (e *RestateToolExecutor) startTogether(batch []agents.ExecutableToolCall) []restate.RunAsyncFuture[*agents.ToolCallResponse] {
	futures := make([]restate.RunAsyncFuture[*agents.ToolCallResponse], len(batch))
	starters := 0
	for _, exec := range batch {
		if _, ok := exec.Tool.(runStarter); ok {
			starters++
		}
	}
	if starters < 2 {
		return futures
	}
	started := make([]restate.Future, 0, starters)
	for i, exec := range batch {
		if starter, ok := exec.Tool.(runStarter); ok {
			futures[i] = starter.startRun(exec.ToolCall)
			started = append(started, futures[i])
		}
	}
	// Result may only be read from the handler; Wait drives every step at once.
	for _, err := range restate.Wait(e.restateCtx, started...) {
		if err != nil {
			break
		}
	}
	return futures
}

// wasAborted reports whether a run step failed because a middleware ended the run.
func wasAborted(err error) bool {
	return err != nil && restate.ErrorCode(err) == ToolCallAbortedErrorCode
}
