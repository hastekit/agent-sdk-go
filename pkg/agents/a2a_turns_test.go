package agents_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

// Two tasks of one A2A context are turns of one conversation, however close
// together they arrive.
func TestA2ATasksOfOneContextTakeTurns(t *testing.T) {
	working, finish := make(chan struct{}, 2), make(chan struct{})
	tool := &blockingTool{fakeTool: newFakeTool("look", false, "done"), working: working, finish: finish}
	llm := &scriptedLLM{script: []*responses.Response{toolCallResponse("call-1", "look", "{}"), textResponse("first"), textResponse("second")}}
	agent := agents.NewAgent(&agents.AgentOptions{Name: "support", Tools: []agents.Tool{tool}}).WithLLM(llm)
	var handler http.Handler = agent.A2A(&a2a.AgentCard{Name: "support"}).InvokeHandler
	server := httptest.NewServer(handler)
	defer server.Close()
	client, err := a2aclient.NewFromEndpoints(t.Context(), []*a2a.AgentInterface{a2a.NewAgentInterface(server.URL, a2a.TransportProtocolJSONRPC)})
	require.NoError(t, err)

	send := func(text string, result chan<- string) {
		message := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(text))
		message.ContextID = "c1"
		reply, err := client.SendMessage(t.Context(), &a2a.SendMessageRequest{Message: message})
		if err != nil {
			result <- err.Error()
			return
		}
		result <- reply.(*a2a.Task).Artifacts[0].Parts[0].Text()
	}
	one, two := make(chan string, 1), make(chan string, 1)
	go send("one", one)
	<-working
	go send("two", two)
	select {
	case got := <-two:
		t.Errorf("the second task ran alongside the first: %s", got)
		two <- got
	case <-time.After(200 * time.Millisecond):
	}
	close(finish)
	require.Equal(t, "first", <-one)
	require.Equal(t, "second", <-two)
	// The second turn saw the first one whole.
	require.Contains(t, messagesText(llm.request(2).Input.OfInputMessageList), "first")
}

// A task waiting for its turn is already one a message can be sent to, and one
// that can be cancelled.
func TestA2ATaskWaitingForItsTurnIsSteeredAndCancelled(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	llm := newGatedLLM(textResponse("first"), textResponse("second"), textResponse("unexpected"))
	agent := agents.NewAgent(&agents.AgentOptions{Name: "support"}).WithLLM(llm)
	client, err := a2aclient.NewFromEndpoints(ctx, []*a2a.AgentInterface{a2a.NewAgentInterface(servedAgent(t, agent, true)+"/a2a", a2a.TransportProtocolJSONRPC)})
	require.NoError(t, err)

	send := func(text string, task a2a.TaskID) a2a.TaskID {
		message := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(text))
		message.ContextID, message.TaskID = "c1", task
		reply, err := client.SendMessage(ctx, &a2a.SendMessageRequest{Message: message, Config: &a2a.SendMessageConfig{ReturnImmediately: true}})
		require.NoError(t, err)
		return reply.(*a2a.Task).ID
	}
	state := func(task a2a.TaskID) a2a.TaskState {
		got, err := client.GetTask(ctx, &a2a.GetTaskRequest{ID: task})
		require.NoError(t, err)
		return got.Status.State
	}

	one := send("one", "")
	<-llm.entered
	two, three := send("two", ""), send("three", "")
	for _, task := range []a2a.TaskID{two, three} {
		require.Eventually(t, func() bool { return state(task) == a2a.TaskStateWorking }, 5*time.Second, 10*time.Millisecond)
	}
	require.Equal(t, two, send("and this", two))
	cancelled, err := client.CancelTask(ctx, &a2a.CancelTaskRequest{ID: three})
	require.NoError(t, err)
	require.Equal(t, a2a.TaskStateCanceled, cancelled.Status.State)
	close(llm.release)

	require.Eventually(t, func() bool { return state(two) == a2a.TaskStateCompleted }, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, a2a.TaskStateCompleted, state(one))
	time.Sleep(100 * time.Millisecond) // long enough for the cancelled task to run, if it would
	require.Equal(t, a2a.TaskStateCanceled, state(three))
	require.Equal(t, 2, llm.callCount())
	said := messagesText(llm.request(1).Input.OfInputMessageList)
	require.Contains(t, said, "two")
	require.Contains(t, said, "and this")
	require.NotContains(t, said, "three")
}

type blockingTool struct {
	*fakeTool
	working chan<- struct{}
	finish  <-chan struct{}
}

func (b *blockingTool) Execute(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
	b.working <- struct{}{}
	<-b.finish
	return b.fakeTool.Execute(ctx, call)
}
