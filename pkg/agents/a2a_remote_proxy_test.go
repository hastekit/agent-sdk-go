package agents_test

import (
	"context"
	"io"
	"iter"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

// proxyFor is an agent of this process that stands in for a fake remote one.
func proxyFor(t *testing.T, fake *fakeRemote) *agents.Agent {
	t.Helper()
	return agents.NewAgent(agents.RemoteAgentProxy(fake.agent(t, nil), nil))
}

func proxyTurn(thread, text string) *agents.AgentInput {
	return &agents.AgentInput{Principal: agents.Principal{Namespace: "acme"}, ThreadID: thread, Message: userMessage(text)}
}

// A proxy is called as any agent is: a turn in, the remote agent's answer
// out, with a thread of its own for each of the remote agent's conversations.
func TestRemoteAgentProxy_AnswersATurnWithTheRemoteAgentsAnswer(t *testing.T) {
	fake := newFakeRemote(t, fakeRemoteOptions{}, worksUntil(closed(), "You asked: "))
	proxy := proxyFor(t, fake)
	require.Equal(t, "support", proxy.Name, "the proxy is named for the remote agent unless told otherwise")

	out := runAgent(t, proxy, proxyTurn("thread-1", "how do I reset my password?"))
	require.Equal(t, "You asked: how do I reset my password?", out.Text())

	out = runAgent(t, proxy, proxyTurn("thread-1", "and on mobile?"))
	require.Equal(t, "You asked: and on mobile?", out.Text(), "only what the user has said since is sent")

	out = runAgent(t, proxy, proxyTurn("thread-2", "what plans are there?"))
	require.Equal(t, "You asked: what plans are there?", out.Text())

	received := fake.messages()
	require.Len(t, received, 3)
	require.Equal(t, received[0].contextID, received[1].contextID, "a thread is one conversation of the remote agent's")
	require.NotEqual(t, received[0].contextID, received[2].contextID)
	require.NotContains(t, received[0].contextID, "thread-1", "the remote agent learns no thread ID of ours")
}

func closed() <-chan struct{} {
	done := make(chan struct{})
	close(done)
	return done
}

// Whoever follows the run reads the answer as an agent's own, streamed as
// the remote agent writes it, with no call in between.
func TestRemoteAgentProxy_StreamsTheAnswerAsTheAgentsOwn(t *testing.T) {
	fake := newFakeRemote(t, fakeRemoteOptions{streaming: true}, answerWith("You asked: "))
	proxy := proxyFor(t, fake)

	handle, err := proxy.Execute(t.Context(), proxyTurn("thread-1", "is it up?"))
	require.NoError(t, err)
	var deltas []string
	for chunk := range handle.Chunks {
		if chunk == nil {
			continue
		}
		if delta := chunk.OfOutputTextDelta; delta != nil {
			deltas = append(deltas, delta.Delta)
		}
		require.Nil(t, chunk.OfFunctionCallArgumentsDone, "the proxy calls no tool")
	}
	out, err := handle.Result()
	require.NoError(t, err)
	require.Equal(t, "You asked: is it up?", out.Text())
	require.Equal(t, []string{"You asked: ", "is it up?"}, deltas, "the answer streams as the remote agent writes it")
}

// What the remote agent asks is the proxy's answer, and the user's next
// message the reply: it goes to the task that asked.
func TestRemoteAgentProxy_NextTurnAnswersWhatTheRemoteAgentAsked(t *testing.T) {
	fake := newFakeRemote(t, fakeRemoteOptions{}, asksWhichAccount(closed()))
	proxy := proxyFor(t, fake)

	out := runAgent(t, proxy, proxyTurn("thread-1", "reset my password"))
	require.Equal(t, "Which account is it?", out.Text(), "the question is put as the agent would put it")

	out = runAgent(t, proxy, proxyTurn("thread-1", "ops@acme.test"))
	require.Equal(t, "Reset link sent to ops@acme.test", out.Text())
	received := fake.messages()
	require.Len(t, received, 2)
	require.True(t, received[1].continues, "the reply went to the task that asked")
}

// A remote agent out of reach is said as the answer, as there is no model to
// make something of an error: a run of the proxy ends as any run does.
func TestRemoteAgentProxy_RemoteAgentOutOfReachIsSaidAsTheAnswer(t *testing.T) {
	fake := newFakeRemote(t, fakeRemoteOptions{}, worksUntil(closed(), ""))
	proxy := proxyFor(t, fake)
	fake.server.Close()

	out := runAgent(t, proxy, proxyTurn("thread-1", "hello?"))
	require.Equal(t, "Remote agent support is unavailable.", out.Text())
	require.NotContains(t, out.Text(), "127.0.0.1")
}

func TestRemoteAgentProxy_RemoteTaskThatFailsIsSaidAsTheAnswer(t *testing.T) {
	fake := newFakeRemote(t, fakeRemoteOptions{}, func(_ context.Context, ec *a2asrv.ExecutorContext, yield func(a2a.Event) bool) {
		if yield(a2a.NewSubmittedTask(ec, ec.Message)) {
			yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateFailed, agentSays(ec, "The billing system is down.")))
		}
	})
	out := runAgent(t, proxyFor(t, fake), proxyTurn("thread-1", "refund order 9"))
	require.Contains(t, out.Text(), "support could not complete the task")
	require.Contains(t, out.Text(), "The billing system is down.")
}

