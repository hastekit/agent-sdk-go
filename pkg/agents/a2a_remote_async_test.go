package agents_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

// worksUntil is a remote agent that works on a task until released, then
// answers with prefix and the message that started the task.
func worksUntil(release <-chan struct{}, prefix string) func(context.Context, *a2asrv.ExecutorContext, func(a2a.Event) bool) {
	return func(ctx context.Context, ec *a2asrv.ExecutorContext, yield func(a2a.Event) bool) {
		if ec.StoredTask == nil && !yield(a2a.NewSubmittedTask(ec, ec.Message)) {
			return
		}
		if !yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateWorking, agentSays(ec, "Looking that up"))) {
			return
		}
		select {
		case <-release:
		case <-ctx.Done():
			return
		}
		if yield(a2a.NewArtifactEvent(ec, a2a.NewTextPart(prefix+ec.Message.Parts[0].Text()))) {
			yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateCompleted, nil))
		}
	}
}

// asyncCall is a tool call as the agent loop would make it; each call of a
// thread has its own ID.
func asyncCall(callID, threadID string, state map[string]string, args string) *agents.ToolCall {
	call := remoteCall("acme", threadID, state, args)
	call.ID, call.CallID = "fc_"+callID, callID
	return call
}

// waitFor is the background task a call's response started, as the agent
// would hand it to AwaitTask.
func waitFor(t *testing.T, call *agents.ToolCall, response *agents.ToolCallResponse) agents.BackgroundTaskRef {
	t.Helper()
	require.NotEmpty(t, response.TaskID, "the call left a task to wait for")
	return agents.BackgroundTaskRef{
		TaskID:    response.TaskID,
		CallID:    call.CallID,
		ToolName:  call.Name,
		AgentName: call.AgentName,
		Principal: agents.Principal{Namespace: call.Principal.Namespace},
		ThreadID:  call.ThreadID,
		Payload:   response.TaskPayload,
	}
}

func awaited(t *testing.T, tool *agents.AsyncRemoteAgentTool, ref agents.BackgroundTaskRef) string {
	t.Helper()
	result, err := tool.AwaitTask(t.Context(), ref, nil)
	require.NoError(t, err)
	return backgroundText(t, result)
}

func backgroundText(t *testing.T, result agents.BackgroundResult) string {
	t.Helper()
	require.NotNil(t, result.Output)
	require.NotNil(t, result.Output.Output.OfString)
	return *result.Output.Output.OfString
}

// asyncThread is a thread calling an async remote agent tool. It keeps the
// run's state as the agent loop does: from each call, and from each wait
// whose result it takes up.
type asyncThread struct {
	t     *testing.T
	tool  *agents.AsyncRemoteAgentTool
	state map[string]string
	calls int
}

func (th *asyncThread) call(args string) (*agents.ToolCall, *agents.ToolCallResponse) {
	th.t.Helper()
	th.calls++
	call := asyncCall(fmt.Sprintf("call_%d", th.calls), "thread-1", th.state, args)
	response, err := th.tool.Execute(th.t.Context(), call)
	require.NoError(th.t, err)
	th.state = applyState(th.state, response)
	return call, response
}

// take is the thread taking up a wait's result.
func (th *asyncThread) take(result agents.BackgroundResult) string {
	th.t.Helper()
	th.state = applyState(th.state, &agents.ToolCallResponse{ToolStateUpdates: result.ToolStateUpdates})
	return backgroundText(th.t, result)
}

// wait waits for the task a call left working, and takes its result up.
func (th *asyncThread) wait(call *agents.ToolCall, response *agents.ToolCallResponse) string {
	th.t.Helper()
	result, err := th.tool.AwaitTask(th.t.Context(), waitFor(th.t, call, response), nil)
	require.NoError(th.t, err)
	return th.take(result)
}

// said is what a call came to: its own result, or that of the wait it left.
func (th *asyncThread) said(args string) string {
	th.t.Helper()
	call, response := th.call(args)
	if response.TaskID != "" {
		return th.wait(call, response)
	}
	return resultText(th.t, response)
}

