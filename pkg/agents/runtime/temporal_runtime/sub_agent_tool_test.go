package temporal_runtime

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

// failingTool fails every call.
type failingTool struct {
	*agents.BaseTool
	calls atomic.Int32
}

func newFailingTool(name string) *failingTool {
	return &failingTool{BaseTool: &agents.BaseTool{ToolUnion: responses.ToolUnion{OfFunction: &responses.FunctionTool{Name: name, Description: utils.Ptr(name)}}}}
}

func (t *failingTool) Execute(context.Context, *agents.ToolCall) (*agents.ToolCallResponse, error) {
	t.calls.Add(1)
	return nil, errors.New("failed")
}

// failingSubAgentTool is a sub-agent's tool that fails every call.
type failingSubAgentTool struct{ *failingTool }

func (failingSubAgentTool) SubAgent() {}

// Every sub-agent call runs in an activity fit for an agent's run: an hour,
// heartbeat, and one attempt, since a retry would start the work over. Any
// other tool keeps the run's tool options and Temporal's retries.
func TestSubAgentToolsGetAnActivityFitForARun(t *testing.T) {
	sub := failingSubAgentTool{newFailingTool("sub_agent")}
	plain := newFailingTool("lookup")
	for _, tc := range []struct {
		tool      agents.Tool
		calls     *atomic.Int32
		wantCalls int32
		timeout   time.Duration
	}{
		{sub, &sub.calls, 1, SubAgentToolTimeout},
		{plain, &plain.calls, 3, 30 * time.Second},
	} {
		name := tc.tool.GetToolDescriptor().ToolUnion.OfFunction.Name
		t.Run(name, func(t *testing.T) {
			activityName := "helper_" + name + "_ExecuteToolActivity"
			var suite testsuite.WorkflowTestSuite
			env := suite.NewTestWorkflowEnvironment()
			env.RegisterActivityWithOptions(NewTemporalTool(tc.tool, nil).Execute, activity.RegisterOptions{Name: activityName})
			var info activity.Info
			env.SetOnActivityStartedListener(func(started *activity.Info, _ context.Context, _ converter.EncodedValues) {
				info = *started
			})
			env.ExecuteWorkflow(func(ctx workflow.Context) error {
				ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second})
				ctx = workflow.WithRetryPolicy(ctx, temporal.RetryPolicy{MaximumAttempts: 3, InitialInterval: time.Millisecond})
				_, err := NewTemporalToolProxy(ctx, "helper_"+name, tc.tool).Execute(context.Background(), &agents.ToolCall{
					FunctionCallMessage: &responses.FunctionCallMessage{ID: "c1", CallID: "c1", Name: name, Arguments: "{}"},
				})
				require.Error(t, err)
				return nil
			})
			require.NoError(t, env.GetWorkflowError())
			assert.Equal(t, tc.wantCalls, tc.calls.Load())
			assert.Equal(t, tc.timeout, info.StartToCloseTimeout)
			if tc.wantCalls == 1 {
				assert.Equal(t, subAgentHeartbeatTimeout, info.HeartbeatTimeout, "a dead worker fails the call promptly")
			}
		})
	}
}
