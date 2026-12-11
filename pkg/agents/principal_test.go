package agents_test

import (
	"context"
	"sync"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	agenttools "github.com/hastekit/agent-sdk-go/pkg/agents/tools"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

var ada = agents.Principal{ID: "ada@acme.io", Attributes: map[string]string{"tenant": "acme", "plan": "pro"}}

// modelCalls records every model call a middleware wraps.
type modelCalls struct {
	agents.NoopMiddleware
	mu   sync.Mutex
	seen []agents.ModelCall
}

func (m *modelCalls) WrapModelCall(next agents.ModelCallFunc) agents.ModelCallFunc {
	return func(ctx context.Context, call *agents.ModelCall, request *responses.Request) (*responses.Response, error) {
		m.mu.Lock()
		m.seen = append(m.seen, *call)
		m.mu.Unlock()
		return next(ctx, call, request)
	}
}

func (m *modelCalls) calls() []agents.ModelCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]agents.ModelCall(nil), m.seen...)
}

// A run hands its principal to every model call and tool call it makes.
func TestPrincipal_ReachesModelAndToolCalls(t *testing.T) {
	var toolSaw agents.Principal
	tool := newFakeTool("worker", false, "done")
	inner := tool.execute
	tool.execute = func(ctx context.Context, params *agents.ToolCall) (*agents.ToolCallResponse, error) {
		toolSaw = params.Principal
		return inner(ctx, params)
	}
	recorded := &modelCalls{}
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "main", Tools: []agents.Tool{tool}, Middlewares: []agents.Middleware{recorded},
	}).WithLLM(&scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_1", "worker", "{}"),
		textResponse("finished"),
	}})

	out := runAgent(t, agent, &agents.AgentInput{Namespace: "test", ThreadID: "thread-principal", Message: userMessage("go"), Principal: ada})
	requireStatus(t, out, agentstate.RunStatusCompleted)

	require.Equal(t, ada, toolSaw)
	calls := recorded.calls()
	require.Len(t, calls, 2)
	for _, call := range calls {
		require.Equal(t, ada, call.Principal)
		require.Empty(t, call.Purpose, "the loop's own calls have no purpose")
	}
}

// A sub-agent acts for whoever its caller acts for.
func TestPrincipal_SubAgentActsForTheSame(t *testing.T) {
	childCalls := &modelCalls{}
	child := agents.NewAgent(&agents.AgentOptions{
		Name: "child", Middlewares: []agents.Middleware{childCalls},
	}).WithLLM(&scriptedLLM{script: []*responses.Response{textResponse("child finished")}})
	parent := newScriptedAgent("parent", &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_delegate", "child_agent", `{"message":"do it"}`),
		textResponse("parent finished"),
	}}, nil, nil, []agents.Tool{
		agenttools.NewAgentTool("child_agent", "delegate to the child agent", child, agenttools.SubAgentContextModeIsolated),
	}, nil)

	out := runAgent(t, parent, &agents.AgentInput{Namespace: "test", ThreadID: "thread-principal-sub", Message: userMessage("delegate"), Principal: ada})
	requireStatus(t, out, agentstate.RunStatusCompleted)

	calls := childCalls.calls()
	require.Len(t, calls, 1)
	require.Equal(t, ada, calls[0].Principal)
}

// A background task, and the run its result wakes, act for whoever started it:
// nobody sends a request for that run to name them again.
func TestPrincipal_BackgroundTaskAndItsWakeActForTheSame(t *testing.T) {
	recorded := &modelCalls{}
	tool := newBackgroundTool("index", "task-1")
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "main", Tools: []agents.Tool{tool}, Middlewares: []agents.Middleware{recorded},
	}).WithLLM(&scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_1", "index", "{}"),
		textResponse("indexing started"),
		textResponse("the index is ready"),
	}})

	out := runAgent(t, agent, &agents.AgentInput{Namespace: "test", ThreadID: "thread-principal-bg", Message: userMessage("index"), Principal: ada})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	close(tool.release)
	agent.WaitForBackgroundTasks()

	waits := tool.awaited()
	require.Len(t, waits, 1)
	require.Equal(t, ada, waits[0].Principal)

	calls := recorded.calls()
	require.Len(t, calls, 3)
	require.Equal(t, ada, calls[2].Principal, "the run the result woke")
	require.NotEqual(t, calls[0].RunID, calls[2].RunID)
}