func TestAsyncRemoteAgentTool_AnswerArrivesInTheBackground(t *testing.T) {
	release := make(chan struct{})
	fake := newFakeRemote(t, fakeRemoteOptions{streaming: true}, worksUntil(release, "You asked: "))
	tool := agents.NewAsyncRemoteAgentTool("ask_support", "d", fake.agent(t, nil), "")
	thread := &asyncThread{t: t, tool: tool}

	call, started := thread.call(`{"message":"how do I reset my password?"}`)
	require.Contains(t, resultText(t, started), "Started support")
	require.Contains(t, resultText(t, started), "its answer will arrive on its own")
	require.Len(t, started.ToolStateUpdates, 1, "the task left working is all the run keeps")

	progress := &recordedProgress{}
	ref := waitFor(t, call, started)
	type waited struct {
		result agents.BackgroundResult
		err    error
	}
	done := make(chan waited, 1)
	go func() {
		result, err := tool.AwaitTask(context.Background(), ref, progress)
		done <- waited{result, err}
	}()

	require.Eventually(t, func() bool {
		progress.mu.Lock()
		defer progress.mu.Unlock()
		return len(progress.updates) > 0
	}, 3*time.Second, 10*time.Millisecond, "the remote agent's status is reported while it works")
	select {
	case <-done:
		t.Fatal("the wait ended before the task did")
	default:
	}

	close(release)
	select {
	case end := <-done:
		require.NoError(t, end.err)
		require.Equal(t, "You asked: how do I reset my password?", thread.take(end.result))
	case <-time.After(10 * time.Second):
		t.Fatal("the task's answer was not delivered")
	}
	progress.mu.Lock()
	require.Equal(t, []string{"Looking that up"}, progress.updates, "a status is reported once")
	progress.mu.Unlock()
	require.Len(t, fake.messages(), 1, "waiting sends the remote agent nothing")

	// The task is over: the next call starts another in the same conversation.
	next, again := thread.call(`{"message":"and on mobile?"}`)
	require.Contains(t, resultText(t, again), "Started support")
	require.NotEqual(t, started.TaskID, again.TaskID, "each call's wait is its own")
	require.Equal(t, "You asked: and on mobile?", thread.wait(next, again))
	received := fake.messages()
	require.Len(t, received, 2)
	require.False(t, received[1].continues)
	require.Equal(t, received[0].contextID, received[1].contextID)
	require.NotEqual(t, received[0].taskID, received[1].taskID)
}

func TestAsyncRemoteAgentTool_ReplyThatIsAllThereIsNeedsNoWait(t *testing.T) {
	fake := newFakeRemote(t, fakeRemoteOptions{}, func(_ context.Context, ec *a2asrv.ExecutorContext, yield func(a2a.Event) bool) {
		yield(agentSays(ec, "It is in Settings."))
	})
	tool := agents.NewAsyncRemoteAgentTool("ask_support", "d", fake.agent(t, nil), agents.SubAgentContextModeNone)

	answered, err := tool.Execute(t.Context(), asyncCall("call_1", "thread-1", nil, `{"message":"where is it?"}`))
	require.NoError(t, err)
	require.Empty(t, answered.TaskID)
	require.Contains(t, resultText(t, answered), "It is in Settings.")
	require.Contains(t, resultText(t, answered), "Thread ID: ")
}

// A remote agent served by the A2A SDK's own handler takes one execution a
// task: a message for a task under way is refused, and the model is told so.
func TestAsyncRemoteAgentTool_MessageARemoteAgentWillNotTakeWhileItWorks(t *testing.T) {
	release := make(chan struct{})
	fake := newFakeRemote(t, fakeRemoteOptions{}, worksUntil(release, "You asked: "))
	thread := &asyncThread{t: t, tool: agents.NewAsyncRemoteAgentTool("ask_support", "d", fake.agent(t, nil), "")}

	call, started := thread.call(`{"message":"reset my password"}`)

	_, busy := thread.call(`{"message":"it is urgent"}`)
	require.Contains(t, resultText(t, busy), "did not take this message")
	require.Empty(t, busy.TaskID, "nothing new is waited for")
	require.Empty(t, busy.ToolStateUpdates)
	require.Len(t, fake.messages(), 1)

	close(release)
	require.Equal(t, "You asked: reset my password", thread.wait(call, started))
	require.Empty(t, fake.cancelledTasks())
}

// asksWhichAccount is a remote agent that works until released, asks which
// account is meant, and sends that account a reset link.
func asksWhichAccount(release <-chan struct{}) func(context.Context, *a2asrv.ExecutorContext, func(a2a.Event) bool) {
	return func(ctx context.Context, ec *a2asrv.ExecutorContext, yield func(a2a.Event) bool) {
		if ec.StoredTask != nil {
			if yield(a2a.NewArtifactEvent(ec, a2a.NewTextPart("Reset link sent to "+ec.Message.Parts[0].Text()))) {
				yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateCompleted, nil))
			}
			return
		}
		if !yield(a2a.NewSubmittedTask(ec, ec.Message)) || !yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateWorking, nil)) {
			return
		}
		select {
		case <-release:
		case <-ctx.Done():
			return
		}
		yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateInputRequired, agentSays(ec, "Which account is it?")))
	}
}

