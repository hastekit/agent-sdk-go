package temporal_runtime

import (
	"context"
	"sync"
	"testing"

	"github.com/hastekit/agent-sdk-go/internal/testutil"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/agents/prompts"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

// recordingSummarizer records whom each summary is made for.
type recordingSummarizer struct {
	mu  sync.Mutex
	who []principal.Principal
}

func (*recordingSummarizer) ShouldSummarize(context.Context, map[string]string, []messages.Message, int) (bool, error) {
	return true, nil
}

func (s *recordingSummarizer) Summarize(_ context.Context, who principal.Principal, _ map[string]string, _ []messages.Message, _ int) (*history.SummaryResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.who = append(s.who, who)
	return nil, nil
}

// Through a whole workflow: the summarizer activity is handed whom the run
// acts for, across the activity boundary, and makes its call for them.
func TestWorkflowSummaryIsMadeForTheRunsPrincipal(t *testing.T) {
	who := agents.Principal{ID: "ada@acme.io", Attributes: map[string]string{"tenant": "acme"}}
	summarizer := &recordingSummarizer{}
	options := &agents.AgentOptions{
		Name: "Root", LLM: testutil.NewScriptedProvider(testutil.Step{Text: "the answer"}), Instruction: prompts.New("You work."),
		History: history.NewConversationManager(history.NewInMemoryConversationPersistence(), history.WithSummarizer(summarizer)),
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
	env.ExecuteWorkflow("Root_AgentWorkflow", &agents.AgentInput{
		Namespace: "tenant", ThreadID: "thread", Principal: who,
		Message: messages.New("user", []responses.InputMessageUnion{responses.UserMessage("hi")}),
	})
	require.NoError(t, env.GetWorkflowError())
	require.Equal(t, []principal.Principal{who}, summarizer.who)
}
