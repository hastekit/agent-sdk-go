package agents

import "maps"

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
// Each batch's State has the StateUpdates of every earlier batch. Calls in
// one batch see the same State, and their updates are applied in call order.
// After a cancelled call, every later batch is reported cancelled without
// running. run must return one result per call, in order.
func RunToolCallBatches(executions []ExecutableToolCall, run func(batch []ExecutableToolCall) []ToolExecutionResult) []ToolExecutionResult {
	results := make([]ToolExecutionResult, 0, len(executions))
	updates := map[string]string{}
	for start := 0; start < len(executions); {
		end := start + 1
		if RunsInParallel(executions[start].Tool) {
			for end < len(executions) && RunsInParallel(executions[end].Tool) {
				end++
			}
		}

		batch := make([]ExecutableToolCall, 0, end-start)
		for _, ex := range executions[start:end] {
			batch = append(batch, withState(ex, updates))
		}

		cancelled := false
		for _, result := range run(batch) {
			if result.Err == nil && result.Response != nil {
				maps.Copy(updates, result.Response.StateUpdates)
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

// withState gives the call its own copy of State with updates applied, so the
// caller's snapshot is never changed.
func withState(ex ExecutableToolCall, updates map[string]string) ExecutableToolCall {
	if ex.ToolCall == nil {
		return ex
	}
	call := *ex.ToolCall
	call.State = maps.Clone(call.State)
	if call.State == nil {
		call.State = map[string]string{}
	}
	maps.Copy(call.State, updates)
	ex.ToolCall = &call
	return ex
}
