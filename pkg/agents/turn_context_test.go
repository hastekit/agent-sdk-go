package agents_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/prompts"
	agenttools "github.com/hastekit/agent-sdk-go/pkg/agents/tools"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

var onScreen = []agents.ContextItem{{Description: "channelId", Value: "ch-1"}, {Description: "page", Value: "/schedule"}}

const onScreenBlock = "<context>\nchannelId: ch-1\npage: /schedule\n</context>"

// requestText is every string a model request carries, one per line.
func requestText(t *testing.T, request *responses.Request) string {
	t.Helper()
	encoded, err := json.Marshal(request)
	require.NoError(t, err)
	var decoded any
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	var texts []string
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case string:
			texts = append(texts, value)
		case []any:
			for _, item := range value {
				walk(item)
			}
		case map[string]any:
			for _, item := range value {
				walk(item)
			}
		}
	}
	walk(decoded)
	return strings.Join(texts, "\n")
}

func TestContextBlock(t *testing.T) {
	require.Equal(t, onScreenBlock, agents.ContextBlock(onScreen))
	require.Equal(t, "<context>\nbare value\n</context>", agents.ContextBlock([]agents.ContextItem{{Value: "bare value"}, {}}))
	require.Empty(t, agents.ContextBlock(nil))
	require.Empty(t, agents.ContextBlock([]agents.ContextItem{{}}))
	require.Equal(t, map[string]any{"channelId": "ch-1", "page": "/schedule"}, agents.ContextValues(onScreen))
}

// The agent renders a turn's context onto its user message, for any caller,
// and hands it to the run's tool calls and its prompt.
func TestTurnContext_IsRenderedOnceAndReachesToolsAndPrompt(t *testing.T) {
	var toolSaw []agents.ContextItem
	tool := newFakeTool("worker", false, "done")
	inner := tool.execute
	tool.execute = func(ctx context.Context, params *agents.ToolCall) (*agents.ToolCallResponse, error) {
		toolSaw = params.Context
		return inner(ctx, params)
	}
	model := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_1", "worker", "{}"),
		textResponse("finished"),
	}}
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "main", Tools: []agents.Tool{tool},
		Instruction: prompts.New("You are on channel {{Context.channelId}}.", prompts.WithResolver(prompts.ResolveTemplate)),
	}).WithLLM(model)

	message := userMessage("fill the gaps")
	out := runAgent(t, agent, &agents.AgentInput{Principal: agents.Principal{Namespace: "test"}, ThreadID: "thread-context", Message: message, Context: onScreen})
	requireStatus(t, out, agentstate.RunStatusCompleted)

	for i := range 2 {
		text := requestText(t, model.request(i))
		require.Equal(t, 1, strings.Count(text, onScreenBlock), "request %d", i)
		require.Contains(t, text, "You are on channel ch-1.")
	}
	require.Equal(t, onScreen, toolSaw)
	require.Equal(t, "fill the gaps", *message.Messages[0].OfEasyInput.Content.OfString, "the caller's message is left as it was")
}

// A sub-agent gets its caller's turn context: its model reads the block on its
// own message, once, and its tool calls carry it.
func TestTurnContext_SubAgentGetsTheCallersContext(t *testing.T) {
	var mu sync.Mutex
	var toolSaw []agents.ContextItem
	tool := newFakeTool("worker", false, "done")
	inner := tool.execute
	tool.execute = func(ctx context.Context, params *agents.ToolCall) (*agents.ToolCallResponse, error) {
		mu.Lock()
		toolSaw = params.Context
		mu.Unlock()
		return inner(ctx, params)
	}
	childModel := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_child", "worker", "{}"),
		textResponse("child finished"),
	}}
	child := agents.NewAgent(&agents.AgentOptions{Name: "child", Tools: []agents.Tool{tool}}).WithLLM(childModel)
	parent := newScriptedAgent("parent", &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_delegate", "child_agent", `{"message":"do it"}`),
		textResponse("parent finished"),
	}}, nil, nil, []agents.Tool{
		agenttools.NewAgentTool("child_agent", "delegate to the child agent", child, agenttools.SubAgentContextModeIsolated),
	}, nil)

	out := runAgent(t, parent, &agents.AgentInput{Principal: agents.Principal{Namespace: "test"}, ThreadID: "thread-context-sub", Message: userMessage("delegate"), Context: onScreen})
	requireStatus(t, out, agentstate.RunStatusCompleted)

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, onScreen, toolSaw)
	require.Equal(t, 1, strings.Count(requestText(t, childModel.request(0)), onScreenBlock))
	require.Equal(t, 1, strings.Count(requestText(t, childModel.request(1)), onScreenBlock), "the block is saved once, not added again")
}

// The run a background result wakes carries the context of the turn that
// started the task, for its tools; the result's notice is not dressed in it.
func TestTurnContext_BackgroundWakeCarriesItForItsTools(t *testing.T) {
	tool := newBackgroundTool("index", "task-1")
	model := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_1", "index", "{}"),
		textResponse("indexing started"),
		textResponse("the index is ready"),
	}}
	agent := agents.NewAgent(&agents.AgentOptions{Name: "main", Tools: []agents.Tool{tool}}).WithLLM(model)

	out := runAgent(t, agent, &agents.AgentInput{Principal: agents.Principal{Namespace: "test"}, ThreadID: "thread-context-bg", Message: userMessage("index"), Context: onScreen})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	close(tool.release)
	agent.WaitForBackgroundTasks()

	waits := tool.awaited()
	require.Len(t, waits, 1)
	require.Equal(t, onScreen, waits[0].Context)

	// The wake reads the thread's history, where the block sits once: on the
	// user's message, not again on the notice.
	require.Equal(t, 3, model.callCount())
	require.Equal(t, 1, strings.Count(requestText(t, model.request(2)), onScreenBlock))
}
