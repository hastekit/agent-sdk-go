package agents

import (
	"context"
	"errors"
	"maps"
	"time"
)

// ToolExecution represents a single tool execution to be run.
type ToolExecution struct {
	ExecutableToolCall ExecutableToolCall
	Fn                 func(ctx context.Context) (*ToolCallResponse, error)
}

type ExecutableToolCall struct {
	Index    int
	ToolName string
	Tool     Tool
	ToolCall *ToolCall
}

// ToolExecutionResult holds the result of a single tool execution.
type ToolExecutionResult struct {
	Response *ToolCallResponse
	Err      error

	// Cancelled marks a call the stop unwound, as opposed to one that
	// failed on its own: the loop reports it to the model as cancelled
	// rather than as a tool error.
	//
	// Set it from the call's own outcome, never from a live read of the
	// stop flag — the outcome is already in the runtime's ledger and so
	// replays with it, while a fresh read could answer differently.
	Cancelled bool
}

// ToolExecutor executes consecutive parallel-eligible calls concurrently. Other calls
// run exclusively in input order. Results and successful StateUpdates are merged
// in input order before the next batch starts (the last writer to a key wins).
type ToolExecutor interface {
	ExecuteAll(ctx context.Context, executions []ExecutableToolCall) []ToolExecutionResult
}

// MiddlewareAwareToolExecutor is an optional ToolExecutor capability: the executor
// runs the agent's tool call middlewares around each call. NewAgent injects the
// middlewares the agent was configured with.
//
// The local executor runs them directly. Durable executors leave them on the
// worker, inside the same step as the tool. An executor that does not implement
// this capability must arrange middleware at its own execution boundary.
type MiddlewareAwareToolExecutor interface {
	ToolExecutor

	// WithToolCallMiddlewares returns a copy bound to middlewares, rather than mutating,
	// so an executor shared between agents never runs another agent's middleware.
	WithToolCallMiddlewares(middlewares []ToolCallMiddleware) ToolExecutor
}

// BrokerAwareToolExecutor is an optional ToolExecutor capability: the
// executor wants the run's broker, to watch the stop flag. NewAgent
// injects the same broker the loop uses.
type BrokerAwareToolExecutor interface {
	ToolExecutor

	// WithStreamBroker returns a copy bound to broker, rather than
	// mutating, so an executor shared between agents is never re-pointed
	// at another agent's broker.
	WithStreamBroker(broker StreamBroker) ToolExecutor
}

// DefaultToolExecutor executes consecutive parallel-eligible tool calls concurrently.
type DefaultToolExecutor struct {
	// StopWatcher is how this executor learns the run was stopped.
	// NewAgent fills it in from the broker; set it directly to override.
	// Left nil, tool calls run to completion and the stop is honoured at
	// the loop's next iteration boundary.
	StopWatcher StopWatcher

	// CancelGracePeriod bounds how long a cancelled call may take to
	// unwind before it is abandoned. Zero or less selects
	// DefaultCancelGrace.
	CancelGracePeriod time.Duration

	// Middlewares wrap every call this executor runs, whatever the tool's source —
	// the agent's own function tools, its sub-agent tools, and every MCP
	// server's. This is the only place tool call middlewares run.
	//
	// Handoffs do not pass through them: transfer_to_agent is settled by the
	// loop before anything reaches an executor, and the target agent's own
	// middlewares apply to what it then does.
	Middlewares []ToolCallMiddleware
}

var (
	_ BrokerAwareToolExecutor     = (*DefaultToolExecutor)(nil)
	_ MiddlewareAwareToolExecutor = (*DefaultToolExecutor)(nil)
)

// WithToolCallMiddlewares implements MiddlewareAwareToolExecutor.
func (e *DefaultToolExecutor) WithToolCallMiddlewares(middlewares []ToolCallMiddleware) ToolExecutor {
	bound := *e
	bound.Middlewares = middlewares
	return &bound
}

// WithStreamBroker implements BrokerAwareToolExecutor. A watcher set by
// the caller wins; injection only fills a gap.
func (e *DefaultToolExecutor) WithStreamBroker(broker StreamBroker) ToolExecutor {
	bound := *e
	if bound.StopWatcher == nil {
		if watcher, ok := broker.(StopWatcher); ok {
			bound.StopWatcher = watcher
		}
	}
	return &bound
}

// ExecuteAll runs parallel-eligible batches concurrently, with stop middleware outside user middleware.
func (e *DefaultToolExecutor) ExecuteAll(ctx context.Context, executions []ExecutableToolCall) []ToolExecutionResult {
	middlewares := append([]ToolCallMiddleware{StopMiddleware{Watcher: e.StopWatcher, CancelGracePeriod: e.CancelGracePeriod}, TimestampMiddleware{}}, e.Middlewares...)
	return ExecuteToolBatches(executions, func(ex ExecutableToolCall) func() ToolExecutionResult {
		report := make(chan ToolExecutionResult, 1)
		go func() {
			resp, err := ExecuteWithTrace(ctx, ex.Tool, ex.ToolCall, func(ctx context.Context, call *ToolCall) (*ToolCallResponse, error) {
				return ExecuteToolWithMiddleware(ctx, middlewares, ex, ex.Tool.Execute)
			})
			report <- ToolExecutionResult{Response: resp, Err: err, Cancelled: errors.Is(err, ErrToolCancelled)}
		}()
		return func() ToolExecutionResult { return <-report }
	})
}

// ExecuteToolBatches is the shared scheduling contract for local and durable
// executors. start schedules a call and returns a function that awaits its result.
// Consecutive read-only calls and tools opting into parallel execution start
// together. Other calls are exclusive barriers; no call crosses one in input order.
// Each batch's successful state updates are merged before scheduling the next.
// No native goroutines are used here, so durable executors can supply futures.
func ExecuteToolBatches(executions []ExecutableToolCall, start func(ExecutableToolCall) func() ToolExecutionResult) []ToolExecutionResult {
	results := make([]ToolExecutionResult, len(executions))
	updates := map[string]string{}
	stopped := false
	for first := 0; first < len(executions); {
		if stopped {
			for i := first; i < len(executions); i++ {
				results[i] = ToolExecutionResult{Err: ErrToolCancelled, Cancelled: true}
			}
			break
		}
		end := first + 1
		if allowsParallelExecution(executions[first].Tool) {
			for end < len(executions) && allowsParallelExecution(executions[end].Tool) {
				end++
			}
		}
		waits := make([]func() ToolExecutionResult, end-first)
		for i := first; i < end; i++ {
			ex := executions[i]
			if ex.ToolCall != nil {
				call := *ex.ToolCall
				call.State = maps.Clone(call.State)
				if call.State == nil {
					call.State = map[string]string{}
				}
				maps.Copy(call.State, updates)
				ex.ToolCall = &call
			}
			waits[i-first] = start(ex)
		}
		for i, wait := range waits {
			result := wait()
			results[first+i] = result
			if result.Err == nil && result.Response != nil {
				maps.Copy(updates, result.Response.StateUpdates)
			}
			stopped = stopped || result.Cancelled
		}
		first = end
	}
	return results
}

func allowsParallelExecution(tool Tool) bool {
	descriptor := toolDescriptor(tool)
	return descriptor != nil && descriptor.Annotations.AllowsParallelExecution()
}