func TestAsyncRemoteAgentTool_QuestionEndsTheWaitAndTheNextCallAnswersIt(t *testing.T) {
	release := make(chan struct{})
	fake := newFakeRemote(t, fakeRemoteOptions{}, asksWhichAccount(release))
	thread := &asyncThread{t: t, tool: agents.NewAsyncRemoteAgentTool("ask_support", "d", fake.agent(t, nil), "")}

	call, started := thread.call(`{"message":"reset my password"}`)
	close(release)
	question := thread.wait(call, started)
	require.Contains(t, question, "Which account is it?")
	require.Contains(t, question, "Call this tool again with the answer")

	// The wait recorded that the task asked: the call's message is its answer.
	require.Equal(t, "Reset link sent to ops@acme.test", thread.said(`{"message":"ops@acme.test"}`))
	received := fake.messages()
	require.Len(t, received, 2)
	require.True(t, received[1].continues, "the answer went to the task that asked")
}

// A task that stops to ask while the model thinks it at work has asked
// nothing the model has seen. A message written meanwhile is not its answer.
func TestAsyncRemoteAgentTool_MessageForATaskThatJustAskedIsNotSentAsItsAnswer(t *testing.T) {
	release := make(chan struct{})
	fake := newFakeRemote(t, fakeRemoteOptions{}, asksWhichAccount(release))
	thread := &asyncThread{t: t, tool: agents.NewAsyncRemoteAgentTool("ask_support", "d", fake.agent(t, nil), "")}

	call, started := thread.call(`{"message":"reset my password"}`)
	close(release)
	client, err := a2aclient.NewFromEndpoints(t.Context(), []*a2a.AgentInterface{a2a.NewAgentInterface(fake.server.URL+"/a2a", a2a.TransportProtocolJSONRPC)})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		task, err := client.GetTask(t.Context(), &a2a.GetTaskRequest{ID: fake.messages()[0].taskID})
		return err == nil && task.Status.State == a2a.TaskStateInputRequired
	}, 3*time.Second, 10*time.Millisecond)

	// The task has asked, and the wait has not reported the question yet.
	_, held := thread.call(`{"message":"it is urgent"}`)
	require.Contains(t, resultText(t, held), "has just stopped its current task")
	require.Contains(t, resultText(t, held), "This message was not sent")
	require.Empty(t, held.TaskID, "the wait going for the task reports what it asks")
	require.Len(t, fake.messages(), 1)

	require.Contains(t, thread.wait(call, started), "Which account is it?")
	require.Equal(t, "Reset link sent to ops@acme.test", thread.said(`{"message":"ops@acme.test"}`))
	require.Len(t, fake.messages(), 2)
}

// needsApproval is a remote agent whose task works until hold, waits for an
// authorization until authorized, works on until finish, and answers.
func needsApproval(hold, authorized, finish <-chan struct{}) func(context.Context, *a2asrv.ExecutorContext, func(a2a.Event) bool) {
	return func(ctx context.Context, ec *a2asrv.ExecutorContext, yield func(a2a.Event) bool) {
		if !yield(a2a.NewSubmittedTask(ec, ec.Message)) || !yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateWorking, nil)) {
			return
		}
		for _, step := range []struct {
			gate  <-chan struct{}
			event a2a.Event
		}{
			{hold, a2a.NewStatusUpdateEvent(ec, a2a.TaskStateAuthRequired, agentSays(ec, "Approve at https://support.test/approve/1"))},
			{authorized, a2a.NewStatusUpdateEvent(ec, a2a.TaskStateWorking, nil)},
			{finish, a2a.NewArtifactEvent(ec, a2a.NewTextPart("Refund issued"))},
		} {
			select {
			case <-step.gate:
			case <-ctx.Done():
				return
			}
			if !yield(step.event) {
				return
			}
		}
		yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateCompleted, nil))
	}
}

