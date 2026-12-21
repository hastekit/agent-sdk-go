package agentconfig_test

import (
	"context"
	"strings"
	"testing"

	"github.com/hastekit/agent-sdk-go/internal/testutil"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentconfig"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A sub-agent that stops for approval stops its caller with it: the caller's
// run pauses on the sub-agent's call, and approving it on the caller's thread
// resumes the sub-agent where it stopped, whose answer then answers the call.
func TestSubAgentApprovalPausesTheCaller(t *testing.T) {
	f := testutil.NewAgentFixture(t, nil, nil,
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
	agent, err := f.Agent(ctx, agents.Principal{Namespace: testutil.FixtureNamespace}, "orchestrator")
	require.NoError(t, err)

	out, err := agent.Run(ctx, &agents.AgentInput{Principal: agents.Principal{Namespace: testutil.FixtureNamespace}, ThreadID: "main-thread", Message: userTurn("publish them")})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusPaused, out.Status, "the sub-agent's pause is the caller's")
	require.Len(t, out.Interrupts, 1)
	assert.Equal(t, testutil.FixtureGatedTool, out.Interrupts[0].FunctionCallMessage.Name)
	assert.Equal(t, "call_1", out.Interrupts[0].FunctionCallMessage.CallID)
	assert.Zero(t, f.Calls.Of(testutil.FixtureGatedTool), "nothing runs before it is approved")

	out, err = agent.Run(ctx, &agents.AgentInput{
		Principal: agents.Principal{Namespace: testutil.FixtureNamespace}, ThreadID: "main-thread",
		PreviousRunID: out.RunID, Message: testutil.ApprovalTurn("call_1"),
	})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	assert.Equal(t, 1, f.Calls.Of(testutil.FixtureGatedTool))

	seen := f.Provider.Seen()
	require.Len(t, seen, 4, "the sub-agent picks up after the approval; nothing starts over")
	assert.Contains(t, strings.Join(seen[2].Texts, "\n"), testutil.FixtureGatedTool+" result")
	assert.Contains(t, strings.Join(seen[3].Texts, "\n"), "published", "its answer answers the call")
}

// A config listed as its own sub-agent hands tasks to fresh copies of itself.
// The copy runs on a hidden thread parented to the caller's, and is not
// offered the tool, so copies do not nest.
func TestAnAgentCanSpawnCopiesOfItself(t *testing.T) {
	f := testutil.NewAgentFixture(t, nil, nil,
		testutil.Step{Tool: "worker", Arguments: `{"message":"dig into X"}`},
		testutil.Step{Text: "X is 7"},
		testutil.Step{Text: "done: X is 7"},
	)
	ctx := context.Background()
	_, err := f.Store.Put(ctx, principal.Principal{Namespace: testutil.FixtureNamespace}, agentconfig.Config{
		Name: "worker", Model: testutil.FixtureModel, Tools: []string{testutil.FixturePickedTool},
		SubAgents: []agentconfig.SubAgent{{Name: "worker"}},
	})
	require.NoError(t, err)
	snapshot, err := f.Registry.Snapshot(ctx, principal.Principal{Namespace: testutil.FixtureNamespace}, "worker")
	require.NoError(t, err)

	tool, err := f.Builder.SubAgentTool(snapshot, "worker", "worker")
	require.NoError(t, err)
	descriptor := tool.GetToolDescriptor()
	assert.True(t, descriptor.TopLevelOnly)
	assert.Equal(t, agents.SelfSpawnDescription, *descriptor.ToolUnion.OfFunction.Description)

	agent, err := f.Builder.Build(snapshot)
	require.NoError(t, err)
	out, err := agent.Run(ctx, &agents.AgentInput{Principal: agents.Principal{Namespace: testutil.FixtureNamespace}, ThreadID: "main-thread", Message: userTurn("work on it")})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)

	seen := f.Provider.Seen()
	require.Len(t, seen, 3)
	assert.Equal(t, []string{testutil.FixturePickedTool, "worker"}, seen[0].Tools)
	assert.Equal(t, []string{testutil.FixturePickedTool}, seen[1].Tools, "the copy has the same tools, but cannot spawn copies")
	assert.Contains(t, strings.Join(seen[1].Texts, "\n"), "dig into X")
	assert.Contains(t, strings.Join(seen[2].Texts, "\n"), "X is 7")

	lister := f.Builder.History().ConversationPersistenceAdapter.(history.ThreadLister)
	threads, err := lister.ListThreads(ctx, principal.Principal{Namespace: testutil.FixtureNamespace}, history.DefaultGroupID)
	require.NoError(t, err)
	require.Len(t, threads, 2)
	for _, thread := range threads {
		assert.Equal(t, "worker", thread.AgentName)
		if thread.Hidden {
			assert.Equal(t, "main-thread", thread.ParentThreadID)
		}
	}
}
