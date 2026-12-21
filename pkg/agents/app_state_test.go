package agents_test

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	agenttools "github.com/hastekit/agent-sdk-go/pkg/agents/tools"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
)

// savedMeta keeps the meta of every row saved.
type savedMeta struct {
	*history.InMemoryConversationPersistence
	metas []map[string]any
}

func (m *savedMeta) SaveMessages(ctx context.Context, who principal.Principal, groupID, parentThreadID string, hidden bool, runID, previousRunID, threadID, conversationID string, messages []history.Message, meta map[string]any) error {
	m.metas = append(m.metas, meta)
	return m.InMemoryConversationPersistence.SaveMessages(ctx, who, groupID, parentThreadID, hidden, runID, previousRunID, threadID, conversationID, messages, meta)
}

// What each run's tool saw.
type sighting struct {
	props  map[string]any
	app    map[string]any
	record string
}

// The app's state is seeded by the caller, written by tools and kept for the
// thread; a tool's record lives in RunState and is kept too; forwarded props
// are the request's alone and are never saved.
func TestAppStateToolStateAndForwardedPropsAcrossTurns(t *testing.T) {
	var seen []sighting
	tool := newFakeTool("note", false, "noted")
	tool.execute = func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		seen = append(seen, sighting{props: call.ForwardedProps, app: call.AppState, record: call.ToolState("note:last")})
		return &agents.ToolCallResponse{
			FunctionCallOutputMessage: &responses.FunctionCallOutputMessage{ID: call.ID, CallID: call.CallID, Output: responses.FunctionCallOutputContentUnion{OfString: utils.Ptr("noted")}},
			ToolStateUpdates:          map[string]string{"note:last": call.CallID},
			AppStateUpdates:           map[string]any{"notes": float64(len(seen))},
		}, nil
	}
	store := &savedMeta{InMemoryConversationPersistence: history.NewInMemoryConversationPersistence()}
	llm := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_1", "note", "{}"), textResponse("one"),
		toolCallResponse("call_2", "note", "{}"), textResponse("two"),
	}}
	agent := newScriptedAgent("main", llm, history.NewConversationManager(store), nil, []agents.Tool{tool}, nil)

	requireStatus(t, runAgent(t, agent, &agents.AgentInput{Principal: agents.Principal{Namespace: "test"}, ThreadID: "thread", Message: userMessage("first"),
		ForwardedProps: map[string]any{"request": "first"}, AppState: map[string]any{"channel": "ch-1"}}), agentstate.RunStatusCompleted)
	requireStatus(t, runAgent(t, agent, &agents.AgentInput{Principal: agents.Principal{Namespace: "test"}, ThreadID: "thread", Message: userMessage("second"),
		AppState: map[string]any{"page": "/schedule"}}), agentstate.RunStatusCompleted)

	require.Len(t, seen, 2)
	require.Equal(t, map[string]any{"request": "first"}, seen[0].props)
	require.Equal(t, map[string]any{"channel": "ch-1"}, seen[0].app)
	require.Empty(t, seen[0].record)

	require.Empty(t, seen[1].props, "forwarded props belong to their request")
	require.Equal(t, map[string]any{"channel": "ch-1", "page": "/schedule", "notes": float64(1)}, seen[1].app, "the thread keeps the app's state, and the caller adds to it")
	require.Equal(t, "call_1", seen[1].record, "a tool's record lasts for the thread")

	for _, meta := range store.metas {
		require.NotContains(t, meta, "forwarded_props")
		require.NotContains(t, meta, "run_context")
	}
}