func TestAsyncRemoteAgentTool_AuthorizationIsReportedAndWaitedForAgain(t *testing.T) {
	hold, authorized, finish := make(chan struct{}), make(chan struct{}), make(chan struct{})
	fake := newFakeRemote(t, fakeRemoteOptions{}, needsApproval(hold, authorized, finish))
	thread := &asyncThread{t: t, tool: agents.NewAsyncRemoteAgentTool("ask_support", "d", fake.agent(t, nil), "")}

	call, started := thread.call(`{"message":"refund order 9"}`)
	close(hold)
	waiting := thread.wait(call, started)
	require.Contains(t, waiting, "Approve at https://support.test/approve/1")
	require.Contains(t, waiting, "waiting for an authorization")

	_, still := thread.call(`{"message":"is it done?"}`)
	require.Empty(t, still.TaskID)
	require.Contains(t, resultText(t, still), "waiting for an authorization")
	require.Contains(t, resultText(t, still), "the message of this call was not sent")

	// Authorized, the task goes back to work: the call that finds it so waits
	// for it, having sent it nothing.
	close(authorized)
	var back *agents.ToolCall
	var working *agents.ToolCallResponse
	require.Eventually(t, func() bool {
		back, working = thread.call(`{"message":"the user approved"}`)
		return working.TaskID != ""
	}, 3*time.Second, 20*time.Millisecond)
	require.Contains(t, resultText(t, working), "the message of this call was not sent")
	require.Contains(t, resultText(t, working), "is working on that task, in the background")
	close(finish)
	require.Equal(t, "Refund issued", thread.wait(back, working))
	require.Len(t, fake.messages(), 1, "a message cannot give an authorization, so none was sent to the waiting task")
}

// The wait that reported the authorization is over, and nothing is waiting
// for the task when it is given: the next call is what finds that out, and
// the task's answer must not be lost to it.
func TestAsyncRemoteAgentTool_TaskAuthorizedAfterItsWaitEndedIsNotLost(t *testing.T) {
	t.Run("back at work", func(t *testing.T) {
		hold, authorized, finish := make(chan struct{}), make(chan struct{}), make(chan struct{})
		fake := newFakeRemote(t, fakeRemoteOptions{}, needsApproval(hold, authorized, finish))
		thread := &asyncThread{t: t, tool: agents.NewAsyncRemoteAgentTool("ask_support", "d", fake.agent(t, nil), "")}

		call, started := thread.call(`{"message":"refund order 9"}`)
		close(hold)
		require.Contains(t, thread.wait(call, started), "waiting for an authorization")

		close(authorized)
		var back *agents.ToolCall
		var working *agents.ToolCallResponse
		require.Eventually(t, func() bool {
			back, working = thread.call(`{"message":"approved, go on"}`)
			return working.TaskID != ""
		}, 3*time.Second, 20*time.Millisecond, "the task at work again is waited for")
		require.NotContains(t, resultText(t, working), "was added to it", "no wait was going for the task to cover the message")
		close(finish)
		require.Equal(t, "Refund issued", thread.wait(back, working))
		require.Len(t, fake.messages(), 1)
	})

	t.Run("finished", func(t *testing.T) {
		hold, authorized, finish := make(chan struct{}), make(chan struct{}), make(chan struct{})
		fake := newFakeRemote(t, fakeRemoteOptions{}, needsApproval(hold, authorized, finish))
		thread := &asyncThread{t: t, tool: agents.NewAsyncRemoteAgentTool("ask_support", "d", fake.agent(t, nil), "")}

		call, started := thread.call(`{"message":"refund order 9"}`)
		close(hold)
		require.Contains(t, thread.wait(call, started), "waiting for an authorization")

		close(authorized)
		close(finish)
		var answer string
		require.Eventually(t, func() bool {
			answer = thread.said(`{"message":"is it done?"}`)
			return strings.Contains(answer, "Refund issued")
		}, 3*time.Second, 20*time.Millisecond, "the answer of the task is delivered by the call that finds it over")
		require.Len(t, fake.messages(), 1, "the call's message started no task of its own")

		// Delivered once: the task is over for the conversation.
		_, next := thread.call(`{"message":"refund order 10 too"}`)
		require.Contains(t, resultText(t, next), "Started support")
		require.Len(t, fake.messages(), 2)
	})
}

