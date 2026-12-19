package agents

import (
	"maps"

	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
)

// ToolWrapper is a tool that runs another one, such as a durable runtime's
// proxy. Unwrap returns the tool it runs.
type ToolWrapper interface {
	Tool
	Unwrap() Tool
}

// RunsInParallel reports whether calls to tool may run at the same time as
// neighbouring calls that may too. Read-only tools may, and so may async
// sub-agents, which only start their work.
func RunsInParallel(tool Tool) bool {
	if descriptor := toolDescriptor(tool); descriptor != nil && descriptor.Annotations.IsReadOnly() {
		return true
	}
	for tool != nil {
		if _, ok := tool.(*AsyncAgentTool); ok {
			return true
		}
		wrapper, ok := tool.(ToolWrapper)
		if !ok {
			return false
		}
		tool = wrapper.Unwrap()
	}
	return false
}

// RunToolCallBatches splits executions, in order, into batches and runs each
// with run. A run of consecutive calls that RunsInParallel is one batch;
// every other call is a batch of its own, so a write separates the reads
// around it.
//
// Each batch sees the ToolStateUpdates and AppStateUpdates of every earlier
// batch, in its RunState and AppState. Calls in one batch see the same, and
// their updates are applied in call order.
// After a cancelled call, every later batch is reported cancelled without
// running. run must return one result per call, in order.
func RunToolCallBatches(executions []ExecutableToolCall, run func(batch []ExecutableToolCall) []ToolExecutionResult) []ToolExecutionResult {
	results := make([]ToolExecutionResult, 0, len(executions))
	toolUpdates, appUpdates := map[string]string{}, map[string]any{}
	for start := 0; start < len(executions); {
		end := start + 1
		if RunsInParallel(executions[start].Tool) {
			for end < len(executions) && RunsInParallel(executions[end].Tool) {
				end++
			}
		}

		batch := make([]ExecutableToolCall, 0, end-start)
		for _, ex := range executions[start:end] {
			batch = append(batch, withState(ex, toolUpdates, appUpdates))
		}

		cancelled := false
		for _, result := range run(batch) {
			if result.Err == nil && result.Response != nil {
				maps.Copy(toolUpdates, result.Response.ToolStateUpdates)
				maps.Copy(appUpdates, result.Response.AppStateUpdates)
			}
			cancelled = cancelled || result.Cancelled
			results = append(results, result)
		}
		start = end

		if cancelled {
			for range executions[start:] {
				results = append(results, ToolExecutionResult{Err: ErrToolCancelled, Cancelled: true})
			}
			break
		}
	}
	return results
}

// withState gives the call its own copies of RunState and AppState with
// updates applied, so the caller's snapshots are never changed.
func withState(ex ExecutableToolCall, toolUpdates map[string]string, appUpdates map[string]any) ExecutableToolCall {
	if ex.ToolCall == nil || (len(toolUpdates) == 0 && len(appUpdates) == 0) {
		return ex
	}
	call := *ex.ToolCall
	call.RunState = call.RunState.Clone()
	if call.RunState == nil {
		call.RunState = agentstate.NewRunState()
	}
	call.RunState.ApplyToolState(toolUpdates)
	call.AppState = applyAppState(maps.Clone(call.AppState), appUpdates)
	ex.ToolCall = &call
	return ex
}