// A handoff continues the same run: the agent handed to sees the app's state
// the caller seeded, what the first agent's tools wrote to it, and their
// records in RunState.
func TestHandoffKeepsTheRunsState(t *testing.T) {
	hist := history.NewConversationManager(history.NewInMemoryConversationPersistence())
	var bSaw sighting
	bTool := newFakeTool("b_look", false, "looked")
	bTool.execute = func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		bSaw = sighting{props: call.ForwardedProps, app: call.AppState, record: call.ToolState("a:record")}
		return agents.ToolCallResult(call, "looked"), nil
	}
	agentB := newScriptedAgent("agent-b", &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_b", "b_look", "{}"), textResponse("b done"),
	}}, hist, nil, []agents.Tool{bTool}, nil)

	aTool := newFakeTool("a_write", false, "written")
	aTool.execute = func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		resp := agents.ToolCallResult(call, "written")
		resp.ToolStateUpdates = map[string]string{"a:record": "kept"}
		resp.AppStateUpdates = map[string]any{"step": "a"}
		return resp, nil
	}
	agentA := newScriptedAgent("agent-a", &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_a", "a_write", "{}"),
		toolCallResponse("call_transfer", "transfer_to_agent", `{"agent_name":"agent-b"}`),
	}}, hist, nil, []agents.Tool{aTool}, []*agents.Handoff{agents.NewHandoff("agent-b", "handles part b", agentB)})

	requireStatus(t, runAgent(t, agentA, &agents.AgentInput{Principal: agents.Principal{Namespace: "test"}, ThreadID: "thread-handoff-state", Message: userMessage("go"),
		ForwardedProps: map[string]any{"request": "r1"}, AppState: map[string]any{"channel": "ch-1"}}), agentstate.RunStatusCompleted)

	require.Equal(t, map[string]any{"request": "r1"}, bSaw.props)
	require.Equal(t, map[string]any{"channel": "ch-1", "step": "a"}, bSaw.app)
	require.Equal(t, "kept", bSaw.record)
}

// A sub-agent runs on its own thread: it is given the caller's forwarded props
// and app state to start from, but not the caller's RunState; the caller keeps
// only its record of the sub-agent's thread.
func TestSubAgentGetsPropsAndAppStateButItsOwnRunState(t *testing.T) {
	var childSaw sighting
	childTool := newFakeTool("child_look", false, "looked")
	childTool.execute = func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		childSaw = sighting{props: call.ForwardedProps, app: call.AppState, record: call.ToolState("parent:record")}
		return agents.ToolCallResult(call, "looked"), nil
	}
	child := agents.NewAgent(&agents.AgentOptions{Name: "child", Tools: []agents.Tool{childTool}}).WithLLM(&scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_child", "child_look", "{}"), textResponse("child done"),
	}})
	parentTool := newFakeTool("parent_write", false, "written")
	parentTool.execute = func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		resp := agents.ToolCallResult(call, "written")
		resp.ToolStateUpdates = map[string]string{"parent:record": "mine"}
		return resp, nil
	}
	var parentSaw *agentstate.RunState
	probe := newFakeTool("probe", false, "ok")
	probe.execute = func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		parentSaw = call.RunState
		return agents.ToolCallResult(call, "ok"), nil
	}
	parent := newScriptedAgent("parent", &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_write", "parent_write", "{}"),
		toolCallResponse("call_delegate", "child_agent", `{"message":"look"}`),
		toolCallResponse("call_probe", "probe", "{}"),
		textResponse("parent done"),
	}}, nil, nil, []agents.Tool{parentTool, probe,
		agenttools.NewAgentTool("child_agent", "delegate", child, agenttools.SubAgentContextModeIsolated)}, nil)

	requireStatus(t, runAgent(t, parent, &agents.AgentInput{Principal: agents.Principal{Namespace: "test"}, ThreadID: "thread-sub-state", Message: userMessage("go"),
		ForwardedProps: map[string]any{"request": "r1"}, AppState: map[string]any{"channel": "ch-1"}}), agentstate.RunStatusCompleted)

	require.Equal(t, map[string]any{"request": "r1"}, childSaw.props)
	require.Equal(t, map[string]any{"channel": "ch-1"}, childSaw.app)
	require.Empty(t, childSaw.record, "the caller's records stay the caller's")
	require.Equal(t, "mine", parentSaw.ToolState["parent:record"])
	require.Len(t, parentSaw.ToolState, 2, "and the caller keeps its record of the sub-agent's thread")
}