// A wait that could not reach the remote agent for too long gives the task
// up without knowing how it stands. The next call looks, and waits again.
func TestAsyncRemoteAgentTool_TaskItsWaitGaveUpIsLookedInOn(t *testing.T) {
	t.Cleanup(agents.SetRemoteAgentUnreachableFor(300 * time.Millisecond))
	// gaveUp is a thread whose wait has given its task up, with the remote
	// agent back in reach.
	gaveUp := func(t *testing.T) (*asyncThread, *fakeRemote, chan struct{}) {
		release := make(chan struct{})
		fake := newFakeRemote(t, fakeRemoteOptions{}, worksUntil(release, "You asked: "))
		thread := &asyncThread{t: t, tool: agents.NewAsyncRemoteAgentTool("ask_support", "d", fake.agent(t, nil), "")}
		call, started := thread.call(`{"message":"a long job"}`)
		fake.fail("GetTask")
		lost := thread.wait(call, started)
		require.Contains(t, lost, "support could not be reached for its answer")
		require.Contains(t, lost, "call this tool again to find out")
		require.NotContains(t, lost, fake.server.URL)
		fake.fail("")
		return thread, fake, release
	}

	t.Run("still working", func(t *testing.T) {
		thread, fake, release := gaveUp(t)
		call, working := thread.call(`{"message":"any news?"}`)
		require.NotEmpty(t, working.TaskID, "the task is waited for again")
		require.Contains(t, resultText(t, working), "the task support was given earlier; the message of this call was not sent")
		close(release)
		require.Equal(t, "You asked: a long job", thread.wait(call, working))
		require.Len(t, fake.messages(), 1)
	})

	t.Run("finished", func(t *testing.T) {
		thread, fake, release := gaveUp(t)
		close(release)
		var answer string
		require.Eventually(t, func() bool {
			answer = thread.said(`{"message":"any news?"}`)
			return strings.Contains(answer, "You asked: a long job")
		}, 3*time.Second, 20*time.Millisecond)
		require.Len(t, fake.messages(), 1)
	})
}

// A remote agent out of reach for a moment is asked again: the wait is not
// given up for a restart.
func TestAsyncRemoteAgentTool_WaitOutlastsAShortOutage(t *testing.T) {
	release := make(chan struct{})
	fake := newFakeRemote(t, fakeRemoteOptions{}, worksUntil(release, "You asked: "))
	thread := &asyncThread{t: t, tool: agents.NewAsyncRemoteAgentTool("ask_support", "d", fake.agent(t, nil), "")}

	call, started := thread.call(`{"message":"a long job"}`)
	fake.fail("GetTask")
	go func() {
		time.Sleep(700 * time.Millisecond)
		fake.fail("")
		close(release)
	}()
	require.Equal(t, "You asked: a long job", thread.wait(call, started))
}

func TestAsyncRemoteAgentTool_TaskOutOfTimeIsCancelledAndReported(t *testing.T) {
	fake := newFakeRemote(t, fakeRemoteOptions{}, worksUntil(make(chan struct{}), ""))
	remote := fake.agent(t, func(opts *agents.RemoteAgentOptions) { opts.TaskTimeout = 400 * time.Millisecond })
	tool := agents.NewAsyncRemoteAgentTool("ask_support", "d", remote, agents.SubAgentContextModeNone)

	call := asyncCall("call_1", "thread-1", nil, `{"message":"take your time"}`)
	started, err := tool.Execute(t.Context(), call)
	require.NoError(t, err)
	ref := waitFor(t, call, started)

	text := awaited(t, tool, ref)
	require.Contains(t, text, "support did not finish its task within 400ms")
	require.Contains(t, text, "Thread ID: ", "the conversation can still be continued")
	require.NotContains(t, text, fake.server.URL)
	require.Eventually(t, func() bool { return len(fake.cancelledTasks()) == 1 }, 3*time.Second, 10*time.Millisecond)

	// The time is the task's, not the wait's: a wait run again has none left.
	require.Contains(t, awaited(t, tool, ref), "support did not finish its task within 400ms")
}

