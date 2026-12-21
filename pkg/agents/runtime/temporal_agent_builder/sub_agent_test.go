package temporal_agent_builder_test

import (
	"context"
	"strings"
	"testing"

	"github.com/hastekit/agent-sdk-go/internal/testutil"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentconfig"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/runtime/temporal_agent_builder"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A sub-agent that stops for approval pauses the caller's workflow, and the
// approval — sent to the caller as a new run — reaches the sub-agent through
// its activity, so it picks up where it stopped.
func TestSubAgentApprovalCrossesTheActivity(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	f := testutil.NewAgentFixture(t, nil, broker,
		testutil.Step{Tool: "publisher", Arguments: `{"message":"publish the notes"}`},
		testutil.Step{Tool: testutil.FixtureGatedTool}, // call_1, which needs approval
		testutil.Step{Text: "published"},
		testutil.Step{Text: "the notes are out"},
	)
	ctx := context.Background()
	for _, cfg := range []agentconfig.Config{
		{Name: "publisher", Model: testutil.FixtureModel, Tools: []string{testutil.FixtureGatedTool}},
		{Name: "orchestrator", Model: testutil.FixtureModel, SubAgents: []agentconfig.SubAgent{{Name: "publisher"}}},
	} {
		_, err := f.Store.Put(ctx, principal.Principal{Namespace: testutil.FixtureNamespace}, cfg)
		require.NoError(t, err)
	}
	snapshot, err := f.Registry.Snapshot(ctx, principal.Principal{Namespace: testutil.FixtureNamespace}, "orchestrator")
	require.NoError(t, err)

	run := func(in *agents.AgentInput) *agents.AgentOutput {
		env := builderEnv(t, f, broker)
		env.ExecuteWorkflow(temporal_agent_builder.WorkflowName, snapshot, in)
		require.True(t, env.IsWorkflowCompleted())
		require.NoError(t, env.GetWorkflowError())
		var out agents.AgentOutput
		require.NoError(t, env.GetWorkflowResult(&out))
		return &out
	}

	out := run(builderInput(testutil.FixtureNamespace))
	require.Equal(t, agentstate.RunStatusPaused, out.Status, "the sub-agent's pause is the caller's")
	require.Len(t, out.Interrupts, 1)
	assert.Equal(t, "call_1", out.Interrupts[0].FunctionCallMessage.CallID)
	assert.Zero(t, f.Calls.Of(testutil.FixtureGatedTool))

	approve := builderInput(testutil.FixtureNamespace)
	approve.PreviousRunID = out.RunID
	approve.Message = testutil.ApprovalTurn("call_1")
	out = run(approve)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	assert.Equal(t, 1, f.Calls.Of(testutil.FixtureGatedTool))

	seen := f.Provider.Seen()
	require.Len(t, seen, 4)
	assert.Contains(t, strings.Join(seen[3].Texts, "\n"), "published")
}

// An agent spawning a copy of itself does so through the sub-agent activity,
// and the copy, rebuilt there from the snapshot, is not offered the tool.
func TestAnAgentSpawnsACopyOfItselfThroughTheActivity(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	f := testutil.NewAgentFixture(t, nil, broker,
		testutil.Step{Tool: "worker", Arguments: `{"message":"dig into X"}`},
		testutil.Step{Text: "X is 7"},
		testutil.Step{Text: "done: X is 7"},
	)
	ctx := context.Background()
	_, err := f.Store.Put(ctx, principal.Principal{Namespace: testutil.FixtureNamespace}, agentconfig.Config{
		Name: "worker", Model: testutil.FixtureModel, SubAgents: []agentconfig.SubAgent{{Name: "worker"}},
	})
	require.NoError(t, err)
	snapshot, err := f.Registry.Snapshot(ctx, principal.Principal{Namespace: testutil.FixtureNamespace}, "worker")
	require.NoError(t, err)

	env := builderEnv(t, f, broker)
	env.ExecuteWorkflow(temporal_agent_builder.WorkflowName, snapshot, builderInput(testutil.FixtureNamespace))
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var out agents.AgentOutput
	require.NoError(t, env.GetWorkflowResult(&out))
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)

	seen := f.Provider.Seen()
	require.Len(t, seen, 3)
	assert.Equal(t, []string{"worker"}, seen[0].Tools)
	assert.Empty(t, seen[1].Tools, "the copy cannot spawn copies")
	assert.Contains(t, strings.Join(seen[2].Texts, "\n"), "X is 7")
}
