package temporal_runtime

import (
	"context"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/internal/testutil"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

type namespaceMCPToolset struct{ received chan agents.Scope }

func (*namespaceMCPToolset) GetName() string { return "identity" }

func (s *namespaceMCPToolset) ListTools(_ context.Context, scope agents.Scope) ([]agents.Tool, error) {
	s.received <- scope
	return nil, nil
}

// The whole scope crosses the listing activity's boundary: principal,
// namespace and thread.
func TestMCPScopeCrossesTemporalActivityBoundary(t *testing.T) {
	// Register the real listing activity so the test exercises argument serialization and decoding.
	toolset := &namespaceMCPToolset{received: make(chan agents.Scope, 1)}
	server := NewTemporalMCPClient(testutil.NewMCPClient(toolset), nil)
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterActivityWithOptions(server.ListTools, activity.RegisterOptions{Name: "identity_ListMCPToolsActivity"})

	want := agents.Scope{Principal: agents.Principal{ID: "ada@acme.io", Attributes: map[string]string{"tenant": "acme"}}, Namespace: "authenticated-user", ThreadID: "thread", ConversationID: "session"}
	env.ExecuteWorkflow(func(ctx workflow.Context) error {
		ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute})
		proxy := &temporalMCPClientProxy{ctx: ctx, prefix: "identity"}
		_, _, err := proxy.ListTools(context.Background(), want)
		return err
	})
	require.NoError(t, env.GetWorkflowError())
	select {
	case received := <-toolset.received:
		require.Equal(t, want, received)
	default:
		t.Fatal("listing activity did not call the toolset")
	}
}