// A wait that is interrupted says so and stops nothing: whoever runs it may
// wait again, and the task is still wanted.
func TestAsyncRemoteAgentTool_InterruptedWaitLeavesTheTaskGoing(t *testing.T) {
	release := make(chan struct{})
	fake := newFakeRemote(t, fakeRemoteOptions{}, worksUntil(release, "Done: "))
	tool := agents.NewAsyncRemoteAgentTool("ask_support", "d", fake.agent(t, nil), "")

	call := asyncCall("call_1", "thread-1", nil, `{"message":"a long job"}`)
	started, err := tool.Execute(t.Context(), call)
	require.NoError(t, err)
	ref := waitFor(t, call, started)

	ctx, cancel := context.WithCancel(t.Context())
	interrupted := make(chan error, 1)
	go func() {
		_, err := tool.AwaitTask(ctx, ref, nil)
		interrupted <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	require.ErrorIs(t, <-interrupted, context.Canceled)
	require.Empty(t, fake.cancelledTasks())

	// Waited for again, the same task gives its answer.
	close(release)
	require.Equal(t, "Done: a long job", awaited(t, tool, waitFor(t, call, started)))
	require.Len(t, fake.messages(), 1)
}

func TestAsyncRemoteAgentTool_TaskTheRemoteAgentForgotIsReported(t *testing.T) {
	fake := newFakeRemote(t, fakeRemoteOptions{}, worksUntil(make(chan struct{}), ""))
	tool := agents.NewAsyncRemoteAgentTool("ask_support", "d", fake.agent(t, nil), "")

	call := asyncCall("call_1", "thread-1", nil, `{"message":"a job"}`)
	ref := agents.BackgroundTaskRef{TaskID: "wait-1", CallID: call.CallID, ToolName: call.Name, Principal: agents.Principal{Namespace: "acme"}, ThreadID: "thread-1",
		Payload: []byte(`{"task_id":"no-such-task"}`)}
	require.Contains(t, awaited(t, tool, ref), "support no longer has the task it was given")
}

// gatedLLM holds its first call until released, so a test can act while the
// agent is in the middle of a run.
type gatedLLM struct {
	*scriptedLLM
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func newGatedLLM(script ...*responses.Response) *gatedLLM {
	return &gatedLLM{scriptedLLM: &scriptedLLM{script: script}, entered: make(chan struct{}), release: make(chan struct{})}
}

func (g *gatedLLM) NewStreamingResponses(ctx context.Context, call *agents.ModelCall, in *responses.Request, cb func(chunk *responses.ResponseChunk)) (*responses.Response, error) {
	first := false
	g.once.Do(func() { first = true })
	if first {
		close(g.entered)
		select {
		case <-g.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return g.scriptedLLM.NewStreamingResponses(ctx, call, in, cb)
}

// servedAgent serves agent over A2A, as a host mounts it.
func servedAgent(t *testing.T, agent *agents.Agent, streaming bool, opts ...agents.A2AOption) string {
	t.Helper()
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	adapter := agent.A2A(&a2a.AgentCard{
		Name:                agent.Name,
		Capabilities:        a2a.AgentCapabilities{Streaming: streaming},
		SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface(server.URL+"/a2a", a2a.TransportProtocolJSONRPC)},
	}, opts...)
	mux.Handle("POST /a2a", adapter.InvokeHandler)
	mux.Handle("GET "+a2asrv.WellKnownAgentCardPath, adapter.AgentCardHandler)
	return server.URL
}

// An agent served by this SDK takes a message for a task under way into the
// run working on it, so an async call can steer the remote agent it started.
func TestAsyncRemoteAgentTool_SteersAnAgentServedByThisSDK(t *testing.T) {
	supportLLM := newGatedLLM(
		textResponse("Go to Settings, then Security."),
		textResponse("On mobile it is under Profile, then Security."),
	)
	support := agents.NewAgent(&agents.AgentOptions{Name: "support"}).WithLLM(supportLLM)
	remote, err := agents.NewRemoteAgent(agents.RemoteAgentOptions{Name: "support", URL: servedAgent(t, support, true), Timeout: 10 * time.Second})
	require.NoError(t, err)
	t.Cleanup(remote.Close)
	tool := agents.NewAsyncRemoteAgentTool("ask_support", "d", remote, agents.SubAgentContextModeNone)

	call := asyncCall("call_1", "thread-1", nil, `{"message":"How does a user reset their password?"}`)
	started, err := tool.Execute(t.Context(), call)
	require.NoError(t, err)
	require.Contains(t, resultText(t, started), "Started support")
	<-supportLLM.entered

	// The model continues the conversation by the thread ID it was given.
	_, threadID, found := stringsCutLast(resultText(t, started), "Thread ID: ")
	require.True(t, found)
	steered, err := tool.Execute(t.Context(), asyncCall("call_2", "thread-1", applyState(nil, started),
		`{"message":"They are on the mobile app.","thread_id":"`+threadID+`"}`))
	require.NoError(t, err)
	require.Contains(t, resultText(t, steered), "this message was added to it")
	require.Empty(t, steered.TaskID, "the wait already on the task covers the message")

	close(supportLLM.release)
	answer := awaited(t, tool, waitFor(t, call, started))
	require.Contains(t, answer, "On mobile it is under Profile, then Security.")

	// One task, one run: the message joined the run at its next step.
	require.Equal(t, 2, supportLLM.callCount())
	require.Contains(t, messagesText(supportLLM.request(1).Input.OfInputMessageList), "They are on the mobile app.")
	require.NotContains(t, messagesText(supportLLM.request(0).Input.OfInputMessageList), "They are on the mobile app.")
}

func stringsCutLast(s, sep string) (before, after string, found bool) {
	for i := len(s) - len(sep); i >= 0; i-- {
		if s[i:i+len(sep)] == sep {
			return s[:i], s[i+len(sep):], true
		}
	}
	return s, "", false
}

// A streamed message for a task under way is taken into its run, and the
// sender reads the task's events from there on.
func TestA2A_StreamedMessageForAWorkingTaskJoinsItsRun(t *testing.T) {
	llm := newGatedLLM(textResponse("First answer."), textResponse("Answer to both."))
	agent := agents.NewAgent(&agents.AgentOptions{Name: "support"}).WithLLM(llm)
	url := servedAgent(t, agent, true)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client, err := a2aclient.NewFromEndpoints(ctx, []*a2a.AgentInterface{a2a.NewAgentInterface(url+"/a2a", a2a.TransportProtocolJSONRPC)})
	require.NoError(t, err)

	result, err := client.SendMessage(ctx, &a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("first question")),
		Config:  &a2a.SendMessageConfig{ReturnImmediately: true},
	})
	require.NoError(t, err)
	task := result.(*a2a.Task)
	<-llm.entered

	// A message for another context's task is refused, and joins nothing.
	stray := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("not for this task"))
	stray.TaskID, stray.ContextID = task.ID, "another-context"
	_, err = client.SendMessage(ctx, &a2a.SendMessageRequest{Message: stray})
	require.ErrorIs(t, err, a2a.ErrInvalidParams)

	followUp := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("second question"))
	followUp.TaskID, followUp.ContextID = task.ID, task.ContextID
	var states []a2a.TaskState
	first := true
	for event, err := range client.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: followUp}) {
		require.NoError(t, err)
		require.Equal(t, task.ID, event.TaskInfo().TaskID, "the message made no task of its own")
		if first {
			first = false
			close(llm.release)
		}
		switch event := event.(type) {
		case *a2a.Task:
			states = append(states, event.Status.State)
		case *a2a.TaskStatusUpdateEvent:
			states = append(states, event.Status.State)
		}
	}
	require.NotEmpty(t, states)
	require.Equal(t, a2a.TaskStateCompleted, states[len(states)-1])

	finished, err := client.GetTask(ctx, &a2a.GetTaskRequest{ID: task.ID})
	require.NoError(t, err)
	require.Equal(t, a2a.TaskStateCompleted, finished.Status.State)
	require.Equal(t, 2, llm.callCount())
	history := messagesText(llm.request(1).Input.OfInputMessageList)
	require.Contains(t, history, "second question")
	require.NotContains(t, history, "not for this task")
}

