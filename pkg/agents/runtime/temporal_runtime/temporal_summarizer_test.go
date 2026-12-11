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
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

// callingSummarizer makes one model call through whatever caller it is given.
type callingSummarizer struct{}

func (callingSummarizer) ShouldSummarize(context.Context, map[string]string, []messages.Message, int) (bool, error) {
	return true, nil
}

func (callingSummarizer) Summarize(ctx context.Context, _ map[string]string, _ []messages.Message, _ int, llm history.ModelCaller) (*history.SummaryResult, error) {
	_, err := llm.CallModel(ctx, "", &responses.Request{})
	return nil, err
}

// summaryProvider completes every call and records who each was bound to.
type summaryProvider struct {
	llm.Provider
	who []principal.Principal
}

func (p *summaryProvider) For(call llm.Call) llm.Provider {
	p.who = append(p.who, call.Principal)
	return p
}

func (p *summaryProvider) NewStreamingResponses(context.Context, *responses.Request) (chan *responses.ResponseChunk, error) {
	stream := make(chan *responses.ResponseChunk, 1)
	stream <- &responses.ResponseChunk{OfResponseCompleted: &responses.ChunkResponse[constants.ChunkTypeResponseCompleted]{}}
	close(stream)
	return stream, nil
}

type callRecorder struct{ seen *[]agents.ModelCall }

func (r callRecorder) WrapModelCall(next agents.ModelCallFunc) agents.ModelCallFunc {
	return func(ctx context.Context, call *agents.ModelCall, request *responses.Request) (*responses.Response, error) {
		*r.seen = append(*r.seen, *call)
		return next(ctx, call, request)
	}
}

// The activity makes the summary's model call as the run's: the call the
// workflow sent, through the agent's middleware, to the resolved model, with
// the principal on the provider's context. A workflow started before the call
// was sent still gets its summary, for nobody in particular.
func TestSummarizerActivityMakesTheRunsModelCall(t *testing.T) {
	who := agents.Principal{ID: "ada@acme.io", Attributes: map[string]string{"tenant": "acme"}}
	fakeLLM := &summaryProvider{}
	var seen []agents.ModelCall
	var resolved []string
	activity := NewTemporalConversationSummarizer(callingSummarizer{}, func(modelName string) (llm.Provider, error) {
		resolved = append(resolved, modelName)
		return fakeLLM, nil
	}, callRecorder{&seen})

	_, err := activity.Summarize(t.Context(), nil, nil, 0, &SummaryCall{
		Call:      &agents.ModelCall{ThreadID: "thread", Principal: who, Purpose: agents.ModelCallPurposeSummary},
		ModelName: "OpenAI/gpt-4o-mini",
	})
	require.NoError(t, err)
	_, err = activity.Summarize(t.Context(), nil, nil, 0, nil)
	require.NoError(t, err)

	require.Equal(t, []string{"OpenAI/gpt-4o-mini", ""}, resolved)
	require.Len(t, seen, 2)
	require.Equal(t, who, seen[0].Principal)
	require.Equal(t, "thread", seen[0].ThreadID)
	require.Equal(t, agents.ModelCallPurposeSummary, seen[0].Purpose)
	require.Equal(t, agents.ModelCallPurposeSummary, seen[1].Purpose)
	require.Equal(t, []principal.Principal{who}, fakeLLM.who, "a call for nobody binds nothing")
}

type runCallRecorder struct {
	agents.NoopMiddleware
	mu   sync.Mutex
	seen []agents.ModelCall
}

func (r *runCallRecorder) WrapModelCall(next agents.ModelCallFunc) agents.ModelCallFunc {
	return func(ctx context.Context, call *agents.ModelCall, request *responses.Request) (*responses.Response, error) {
		r.mu.Lock()
		r.seen = append(r.seen, *call)
		r.mu.Unlock()
		return next(ctx, call, request)
	}
}

// Through a whole workflow: the summary the loop asks for is made in the
// summarizer activity as the run's call, for the run's principal, ahead of the
// loop's own.
func TestWorkflowSummaryIsTheRunsModelCall(t *testing.T) {
	who := agents.Principal{ID: "ada@acme.io", Attributes: map[string]string{"tenant": "acme"}}
	recorder := &runCallRecorder{}
	agentLLM := testutil.NewScriptedProvider(testutil.Step{Text: "notes so far"}, testutil.Step{Text: "the answer"})
	options := &agents.AgentOptions{
		Name: "Root", LLM: agentLLM, Instruction: prompts.New("You work."),
		History:     history.NewConversationManager(history.NewInMemoryConversationPersistence(), history.WithSummarizer(callingSummarizer{})),
		Middlewares: []agents.Middleware{recorder},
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

	require.Len(t, recorder.seen, 2)
	require.Equal(t, agents.ModelCallPurposeSummary, recorder.seen[0].Purpose)
	require.Empty(t, recorder.seen[1].Purpose)
	for _, call := range recorder.seen {
		require.Equal(t, who, call.Principal)
		require.Equal(t, "thread", call.ThreadID)
	}
}
