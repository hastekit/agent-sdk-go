package temporal_runtime

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/hastekit/agent-sdk-go/internal/testutil"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/agents/prompts"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

type codeEchoTool struct{ *agents.BaseTool }

func (codeEchoTool) Execute(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
	return agents.ToolCallResult(call, call.Arguments), nil
}

// Each call a script makes is an activity of its own, and so is reported and
// retried like any other; evaluating the script is a local one.
func TestCodeModeCallsAreActivities(t *testing.T) {
	code := `const all = await Promise.all([1, 2].map(n => tools.echo({n}))); return (await tools.echo({sum: all[0].n + all[1].n})).sum`
	arguments, err := json.Marshal(map[string]string{"code": code})
	require.NoError(t, err)
	provider := testutil.NewScriptedProvider(testutil.Step{Tool: agents.DefaultCodeToolName, Arguments: string(arguments)}, testutil.Step{Text: "done"})
	echo := codeEchoTool{&agents.BaseTool{
		Annotations: &agents.ToolAnnotations{ReadOnlyHint: utils.Ptr(true)},
		ToolUnion:   responses.ToolUnion{OfFunction: &responses.FunctionTool{Name: "echo", Parameters: map[string]any{"type": "object"}}},
	}}
	options := &agents.AgentOptions{
		Name: "Root", LLM: provider, Instruction: prompts.New("You work."), CodeMode: &agents.CodeModeOptions{},
		History: history.NewConversationManager(history.NewInMemoryConversationPersistence()),
		Tools:   []agents.Tool{echo},
	}
	agents.NewAgent(options)
	temporalAgent := NewTemporalAgent(map[string]*agents.AgentOptions{"Root": options}, options, streambroker.NewMemoryStreamBroker())

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	for name, fn := range temporalAgent.GetActivities() {
		env.RegisterActivityWithOptions(fn, activity.RegisterOptions{Name: name})
	}
	for name, fn := range temporalAgent.GetWorkflows() {
		env.RegisterWorkflowWithOptions(fn, workflow.RegisterOptions{Name: name})
	}
	var mu sync.Mutex
	calls, evaluations := 0, 0
	env.SetOnActivityStartedListener(func(info *activity.Info, _ context.Context, _ converter.EncodedValues) {
		mu.Lock()
		defer mu.Unlock()
		if info.ActivityType.Name == "Root_echo_ExecuteToolActivity" {
			calls++
		}
	})
	env.SetOnLocalActivityStartedListener(func(info *activity.Info, _ context.Context, _ []interface{}) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(info.ActivityType.Name, "EvaluateCode") {
			evaluations++
		}
	})
	env.ExecuteWorkflow("Root_AgentWorkflow", &agents.AgentInput{
		Principal: agents.Principal{Namespace: "tenant"}, ThreadID: "thread",
		Message: messages.New("user", []responses.InputMessageUnion{responses.UserMessage("hi")}),
	})
	require.NoError(t, env.GetWorkflowError())

	seen := provider.Seen()
	require.Len(t, seen, 2)
	assert.Equal(t, []string{agents.DefaultCodeToolName}, seen[0].Tools)
	assert.Equal(t, "3", seen[1].Texts[len(seen[1].Texts)-1])
	assert.Equal(t, 3, calls)
	assert.Equal(t, 3, evaluations)
}