// turnsAway is a host's interceptor that refuses messages saying a word.
type turnsAway struct {
	a2asrv.PassthroughCallInterceptor
	word string
}

func (i turnsAway) Before(ctx context.Context, _ *a2asrv.CallContext, request *a2asrv.Request) (context.Context, any, error) {
	if sent, ok := request.Payload.(*a2a.SendMessageRequest); ok && sent.Message != nil {
		for _, part := range sent.Message.Parts {
			if strings.Contains(part.Text(), i.word) {
				return ctx, nil, a2a.ErrUnauthorized
			}
		}
	}
	return ctx, nil, nil
}

// A message for a task under way passes what every message passes: one the
// host's interceptors turn away joins no run.
func TestA2A_MessageAnInterceptorTurnsAwayJoinsNoRun(t *testing.T) {
	llm := newGatedLLM(textResponse("First answer."), textResponse("Unexpected."))
	agent := agents.NewAgent(&agents.AgentOptions{Name: "support"}).WithLLM(llm)
	url := servedAgent(t, agent, true, agents.WithA2AHandlerOptions(a2asrv.WithCallInterceptors(turnsAway{word: "forbidden"})))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client, err := a2aclient.NewFromEndpoints(ctx, []*a2a.AgentInterface{a2a.NewAgentInterface(url+"/a2a", a2a.TransportProtocolJSONRPC)})
	require.NoError(t, err)

	result, err := client.SendMessage(ctx, &a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("first question")),
		Config:  &a2a.SendMessageConfig{ReturnImmediately: true},
	})
	require.NoError(t, err)
	task := result.(*a2a.Task)
	<-llm.entered

	for _, send := range []func(*a2a.Message) error{
		func(message *a2a.Message) error {
			_, err := client.SendMessage(ctx, &a2a.SendMessageRequest{Message: message})
			return err
		},
		func(message *a2a.Message) error {
			for _, err := range client.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: message}) {
				return err
			}
			return nil
		},
	} {
		followUp := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("a forbidden follow-up"))
		followUp.TaskID, followUp.ContextID = task.ID, task.ContextID
		require.ErrorIs(t, send(followUp), a2a.ErrUnauthorized)
	}

	close(llm.release)
	require.Eventually(t, func() bool {
		finished, err := client.GetTask(ctx, &a2a.GetTaskRequest{ID: task.ID})
		return err == nil && finished.Status.State == a2a.TaskStateCompleted
	}, 5*time.Second, 20*time.Millisecond)
	require.Equal(t, 1, llm.callCount(), "nothing was added to the run")
	require.NotContains(t, messagesText(llm.request(0).Input.OfInputMessageList), "forbidden")
}

