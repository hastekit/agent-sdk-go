package temporal_agent_builder

import (
	"context"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/runtime/temporal_runtime"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

type catalogTool struct{ *agents.BaseTool }

func (catalogTool) Execute(context.Context, *agents.ToolCall) (*agents.ToolCallResponse, error) {
	return nil, nil
}

// catalogSubAgentTool is a catalog tool that is a sub-agent's, as an
// agents.RemoteAgentTool is.
type catalogSubAgentTool struct{ catalogTool }

func (catalogSubAgentTool) SubAgent() {}

// A sub-agent's tool picked from the catalog runs as any sub-agent's call
// does: for as long as a run may take, and once, since a retry would send its
// message again.
func TestCatalogSubAgentToolRunsWithSubAgentActivityOptions(t *testing.T) {
	type options struct {
		Plain, SubAgent time.Duration
		Heartbeat       time.Duration
		Attempts        int32
	}
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.ExecuteWorkflow(func(ctx workflow.Context) (options, error) {
		ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second})
		plain := newToolProxy(ctx, "agent", "lookup", catalogTool{}).(*toolProxy)
		subAgent := newToolProxy(ctx, "agent", "ask_support", catalogSubAgentTool{}).(*toolProxy)
		got := workflow.GetActivityOptions(subAgent.ctx)
		return options{
			Plain:     workflow.GetActivityOptions(plain.ctx).StartToCloseTimeout,
			SubAgent:  got.StartToCloseTimeout,
			Heartbeat: got.HeartbeatTimeout,
			Attempts:  got.RetryPolicy.MaximumAttempts,
		}, nil
	})
	require.NoError(t, env.GetWorkflowError())
	var got options
	require.NoError(t, env.GetWorkflowResult(&got))
	require.Equal(t, 30*time.Second, got.Plain)
	require.Equal(t, temporal_runtime.SubAgentToolTimeout, got.SubAgent)
	require.NotZero(t, got.Heartbeat)
	require.EqualValues(t, 1, got.Attempts)
}
