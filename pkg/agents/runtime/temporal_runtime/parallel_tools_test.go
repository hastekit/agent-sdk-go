package temporal_runtime

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/internal/testutil"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

func TestTemporalExecutorOverlapsSubAgentRunsInActivities(t *testing.T) {
	for kind, newCalls := range map[string]func(bool) ([]agents.ExecutableToolCall, *testutil.ParallelAgentRuntime){"agent tool": testutil.ParallelAgentCalls, "catalog": testutil.ParallelCatalogCalls} {
		for _, same := range []bool{false, true} {
			t.Run(kind+"/"+map[bool]string{false: "different agents", true: "same agent"}[same], func(t *testing.T) {
				calls, runtime := newCalls(same)
				runtime.Check = func(ctx context.Context) error {
					if !activity.IsActivity(ctx) {
						return fmt.Errorf("sub-agent ran outside its tool activity")
					}
					return nil
				}
				var suite testsuite.WorkflowTestSuite
				env := suite.NewTestWorkflowEnvironment()
				registered := map[string]bool{}
				for _, call := range calls {
					if !registered[call.ToolName] {
						env.RegisterActivityWithOptions(NewTemporalTool(call.Tool, nil).Execute, activity.RegisterOptions{Name: call.ToolName + "_ExecuteToolActivity"})
						registered[call.ToolName] = true
					}
				}
				env.ExecuteWorkflow(func(ctx workflow.Context) ([]*agents.ToolCallResponse, error) {
					ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 10 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
					wrapped := append([]agents.ExecutableToolCall(nil), calls...)
					for i, call := range calls {
						wrapped[i].Tool = NewTemporalToolProxy(ctx, call.ToolName, call.Tool)
					}
					results := NewTemporalToolExecutor(ctx).ExecuteAll(context.Background(), wrapped)
					var output []*agents.ToolCallResponse
					for _, result := range results {
						if result.Err != nil {
							return nil, result.Err
						}
						output = append(output, result.Response)
					}
					return output, nil
				})
				require.NoError(t, env.GetWorkflowError())
				var results []*agents.ToolCallResponse
				require.NoError(t, env.GetWorkflowResult(&results))
				for i, result := range results {
					require.Equal(t, calls[i].ToolCall.CallID, result.CallID)
					if kind == "agent tool" {
						require.Equal(t, "existing-thread", result.StateUpdates["sub_agent_thread_id/"+calls[i].ToolName])
					}
				}
				require.EqualValues(t, 2, runtime.Arrived.Load())
			})
		}
	}
}

type parallelTestTool struct{ *agents.BaseTool }

func (t *parallelTestTool) Execute(context.Context, *agents.ToolCall) (*agents.ToolCallResponse, error) {
	panic("must run through the activity")
}

func TestExecutorOverlapsReadsAndPropagatesStateToWrite(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	independentStarted := make(chan struct{})
	readStarted := make(chan struct{})
	env.RegisterActivityWithOptions(func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		if call.CallID == "first" {
			close(readStarted)
			select {
			case <-independentStarted:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		} else if call.State["resource"] != "created" {
			return nil, fmt.Errorf("write call lost resource state")
		}
		result := agents.ToolCallResult(call, "ok")
		result.StateUpdates = map[string]string{"resource": "created"}
		return result, nil
	}, activity.RegisterOptions{Name: "sandbox_ExecuteToolActivity"})
	env.RegisterActivityWithOptions(func(ctx context.Context, _ *agents.BaseTool, call *agents.ToolCall, _ map[string]any) (*agents.ToolCallResponse, error) {
		close(independentStarted)
		select {
		case <-readStarted:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if call.State["resource"] != "" {
			return nil, fmt.Errorf("concurrent read received another read's state")
		}
		return agents.ToolCallResult(call, "ok"), nil
	}, activity.RegisterOptions{Name: "mcp_ExecuteMCPToolActivity"})
	env.ExecuteWorkflow(func(ctx workflow.Context) ([]string, error) {
		ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 5 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
		descriptor := &agents.BaseTool{Annotations: &agents.ToolAnnotations{ReadOnlyHint: utils.Ptr(true)}, ToolUnion: responses.ToolUnion{OfFunction: &responses.FunctionTool{Name: "sandbox"}}}
		tool := NewTemporalToolProxy(ctx, "sandbox", &parallelTestTool{descriptor})
		writeDescriptor := *descriptor
		writeDescriptor.Annotations = nil
		writer := NewTemporalToolProxy(ctx, "sandbox", &parallelTestTool{&writeDescriptor})
		mcp := NewTemporalMCPToolProxy(ctx, "mcp", nil, agents.BaseTool{Annotations: &agents.ToolAnnotations{ReadOnlyHint: utils.Ptr(true)}, ToolUnion: responses.ToolUnion{OfFunction: &responses.FunctionTool{Name: "search"}}})
		calls := []agents.ExecutableToolCall{}
		for i, id := range []string{"first", "independent", "second"} {
			var selected agents.Tool = tool
			if i == 1 {
				selected = mcp
			} else if i == 2 {
				selected = writer
			}
			calls = append(calls, agents.ExecutableToolCall{Tool: selected, ToolCall: &agents.ToolCall{FunctionCallMessage: &responses.FunctionCallMessage{Name: selected.GetToolDescriptor().ToolUnion.OfFunction.Name, CallID: id}}})
		}
		results := NewTemporalToolExecutor(ctx).ExecuteAll(context.Background(), calls)
		ids := []string{}
		for _, result := range results {
			if result.Err != nil {
				return nil, result.Err
			}
			ids = append(ids, result.Response.CallID)
		}
		return ids, nil
	})
	require.NoError(t, env.GetWorkflowError())
	var ids []string
	require.NoError(t, env.GetWorkflowResult(&ids))
	require.Equal(t, []string{"first", "independent", "second"}, ids)
}