// The async tool in an agent's loop: the run carries on without the remote
// agent's answer, which starts a run of its own when it comes.
func TestAsyncRemoteAgentTool_InAnAgentLoop(t *testing.T) {
	release := make(chan struct{})
	fake := newFakeRemote(t, fakeRemoteOptions{}, worksUntil(release, "Support says: "))
	mainLLM := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call-1", "ask_support", `{"message":"reset steps please"}`),
		textResponse("I have asked support and will let you know."),
		textResponse("Support has answered."),
	}}
	main := agents.NewAgent(&agents.AgentOptions{
		Name:  "main",
		Tools: []agents.Tool{agents.NewAsyncRemoteAgentTool("ask_support", "Ask the support agent about the product.", fake.agent(t, nil), "")},
	}).WithLLM(mainLLM)

	out := runAgent(t, main, &agents.AgentInput{Principal: agents.Principal{Namespace: "acme"}, ThreadID: "thread-async-remote", Message: userMessage("how do I reset my password?")})
	require.Contains(t, messagesText(out.Output), "I have asked support")
	require.Equal(t, 2, mainLLM.callCount(), "the run ended without the remote agent's answer")
	require.Contains(t, messagesText(mainLLM.request(1).Input.OfInputMessageList), "Started support")

	close(release)
	main.WaitForBackgroundTasks()
	require.Equal(t, 3, mainLLM.callCount(), "the answer started a run")
	delivered := messagesText(mainLLM.request(2).Input.OfInputMessageList)
	require.Contains(t, delivered, "Support says: reset steps please")
	require.Contains(t, delivered, "has finished")
}

// The wait's record of how it left the task reaches the run that takes its
// result up: the model's next call is the answer to what the task asked, and
// goes to that task.
func TestAsyncRemoteAgentTool_QuestionAndAnswerInAnAgentLoop(t *testing.T) {
	release := make(chan struct{})
	fake := newFakeRemote(t, fakeRemoteOptions{}, asksWhichAccount(release))
	mainLLM := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call-1", "ask_support", `{"message":"reset my password"}`),
		textResponse("I have asked support."),
		toolCallResponse("call-2", "ask_support", `{"message":"ops@acme.test"}`),
		textResponse("I have told support which account."),
		textResponse("Support has sent the link."),
	}}
	main := agents.NewAgent(&agents.AgentOptions{
		Name:  "main",
		Tools: []agents.Tool{agents.NewAsyncRemoteAgentTool("ask_support", "Ask the support agent about the product.", fake.agent(t, nil), "")},
	}).WithLLM(mainLLM)

	runAgent(t, main, &agents.AgentInput{Principal: agents.Principal{Namespace: "acme"}, ThreadID: "thread-async-question", Message: userMessage("reset my password please")})
	require.Equal(t, 2, mainLLM.callCount())

	close(release)
	// The question starts a run that answers it. What comes of the answer
	// starts another, or joins that one when it is still going.
	answered := func() int {
		for i := range mainLLM.callCount() {
			if strings.Contains(messagesText(mainLLM.request(i).Input.OfInputMessageList), "Reset link sent to ops@acme.test") {
				return i
			}
		}
		return -1
	}
	require.Eventually(t, func() bool {
		main.WaitForBackgroundTasks()
		return answered() >= 3
	}, 10*time.Second, 20*time.Millisecond, "the model was not told what came of its answer")

	require.Contains(t, messagesText(mainLLM.request(2).Input.OfInputMessageList), "Which account is it?")
	require.Contains(t, messagesText(mainLLM.request(3).Input.OfInputMessageList), "Started support", "the answer was sent, and its task waited for")
	received := fake.messages()
	require.Len(t, received, 2)
	require.True(t, received[1].continues, "the answer went to the task that asked")
}