// Another agent calls the proxy as it calls any agent of this process.
func TestRemoteAgentProxy_AsASubAgent(t *testing.T) {
	fake := newFakeRemote(t, fakeRemoteOptions{}, worksUntil(closed(), "Support says: "))
	mainLLM := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call-1", "ask_support", `{"message":"reset steps please"}`),
		textResponse("Support gave me the steps."),
	}}
	main := agents.NewAgent(&agents.AgentOptions{
		Name:  "main",
		Tools: []agents.Tool{agents.NewAgentTool("ask_support", "Ask the support agent about the product.", proxyFor(t, fake), agents.SubAgentContextModeIsolated)},
	}).WithLLM(mainLLM)

	out := runAgent(t, main, &agents.AgentInput{Principal: agents.Principal{Namespace: "acme"}, ThreadID: "thread-main", Message: userMessage("how do I reset my password?")})
	require.Contains(t, messagesText(out.Output), "Support gave me the steps.")
	require.Contains(t, messagesText(mainLLM.request(1).Input.OfInputMessageList), "Support says: reset steps please")
	require.Len(t, fake.messages(), 1)
}

// A message that reaches the run while the remote agent works is sent when
// it has answered: the first answer is given, and the run goes on to the next.
func TestRemoteAgentProxy_MessageDuringARunIsSentAfterTheAnswer(t *testing.T) {
	release := make(chan struct{})
	fake := newFakeRemote(t, fakeRemoteOptions{}, worksUntil(release, "You asked: "))
	proxy := proxyFor(t, fake)

	first := proxyTurn("thread-1", "how do I reset my password?")
	first.StreamID = agents.StreamIDForThread("acme", "thread-1")
	handle, err := proxy.Execute(t.Context(), first)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(fake.messages()) == 1 }, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, proxy.StreamBroker().EnqueueMessage(t.Context(), first.StreamID, userMessage("and on mobile?")))
	close(release)

	out, err := handle.Result()
	require.NoError(t, err)
	text := messagesText(out.Output)
	require.Contains(t, text, "You asked: how do I reset my password?")
	require.Contains(t, text, "You asked: and on mobile?")
	received := fake.messages()
	require.Len(t, received, 2)
	require.Equal(t, "and on mobile?", received[1].text)
}

// A model call tried again, as a durable runtime tries a failed one, finds
// the message it sent and waits for that task: the remote agent hears it once.
func TestRemoteAgentProxy_ModelCallTriedAgainSendsNothingTwice(t *testing.T) {
	release := make(chan struct{})
	fake := newFakeRemote(t, fakeRemoteOptions{}, worksUntil(release, "You asked: "))
	model, ok := agents.RemoteAgentProxy(fake.agent(t, nil), nil).LLM.(agents.ModelCallProvider)
	require.True(t, ok)
	call := &agents.ModelCall{AgentName: "support", Principal: agents.Principal{Namespace: "acme"}, ThreadID: "thread-1", RunID: "run-1"}
	turn := "a long job"
	request := &responses.Request{Input: responses.InputUnion{OfInputMessageList: userMessage(turn).Messages}}

	// The first try is cut off while the remote agent works, as when its
	// worker dies. Answered in one response, it never learned its task.
	first, cancel := context.WithCancel(t.Context())
	stream, err := model.NewStreamingResponsesForCall(first, call, request)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(fake.messages()) == 1 }, 5*time.Second, 10*time.Millisecond)
	cancel()
	for range stream {
	}
	require.Empty(t, fake.cancelledTasks(), "the task is left to the next try")

	close(release)
	stream, err = model.NewStreamingResponsesForCall(t.Context(), call, request)
	require.NoError(t, err)
	response, err := (&agents.Accumulator{}).ReadStream(t.Context(), stream, func(*responses.ResponseChunk) {})
	require.NoError(t, err)
	require.Equal(t, "You asked: a long job", strings.TrimSpace(messagesText(outputAsInput(response.Output))))
	require.Len(t, fake.messages(), 1, "the message was sent once")
}

func outputAsInput(output []responses.OutputMessageUnion) []responses.InputMessageUnion {
	var input []responses.InputMessageUnion
	for _, item := range output {
		input = append(input, responses.InputMessageUnion{OfOutputMessage: item.OfOutputMessage})
	}
	return input
}

// A remote agent that cannot list a conversation's tasks cannot be stood in
// for: its turns fail, and no runtime tries them again.
func TestRemoteAgentProxy_RemoteAgentThatListsNoTasksIsRefused(t *testing.T) {
	fake := newFakeRemote(t, fakeRemoteOptions{}, worksUntil(closed(), ""))
	fake.lack("ListTasks")
	proxy := proxyFor(t, fake)

	handle, err := proxy.Execute(t.Context(), proxyTurn("thread-1", "hello?"))
	require.NoError(t, err)
	_, err = handle.Result()
	require.ErrorIs(t, err, agents.ErrRemoteAgentListsNoTasks)
	require.True(t, agents.IsTerminalModelCallError(err))
	require.Empty(t, fake.messages())
}

