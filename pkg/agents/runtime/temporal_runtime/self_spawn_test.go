package temporal_runtime

import (
	"fmt"
	"testing"

	"github.com/hastekit/agent-sdk-go/internal/testutil"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/agents/prompts"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

// The tool SelfSpawn adds is in the options the runtime registers, so its
// calls get an activity of their own — where the copy's run starts as a
// workflow of its own — rather than running inside the caller's workflow.
func TestSelfSpawnToolIsRegisteredAsAnActivity(t *testing.T) {
	options := &agents.AgentOptions{
		Name:      "Root",
		History:   history.NewConversationManager(history.NewInMemoryConversationPersistence()),
		SelfSpawn: &agents.SelfSpawnOptions{Async: true},
	}
	agents.NewAgent(options)

	activities := NewTemporalAgent(map[string]*agents.AgentOptions{"Root": options}, options, streambroker.NewMemoryStreamBroker()).GetActivities()
	assert.Contains(t, activities, "Root_"+agents.DefaultSelfSpawnToolName+"_ExecuteToolActivity")
	assert.Contains(t, activities, "Root_"+agents.DefaultSelfSpawnToolName+awaitTaskActivitySuffix, "an async copy is waited on by its own workflow")
}

// The workflow rebuilds the agent from its registered options, which offer the
// self-spawn tool through its activity; a sub-agent's run leaves it out.
func TestASubAgentsWorkflowRunIsNotOfferedTheSelfSpawnTool(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	provider := testutil.NewScriptedProvider(testutil.Step{Text: "the copy answers"}, testutil.Step{Text: "the agent answers"})
	options := &agents.AgentOptions{
		Name: "Root", LLM: provider, Instruction: prompts.New("You work."),
		History:   history.NewConversationManager(history.NewInMemoryConversationPersistence()),
		SelfSpawn: &agents.SelfSpawnOptions{},
	}
	agents.NewAgent(options)
	temporalAgent := NewTemporalAgent(map[string]*agents.AgentOptions{"Root": options}, options, broker)

	for i, parent := range []string{"main", ""} {
		var suite testsuite.WorkflowTestSuite
		env := suite.NewTestWorkflowEnvironment()
		for name, fn := range temporalAgent.GetActivities() {
			env.RegisterActivityWithOptions(fn, activity.RegisterOptions{Name: name})
		}
		for name, fn := range temporalAgent.GetWorkflows() {
			env.RegisterWorkflowWithOptions(fn, workflow.RegisterOptions{Name: name})
		}
		env.ExecuteWorkflow("Root_AgentWorkflow", &agents.AgentInput{
			Principal: agents.Principal{Namespace: "tenant"}, ThreadID: fmt.Sprintf("thread-%d", i), ParentThreadID: parent, Hidden: parent != "",
			Message: messages.New("user", []responses.InputMessageUnion{responses.UserMessage("hi")}),
		})
		require.NoError(t, env.GetWorkflowError())
	}

	seen := provider.Seen()
	require.Len(t, seen, 2)
	assert.NotContains(t, seen[0].Tools, agents.DefaultSelfSpawnToolName, "a sub-agent's run")
	assert.Contains(t, seen[1].Tools, agents.DefaultSelfSpawnToolName, "a top-level run")
}
