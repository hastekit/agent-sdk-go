package restate_runtime

import (
	"context"
	"fmt"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	restate "github.com/restatedev/sdk-go"
)

type RestateTool struct {
	middlewares []agents.ToolCallMiddleware
	restateCtx  restate.WorkflowContext
	wrappedTool agents.Tool
}

func NewRestateTool(restateCtx restate.WorkflowContext, wrappedTool agents.Tool, broker agents.StreamBroker, middlewares ...agents.ToolCallMiddleware) *RestateTool {
	return &RestateTool{
		restateCtx:  restateCtx,
		wrappedTool: wrappedTool,
		middlewares: append([]agents.ToolCallMiddleware{agents.StopMiddleware{Watcher: agents.StopWatcherFrom(broker)}, agents.TimestampMiddleware{}}, middlewares...),
	}
}

func (t *RestateTool) Execute(ctx context.Context, params *agents.ToolCall) (*agents.ToolCallResponse, error) {
	return restate.Run(t.restateCtx, func(runCtx restate.RunContext) (*agents.ToolCallResponse, error) {
		return t.execute(runCtx, params)
	}, toolRunOptions(t.wrappedTool, params.Name)...)
}

// startRun starts the call's step without waiting for it.
func (t *RestateTool) startRun(params *agents.ToolCall) restate.RunAsyncFuture[*agents.ToolCallResponse] {
	return restate.RunAsync(t.restateCtx, func(runCtx restate.RunContext) (*agents.ToolCallResponse, error) {
		return t.execute(runCtx, params)
	}, toolRunOptions(t.wrappedTool, params.Name)...)
}

// Unwrap implements agents.ToolWrapper.
func (t *RestateTool) Unwrap() agents.Tool { return t.wrappedTool }

// toolRunOptions are the options of a tool call's step. A sub-agent call's
// step may be the sub-agent's whole run, and a retry would start that work
// over, so it is tried once: a failure is the call's result, which the model
// is told, rather than the sub-agent's work running twice.
func toolRunOptions(tool agents.Tool, name string) []restate.RunOption {
	options := []restate.RunOption{restate.WithName(name + "_ToolCall")}
	if agents.IsSubAgentTool(tool) {
		options = append(options, restate.WithMaxRetryAttempts(1))
	}
	return options
}

func (t *RestateTool) execute(ctx context.Context, params *agents.ToolCall) (*agents.ToolCallResponse, error) {
	resp, err := agents.ExecuteWithTrace(ctx, t.wrappedTool, params, func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		// The same projection the local executor shows a middleware, so a
		// policy keyed on the tool's name reads the same here as it does there.
		return agents.ExecuteToolCallWithMiddleware(ctx, t.middlewares, agents.SerializeTool(t.wrappedTool.GetToolDescriptor(), call), call, t.wrappedTool.Execute)
	})

	return resp, cancellationError(err)
}

// GetToolDescriptor reports the wrapped tool's own identity, not this
// wrapper's: the wrapper is a way of running the tool, not a different tool,
// and it is what the loop reads and what a middleware is shown.
func (t *RestateTool) GetToolDescriptor() *agents.BaseTool {
	return t.wrappedTool.GetToolDescriptor()
}

// RestateBackgroundTool is the wrapper for a tool that also starts background
// tasks. The loop asks a tool whether it is an agents.BackgroundTool before
// letting it answer with a task id, and it asks this wrapper, not the tool
// behind it — so the wrapper has to be one too.
//
// Its AwaitTask is never called here. Waiting happens in the background
// service, on the real tool, in an invocation that outlives this run; this
// exists so the loop recognises the capability.
type RestateBackgroundTool struct {
	key string
	*RestateTool
}

var _ agents.BackgroundTool = (*RestateBackgroundTool)(nil)

func (t *RestateBackgroundTool) AwaitTask(context.Context, agents.BackgroundTaskRef, agents.ProgressReporter) (agents.BackgroundResult, error) {
	return agents.BackgroundResult{}, fmt.Errorf(
		"a background task is waited on by its own invocation, not inside the run that started it")
}

// newRestateTool wraps a tool for the workflow, keeping whichever capabilities
// the loop will ask it about.
func newRestateTool(restateCtx restate.WorkflowContext, agentName string, wrappedTool agents.Tool, broker agents.StreamBroker, middlewares ...agents.ToolCallMiddleware) agents.Tool {
	tool := NewRestateTool(restateCtx, wrappedTool, broker, middlewares...)
	if _, ok := wrappedTool.(agents.BackgroundTool); ok {
		return &RestateBackgroundTool{RestateTool: tool, key: backgroundToolKey(agentName, backgroundToolName(wrappedTool))}
	}
	return tool
}
