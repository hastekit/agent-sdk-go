package agents_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
)

func offeredTools(req *responses.Request) []string {
	var names []string
	for _, tool := range req.Tools {
		if tool.OfFunction != nil {
			names = append(names, tool.OfFunction.Name)
		}
	}
	return names
}

// An agent with SelfSpawn set hands a task to a fresh copy of itself, on a
// hidden thread parented to the calling one. The copy is not offered the
// tool, so copies do not nest. Built through WithLLM, as the copy must be the
// agent with the model, not the one it was copied from.
func TestAgentSpawnsACopyOfItself(t *testing.T) {
	llm := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_spawn", agents.DefaultSelfSpawnToolName, `{"message":"dig into X"}`),
		textResponse("X is 7"),
		textResponse("done: X is 7"),
	}}
	persistence := history.NewInMemoryConversationPersistence()
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "worker", History: history.NewConversationManager(persistence),
		SelfSpawn: &agents.SelfSpawnOptions{},
	}).WithLLM(llm)

	out := runAgent(t, agent, &agents.AgentInput{Principal: agents.Principal{Namespace: "test"}, ThreadID: "main", Message: userMessage("work on it")})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	assert.Contains(t, messagesText(out.Output), "done: X is 7")

	require.Equal(t, 3, llm.callCount())
	assert.Contains(t, offeredTools(llm.request(0)), agents.DefaultSelfSpawnToolName)
	assert.NotContains(t, offeredTools(llm.request(1)), agents.DefaultSelfSpawnToolName, "the copy cannot spawn copies")
	assert.Contains(t, offeredTools(llm.request(2)), agents.DefaultSelfSpawnToolName)
	input, err := json.Marshal(llm.request(2).Input)
	require.NoError(t, err)
	assert.Contains(t, string(input), "X is 7", "the copy's answer is the tool's result")

	threads, err := persistence.ListThreads(t.Context(), principal.Principal{Namespace: "test"}, "")
	require.NoError(t, err)
	i := slices.IndexFunc(threads, func(thread history.ThreadInfo) bool { return thread.Hidden })
	require.GreaterOrEqual(t, i, 0, "the copy works on a hidden thread")
	assert.Equal(t, "main", threads[i].ParentThreadID)
	assert.Equal(t, "worker", threads[i].AgentName)
}

// A sub-agent's thread stays one when it is resumed without its parent being
// named again, so a top-level-only tool stays hidden from it.
func TestTopLevelOnlyToolsStayHiddenOnARestoredSubAgentThread(t *testing.T) {
	llm := &scriptedLLM{script: []*responses.Response{textResponse("one"), textResponse("two"), textResponse("three")}}
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "worker", History: history.NewConversationManager(history.NewInMemoryConversationPersistence()),
		SelfSpawn: &agents.SelfSpawnOptions{},
	}).WithLLM(llm)

	runAgent(t, agent, &agents.AgentInput{Principal: agents.Principal{Namespace: "test"}, ThreadID: "child", ParentThreadID: "main", Hidden: true, Message: userMessage("first")})
	runAgent(t, agent, &agents.AgentInput{Principal: agents.Principal{Namespace: "test"}, ThreadID: "child", Message: userMessage("second")})
	runAgent(t, agent, &agents.AgentInput{Principal: agents.Principal{Namespace: "test"}, ThreadID: "main", Message: userMessage("third")})

	assert.NotContains(t, offeredTools(llm.request(0)), agents.DefaultSelfSpawnToolName)
	assert.NotContains(t, offeredTools(llm.request(1)), agents.DefaultSelfSpawnToolName, "the stored parent counts")
	assert.Contains(t, offeredTools(llm.request(2)), agents.DefaultSelfSpawnToolName, "a top-level thread is offered it")
}

// The tool SelfSpawn adds is a sub-agent tool that starts a fresh copy per call
// by default, and it is added to the options too, for a durable runtime to
// register — once, however often the options are built into an agent.
func TestSelfSpawnAddsItsToolToTheOptions(t *testing.T) {
	options := &agents.AgentOptions{Name: "worker", SelfSpawn: &agents.SelfSpawnOptions{ToolName: "delegate", Async: true}}
	agents.NewAgent(options)
	agents.NewAgent(options)

	require.Len(t, options.Tools, 1)
	tool := options.Tools[0]
	assert.True(t, agents.IsSubAgentTool(tool))
	_, async := tool.(agents.BackgroundTool)
	assert.True(t, async)
	descriptor := tool.GetToolDescriptor()
	assert.True(t, descriptor.TopLevelOnly)
	assert.Equal(t, "delegate", descriptor.ToolUnion.OfFunction.Name)
	assert.Equal(t, agents.SelfSpawnDescription, *descriptor.ToolUnion.OfFunction.Description)
	assert.Contains(t, descriptor.ToolUnion.OfFunction.Parameters["properties"], "thread_id",
		"a fresh copy per call, which the model can continue by its thread id")
}
