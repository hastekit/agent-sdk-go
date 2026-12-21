package restate_agent_builder

import (
	"context"
	"errors"
	"testing"

	"github.com/hastekit/agent-sdk-go/internal/testutil"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentconfig"
	"github.com/hastekit/agent-sdk-go/pkg/agents/runtime/restate_runtime"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	restate "github.com/restatedev/sdk-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The workflow wraps the Builder's real dependencies, which hold only the
// config's picks; the durable steps change how they run, not what they are.
func TestBuildAgentWrapsOnlyThePicks(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	f := testutil.NewAgentFixture(t, nil, broker)
	f.AddConfig(t)
	ctx := context.Background()
	snapshot, err := f.Registry.Snapshot(ctx, principal.Principal{Namespace: testutil.FixtureNamespace}, testutil.FixtureAgent)
	require.NoError(t, err)

	real, err := f.Builder.AgentOptions(snapshot.Agents[testutil.FixtureAgent])
	require.NoError(t, err)
	require.Len(t, real.Tools, 1)
	assert.Equal(t, testutil.FixturePickedTool, real.Tools[0].GetToolDescriptor().ToolUnion.OfFunction.Name)
	skills, err := real.SkillClient.ListSkills(ctx, agents.Principal{Namespace: testutil.FixtureNamespace})
	require.NoError(t, err)
	require.Len(t, skills, 1)
	assert.Equal(t, testutil.FixturePickedSkill, skills[0].Name)
	_, tools, err := real.MCPClient.ListTools(ctx, agents.Principal{Namespace: testutil.FixtureNamespace})
	require.NoError(t, err)
	require.Len(t, tools, 1)
	assert.Equal(t, testutil.FixturePickedMCP, tools[0].GetToolDescriptor().ToolUnion.OfFunction.Name)

	// No restate context needed: the proxies only store it.
	input := &Input{Snapshot: snapshot, WorkflowInput: restate_runtime.WorkflowInput{Principal: agents.Principal{Namespace: testutil.FixtureNamespace}}}
	agent, err := New(f.Builder, broker).buildAgent(nil, input, "stream-1", snapshot.Root, map[string]*agents.Agent{})
	require.NoError(t, err)
	assert.Equal(t, testutil.FixtureAgent, agent.Name)
}

// A snapshot from another namespace, or one naming what the service does not
// offer, is terminal: Restate must not retry it.
func TestRunRefusesSnapshotsTerminally(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	f := testutil.NewAgentFixture(t, nil, broker)
	f.AddConfig(t)
	snapshot, err := f.Registry.Snapshot(context.Background(), principal.Principal{Namespace: testutil.FixtureNamespace}, testutil.FixtureAgent)
	require.NoError(t, err)
	builder := New(f.Builder, broker)

	_, err = builder.Run(nil, &Input{Snapshot: snapshot, WorkflowInput: restate_runtime.WorkflowInput{Principal: agents.Principal{Namespace: "tenant-b"}}})
	require.ErrorIs(t, err, agentconfig.ErrInvalid)
	assert.True(t, restate.IsTerminalError(err))

	rogue := &agentconfig.Snapshot{Namespace: testutil.FixtureNamespace, Root: "rogue", Agents: map[string]agentconfig.Config{
		"rogue": {Name: "rogue", Model: "OpenAI/not-allowlisted"},
	}}
	_, err = builder.Run(nil, &Input{Snapshot: rogue, WorkflowInput: restate_runtime.WorkflowInput{Principal: agents.Principal{Namespace: testutil.FixtureNamespace}, StreamID: "s"}})
	assert.True(t, restate.IsTerminalError(err))
	assert.True(t, errors.Is(err, agentconfig.ErrInvalid))
}

func TestRuntimeIsAnAgentConfigRuntime(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	f := testutil.NewAgentFixture(t, NewRuntime("http://127.0.0.1:1", broker), nil)
	f.AddConfig(t)
	agent, err := f.Agent(context.Background(), agents.Principal{Namespace: testutil.FixtureNamespace}, testutil.FixtureAgent)
	require.NoError(t, err)
	require.Same(t, broker, agent.StreamBroker())
	_, err = agent.Run(context.Background(), &agents.AgentInput{Principal: agents.Principal{Namespace: testutil.FixtureNamespace}})
	require.Error(t, err, "the run went to the Restate ingress, which is not there")
	assert.Empty(t, f.Provider.Seen(), "nothing ran in process")
}

// An Async sub-agent is a background tool in the workflow, named for the
// background service by its tool name; the service finds it again in the
// snapshot, and its wait runs the sub-agent.
func TestAsyncSubAgentIsWaitedOnByTheBackgroundService(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	f := testutil.NewAgentFixture(t, nil, broker, testutil.Step{Text: "it is 42"})
	f.AddConfig(t)
	ctx := context.Background()
	_, err := f.Store.Put(ctx, principal.Principal{Namespace: testutil.FixtureNamespace}, agentconfig.Config{
		Name: "orchestrator", Model: testutil.FixtureModel,
		SubAgents: []agentconfig.SubAgent{{Name: testutil.FixtureAgent, Async: true}},
	})
	require.NoError(t, err)
	snapshot, err := f.Registry.Snapshot(ctx, principal.Principal{Namespace: testutil.FixtureNamespace}, "orchestrator")
	require.NoError(t, err)

	var proxy *backgroundTool
	for _, tool := range New(f.Builder, broker).subAgentTools(nil, snapshot, "orchestrator", nil) {
		if p, ok := tool.(*backgroundTool); ok {
			proxy = p
		}
	}
	require.NotNil(t, proxy, "the sub-agent is a background tool in the workflow")
	assert.True(t, proxy.subAgent)
	assert.Equal(t, testutil.FixtureAgent, proxy.key)
	assert.Equal(t, "orchestrator", proxy.agent)

	// The call as the step makes it, then the service's wait.
	real, err := f.Builder.SubAgentTool(snapshot, "orchestrator", testutil.FixtureAgent)
	require.NoError(t, err)
	call := &agents.ToolCall{
		FunctionCallMessage: &responses.FunctionCallMessage{ID: "call-1", CallID: "call-1", Name: testutil.FixtureAgent, Arguments: `{"message":"look it up"}`},
		AgentName:           "orchestrator", Principal: agents.Principal{Namespace: testutil.FixtureNamespace}, ThreadID: "thread-1", ConversationID: "session-1",
	}
	started, err := real.Execute(ctx, call)
	require.NoError(t, err)
	waiting, err := NewBackground(f.Builder, broker).tool(&BackgroundInput{Snapshot: snapshot, Agent: "orchestrator", Tool: testutil.FixtureAgent, SubAgent: true})
	require.NoError(t, err)
	result, err := waiting.AwaitTask(ctx, agents.BackgroundTaskRef{
		TaskID: started.TaskID, CallID: "call-1", ToolName: testutil.FixtureAgent, AgentName: "orchestrator",
		Principal: agents.Principal{Namespace: testutil.FixtureNamespace}, ThreadID: "thread-1", ConversationID: "session-1", Payload: started.TaskPayload,
	}, nil)
	require.NoError(t, err)
	require.NotNil(t, result.Output)
	assert.Contains(t, *result.Output.Output.OfString, "it is 42")
}