// A summary is the run's own model call: through the agent's model and its
// middleware, for the run's principal, marked as a summary.
func TestSummary_IsTheRunsOwnModelCall(t *testing.T) {
	recorded := &modelCalls{}
	agentLLM := &scriptedLLM{script: []*responses.Response{textResponse("notes so far"), textResponse("done")}}
	manager := history.NewConversationManager(history.NewInMemoryConversationPersistence())
	summarized := false
	manager.Summarizer = eventSummarizer{enabled: true, runWith: func(ctx context.Context, messages []history.Message, llm history.ModelCaller) (*history.SummaryResult, error) {
		if summarized {
			return nil, nil
		}
		summarized = true
		require.NotNil(t, llm, "the loop hands the summarizer its model caller")
		_, err := llm.CallModel(ctx, "", &responses.Request{})
		require.NoError(t, err)
		return &history.SummaryResult{MessagesToKeep: messages}, nil
	}}
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "main", History: manager, StreamBroker: streambroker.NewMemoryStreamBroker(),
		Middlewares: []agents.Middleware{recorded},
	}).WithLLM(agentLLM)

	_, err := agent.ExecuteLocal(t.Context(), &agents.AgentInput{
		Namespace: "test", ThreadID: "thread-summary", StreamID: "stream", Message: userMessage("hello"), Principal: ada,
	})
	require.NoError(t, err)

	require.Equal(t, 2, agentLLM.callCount(), "the summary went to the agent's model")
	calls := recorded.calls()
	require.Len(t, calls, 2)
	require.Equal(t, agents.ModelCallPurposeSummary, calls[0].Purpose)
	require.Empty(t, calls[1].Purpose)
	for _, call := range calls {
		require.Equal(t, ada, call.Principal)
		require.Equal(t, "main", call.AgentName)
		require.Equal(t, "thread-summary", call.ThreadID)
		require.Equal(t, calls[0].RunID, call.RunID)
	}
}

// CallModel makes a call outside any run through the agent's middleware.
func TestCallModel_GoesThroughTheAgentsMiddleware(t *testing.T) {
	recorded := &modelCalls{}
	llm := &scriptedLLM{script: []*responses.Response{textResponse("a title")}}
	agent := agents.NewAgent(&agents.AgentOptions{Name: "main", Middlewares: []agents.Middleware{recorded}}).WithLLM(llm)

	resp, err := agent.CallModel(t.Context(), &agents.ModelCall{Principal: ada, Purpose: "title"}, &responses.Request{})
	require.NoError(t, err)
	require.NotNil(t, resp)

	calls := recorded.calls()
	require.Len(t, calls, 1)
	require.Equal(t, ada, calls[0].Principal)
	require.Equal(t, "title", calls[0].Purpose)
	require.Equal(t, "main", calls[0].AgentName)
}

// A run that names no namespace takes its principal's; one that names another
// is refused before anything is stored.
func TestRunTakesItsPrincipalsNamespace(t *testing.T) {
	model := &scriptedLLM{script: []*responses.Response{textResponse("done")}}
	calls := &modelCalls{}
	agent := agents.NewAgent(&agents.AgentOptions{Name: "main", Middlewares: []agents.Middleware{calls}}).WithLLM(model)
	who := agents.Principal{ID: "ada@acme.io", Namespace: "acme-ada"}

	runAgent(t, agent, &agents.AgentInput{ThreadID: "thread", Message: userMessage("hi"), Principal: who})
	require.Equal(t, "acme-ada", calls.calls()[0].Namespace)

	_, err := agent.Run(t.Context(), &agents.AgentInput{Namespace: "elsewhere", ThreadID: "thread-2", Message: userMessage("hi"), Principal: who})
	require.ErrorContains(t, err, "not its principal's namespace")
}