// A task left waiting for an authorization is looked in on by the next turn,
// whose message is not sent.
func TestRemoteAgentProxy_TaskWaitingForAuthorizationIsLookedInOn(t *testing.T) {
	hold, authorized, finish := closed(), make(chan struct{}), make(chan struct{})
	fake := newFakeRemote(t, fakeRemoteOptions{}, needsApproval(hold, authorized, finish))
	proxy := proxyFor(t, fake)

	out := runAgent(t, proxy, proxyTurn("thread-1", "refund order 9"))
	require.Contains(t, out.Text(), "Approve at https://support.test/approve/1")
	require.Contains(t, out.Text(), "send a message to get the answer")

	out = runAgent(t, proxy, proxyTurn("thread-1", "is it done?"))
	require.Contains(t, out.Text(), "Approve at https://support.test/approve/1", "still waiting, it says so again")

	close(authorized)
	require.Eventually(t, func() bool { return fake.taskState(t) != a2a.TaskStateAuthRequired }, 5*time.Second, 10*time.Millisecond)
	close(finish)
	out = runAgent(t, proxy, proxyTurn("thread-1", "done, approved"))
	require.Contains(t, out.Text(), "Refund issued")
	require.Len(t, fake.messages(), 1, "a message cannot give an authorization, so none was sent")

	out = runAgent(t, proxy, proxyTurn("thread-1", "thanks! and order 10?"))
	require.Len(t, fake.messages(), 2, "once its answer is given, the next message is sent")
	require.False(t, fake.messages()[1].continues)
	require.NotContains(t, out.Text(), "was not sent")
}

// A task that finishes after its turn gave up on it, with no turn waiting,
// is not lost: the next turn gives its answer, rather than sending a message
// written without it.
func TestRemoteAgentProxy_TaskThatFinishedUnwatchedIsAnsweredNext(t *testing.T) {
	hold, authorized, finish := closed(), make(chan struct{}), make(chan struct{})
	fake := newFakeRemote(t, fakeRemoteOptions{}, needsApproval(hold, authorized, finish))
	proxy := proxyFor(t, fake)

	out := runAgent(t, proxy, proxyTurn("thread-1", "refund order 9"))
	require.Contains(t, out.Text(), "Approve at https://support.test/approve/1")
	close(authorized)
	close(finish)
	require.Eventually(t, func() bool { return fake.taskState(t) == a2a.TaskStateCompleted }, 5*time.Second, 10*time.Millisecond)

	out = runAgent(t, proxy, proxyTurn("thread-1", "approved it, and what about order 10?"))
	require.Contains(t, out.Text(), "Refund issued")
	require.Contains(t, out.Text(), "your last message was not sent")
	require.Len(t, fake.messages(), 1)

	runAgent(t, proxy, proxyTurn("thread-1", "what about order 10?"))
	require.Len(t, fake.messages(), 2, "the answer given, the next message is sent")
}

// A remote agent that will not list its tasks to an unknown caller, as a
// stock a2a-go server without authentication will not, is refused the same
// way, with what to do about it.
func TestRemoteAgentProxy_RemoteAgentThatListsNoTasksToThisCallerIsRefused(t *testing.T) {
	server := httptest.NewServer(a2asrv.NewJSONRPCHandler(a2asrv.NewHandler(
		a2asrv.AgentExecutorFunc(func(_ context.Context, ec *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) {
				yield(a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("hello")), nil)
			}
		}), a2asrv.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))))
	t.Cleanup(server.Close)
	remote, err := agents.NewRemoteAgent(agents.RemoteAgentOptions{Name: "support", Endpoint: server.URL, Timeout: 10 * time.Second})
	require.NoError(t, err)
	t.Cleanup(remote.Close)

	handle, err := agents.NewAgent(agents.RemoteAgentProxy(remote, nil)).Execute(t.Context(), proxyTurn("thread-1", "hello?"))
	require.NoError(t, err)
	_, err = handle.Result()
	require.ErrorIs(t, err, agents.ErrRemoteAgentListsNoTasksForCaller)
	require.Contains(t, err.Error(), "RemoteAgentOptions.Headers")
}

// taskState is where the task of the agent's first message stands.
func (f *fakeRemote) taskState(t *testing.T) a2a.TaskState {
	t.Helper()
	client, err := a2aclient.NewFromEndpoints(t.Context(), []*a2a.AgentInterface{a2a.NewAgentInterface(f.server.URL+"/a2a", a2a.TransportProtocolJSONRPC)})
	require.NoError(t, err)
	task, err := client.GetTask(t.Context(), &a2a.GetTaskRequest{ID: f.messages()[0].taskID})
	require.NoError(t, err)
	return task.Status.State
}
