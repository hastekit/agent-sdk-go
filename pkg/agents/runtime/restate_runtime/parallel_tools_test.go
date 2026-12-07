package restate_runtime

import (
	"context"
	"log/slog"
	"testing"

	"github.com/hastekit/agent-sdk-go/internal/testutil"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/mocks"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type subAgentRunContext struct{ context.Context }

func (subAgentRunContext) Log() *slog.Logger         { return slog.Default() }
func (subAgentRunContext) Request() *restate.Request { return nil }

func TestRestateExecutorOverlapsSubAgentRunsInsideSteps(t *testing.T) {
	for kind, newCalls := range map[string]func(bool) ([]agents.ExecutableToolCall, *testutil.ParallelAgentRuntime){"agent tool": testutil.ParallelAgentCalls, "catalog": testutil.ParallelCatalogCalls} {
		for _, same := range []bool{false, true} {
			t.Run(kind+"/"+map[bool]string{false: "different agents", true: "same agent"}[same], func(t *testing.T) {
				calls, runtime := newCalls(same)
				ctx := mocks.NewMockContext(t)
				workflowCtx := restate.WithMockContext(ctx)
				// Mock only Restate's journal boundary. Execute the actual step bodies
				// concurrently with a worker RunContext, as RunAsync does in production.
				for range calls {
					future := mocks.NewMockRunAsyncFuture(t)
					done := make(chan agents.ToolExecutionResult, 1)
					ctx.On("RunAsync", mock.Anything, mock.Anything).Return(future).Once().Run(func(args mock.Arguments) {
						fn := args.Get(0).(func(restate.RunContext) (any, error))
						go func() {
							value, err := fn(subAgentRunContext{context.Background()})
							result, _ := value.(*agents.ToolCallResponse)
							done <- agents.ToolExecutionResult{Response: result, Err: err}
						}()
					})
					future.EXPECT().Result(mock.Anything).RunAndReturn(func(out any) error {
						result := <-done
						*out.(**agents.ToolCallResponse) = result.Response
						return result.Err
					}).Once()
				}
				for i := range calls {
					calls[i].Tool = NewRestateTool(workflowCtx, calls[i].Tool, nil)
				}
				results := NewRestateToolExecutor(workflowCtx).ExecuteAll(context.Background(), calls)
				for i, result := range results {
					require.NoError(t, result.Err)
					require.Equal(t, calls[i].ToolCall.CallID, result.Response.CallID)
					if kind == "agent tool" {
						require.Equal(t, "existing-thread", result.Response.StateUpdates["sub_agent_thread_id/"+calls[i].ToolName])
					}
				}
				require.EqualValues(t, 2, runtime.Arrived.Load())
			})
		}
	}
}

type parallelTestTool struct{ *agents.BaseTool }

func (t *parallelTestTool) Execute(context.Context, *agents.ToolCall) (*agents.ToolCallResponse, error) {
	panic("must run through the journal")
}

func TestExecutorStartsIndependentRunStepsBeforeAwaiting(t *testing.T) {
	ctx := mocks.NewMockContext(t)
	workflowCtx := restate.WithMockContext(ctx)
	started := 0
	// The first wave contains a regular tool and an MCP tool. Only after
	// both results have been read may the write call start.
	for i, id := range []string{"first", "independent", "second"} {
		future := mocks.NewMockRunAsyncFuture(t)
		ctx.On("RunAsync", mock.Anything, mock.Anything).Return(future).Once().Run(func(mock.Arguments) { started++ })
		future.EXPECT().Result(mock.Anything).RunAndReturn(func(out any) error {
			wantStarted := 2
			if i == 2 {
				wantStarted = 3
			}
			require.Equal(t, wantStarted, started, "independent steps must be scheduled before waiting")
			*out.(**agents.ToolCallResponse) = &agents.ToolCallResponse{FunctionCallOutputMessage: &responses.FunctionCallOutputMessage{CallID: id}, StateUpdates: map[string]string{"resource": "created"}}
			return nil
		}).Once()
	}
	descriptor := &agents.BaseTool{Annotations: &agents.ToolAnnotations{ReadOnlyHint: utils.Ptr(true)}, ToolUnion: responses.ToolUnion{OfFunction: &responses.FunctionTool{Name: "sandbox"}}}
	tool := NewRestateTool(workflowCtx, &parallelTestTool{descriptor}, nil)
	writeDescriptor := *descriptor
	writeDescriptor.Annotations = nil
	writer := NewRestateTool(workflowCtx, &parallelTestTool{&writeDescriptor}, nil)
	mcp := &restateMCPClientTool{BaseTool: &agents.BaseTool{Annotations: &agents.ToolAnnotations{ReadOnlyHint: utils.Ptr(true)}, ToolUnion: responses.ToolUnion{OfFunction: &responses.FunctionTool{Name: "search"}}}, client: NewRestateMCPClient(workflowCtx, nil, nil)}
	calls := []agents.ExecutableToolCall{}
	for i, id := range []string{"first", "independent", "second"} {
		var selected agents.Tool = tool
		if i == 1 {
			selected = mcp
		} else if i == 2 {
			selected = writer
		}
		calls = append(calls, agents.ExecutableToolCall{Tool: selected, ToolCall: &agents.ToolCall{FunctionCallMessage: &responses.FunctionCallMessage{Name: "test", CallID: id}}})
	}
	results := NewRestateToolExecutor(workflowCtx).ExecuteAll(context.Background(), calls)
	for i, result := range results {
		require.NoError(t, result.Err)
		require.Equal(t, calls[i].ToolCall.CallID, result.Response.CallID)
	}
}
