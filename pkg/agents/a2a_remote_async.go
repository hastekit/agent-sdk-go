package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"go.opentelemetry.io/otel/attribute"
)

// AsyncRemoteAgentTool is a RemoteAgentTool whose calls do not wait for the
// remote agent, as AsyncAgentTool is for an agent in this process: the tool
// answers at once, the remote agent works on its task in the background, and
// its answer is delivered to the calling thread when the task is done — into
// the run still going, or as a new run.
//
// A call made while the remote agent is still working on the conversation's
// task is steered into that task: the message is sent to the task itself, and
// the task's answer covers it. That takes a remote agent that accepts a
// message for a task under way, as an agent served by this SDK does (see
// A2A). One that refuses leaves the task as it was, and the model is told the
// message was not taken.
//
// A task that stops to ask for something ends the wait: the question is
// delivered as the task's answer would be, and the next call answers it. So
// does one that waits for an authorization only the remote side can give; the
// next call reports where it stands, and waits for it again if it has gone
// back to work.
//
// The message is sent by the call and never again: what waits in the
// background only asks the remote agent how its task is going, so a runtime
// may repeat the wait without the remote agent hearing anything twice.
//
// A wait records how it ended in the run's state as its result is taken up
// (BackgroundResult.ToolStateUpdates), which is how the next call tells a task
// still being waited for from one whose answer came, and from one the wait
// had to give up: that one it looks in on, and waits for again.
type AsyncRemoteAgentTool struct {
	*RemoteAgentTool
}

var (
	_ BackgroundTool = (*AsyncRemoteAgentTool)(nil)
	_ SubAgentTool   = (*AsyncRemoteAgentTool)(nil)
)

// NewAsyncRemoteAgentTool hands the model's message to remote and returns at
// once; the remote agent's answer is delivered to the calling thread when its
// task is done, within the remote agent's TaskTimeout. The arguments are
// NewRemoteAgentTool's.
//
// The remote agent has to answer a message with a task and return it without
// waiting for it to finish (A2A's returnImmediately, or blocking: false in
// 0.3). One that answers with a message, or with a task already finished, is
// answered from as NewRemoteAgentTool's would be, the call having waited for
// it.
func NewAsyncRemoteAgentTool(name string, description string, remote *RemoteAgent, contextMode SubAgentContextMode, opts ...RemoteAgentToolOption) *AsyncRemoteAgentTool {
	return &AsyncRemoteAgentTool{RemoteAgentTool: NewRemoteAgentTool(name, description, remote, contextMode, opts...)}
}

// remoteBegun is how an async call left the remote agent's work.
type remoteBegun int

const (
	// remoteSettled: there is nothing to wait for, and the outcome is the
	// call's result.
	remoteSettled remoteBegun = iota
	// remoteStarted: a task is under way, to be waited for in the background.
	remoteStarted
	// remoteSteered: the message joined a task already under way, which an
	// earlier call is waiting for.
	remoteSteered
	// remoteBusy: a task is under way and the remote agent did not take the
	// message for it.
	remoteBusy
	// remoteHeld: the task has just stopped to wait on this side, which the
	// wait going for it is about to report. The message was written before
	// that, for a task at work, and was not sent.
	remoteHeld
)

// How a wait left its task, as kept under remoteConversation.waitKey with the
// task's ID (see remoteWaitEnd).
const (
	// remoteWaitDone: nothing more comes of the task, and the model was told.
	remoteWaitDone = "done"
	// remoteWaitInput: the task asked for something, which was delivered.
	remoteWaitInput = "input"
	// remoteWaitAuth: the task waits for an authorization, which was reported.
	remoteWaitAuth = "auth"
	// remoteWaitLeft: the wait gave the task up; it may be working still.
	remoteWaitLeft = "left"
)

// remoteWaitKey is the run-state key a remote agent's waits write to, for the
// conversation the model holds threadID for, if it holds one.
func remoteWaitKey(name, threadID string) string {
	key := "remote_agent_wait/" + name
	if threadID != "" {
		key += "/" + threadID
	}
	return key
}

// remoteWaitEnd is what a wait keeps of how it left a task.
func remoteWaitEnd(kind string, task a2a.TaskID) string {
	return kind + ":" + string(task)
}

// after is the open task as the wait for it left it. A task left working in
// the background stays so while its wait has recorded no end: the wait is
// going still, or its result is on its way.
func (o remoteOpenTask) after(waited string) remoteOpenTask {
	kind, id, _ := strings.Cut(waited, ":")
	if !o.background || id != string(o.id) {
		return o
	}
	switch kind {
	case remoteWaitDone:
		return remoteOpenTask{}
	case remoteWaitInput:
		return remoteOpenTask{id: o.id}
	case remoteWaitAuth:
		return remoteOpenTask{id: o.id, auth: true}
	}
	return remoteOpenTask{id: o.id, unwatched: true}
}

// kept are the run-state changes of an async call that answered in outcome's
// context and left open unfinished. What an earlier wait recorded is dropped:
// the call has acted on it.
func (c remoteConversation) kept(outcome remoteOutcome, open remoteOpenTask) map[string]string {
	updates := c.leaving(outcome, open)
	if c.waited != "" {
		if updates == nil {
			updates = map[string]string{}
		}
		updates[c.waitKey] = ""
	}
	return updates
}

// remoteTaskPayload travels from an async call to AwaitTask, which under a
// durable runtime runs in another process.
type remoteTaskPayload struct {
	TaskID a2a.TaskID `json:"task_id"`
	// ThreadID is the handle the model holds for the conversation, if any.
	ThreadID string `json:"thread_id,omitempty"`
	// Until is when the task runs out of time. It is the call's to say, so
	// that a wait run again does not start the time over.
	Until time.Time `json:"until,omitzero"`
	// Asked marks the question the call that started this wait answered (see
	// statusMark). The task shows it until the remote agent takes the answer
	// up, and it is not the task asking again.
	Asked string `json:"asked,omitempty"`
}

// Execute sends the model's message to the remote agent and answers without
// waiting for the task it starts: the response names a background task, which
// AwaitTask waits for.
//
// It answers with the remote agent's reply instead when that is all there is
// to wait for, and with a note when the message went to a task already under
// way. Errors are RemoteAgentTool.Execute's.
func (t *AsyncRemoteAgentTool) Execute(ctx context.Context, params *ToolCall) (*ToolCallResponse, error) {
	args, err := remoteAgentArguments(params)
	if err != nil {
		return nil, err
	}
	conv := t.conversation(params, args)
	// The conversation as the last wait left it, which the state the calls
	// keep does not say.
	at := conv
	at.open = conv.open.after(conv.waited)

	ctx, span := t.startSpan(ctx, conv)
	defer span.End()

	started := time.Now()
	outcome, begun, asked, err := t.remote.begin(ctx, params, at, args.Message)
	if err != nil {
		return nil, t.failed(ctx, span, outcome, started, err)
	}
	span.SetAttributes(attribute.String("a2a.task.state", string(outcome.state)))

	name := t.remote.Name()
	switch begun {
	case remoteSteered, remoteBusy, remoteHeld:
		// The task is as it was, and so is the wait going for it.
		text := name + " is still working on its current task, so this message was added to it; the answer to that task will arrive on its own and cover it."
		switch begun {
		case remoteBusy:
			text = name + " is still working on its current task and did not take this message. The answer to that task will arrive on its own; send this again after it, if it still matters."
		case remoteHeld:
			text = name + " has just stopped its current task to wait for something from this side, and what it needs is about to arrive on its own. This message was not sent: call this tool again once that has arrived."
		}
		response := ToolCallResult(params, withRemoteThreadID(text, conv))
		response.ToolStateUpdates = conv.leaving(outcome, conv.open)
		return response, nil

	case remoteStarted:
		payload, err := json.Marshal(remoteTaskPayload{
			TaskID:   outcome.taskID,
			ThreadID: conv.threadID,
			Until:    started.Add(t.remote.opts.TaskTimeout),
			Asked:    asked,
		})
		if err != nil {
			return nil, err
		}
		text := "Started " + name + ". It is working in the background; its answer will arrive on its own when it is done, so carry on rather than waiting."
		if outcome.earlier {
			text = t.unsent(outcome) + "\n\n" +
				name + " is working on that task, in the background; its answer will arrive on its own when it is done, so carry on rather than waiting."
		}
		response := ToolCallResult(params, withRemoteThreadID(text, conv))
		response.ToolStateUpdates = conv.kept(outcome, remoteOpenTask{id: outcome.taskID, background: true})
		// The wait is this call's, not the remote task's: a task that stops
		// for an answer is waited for again by the call that gives it.
		response.TaskID = callDerivedID(params)
		response.TaskPayload = payload
		return response, nil
	}

	response := ToolCallResult(params, t.result(outcome, conv))
	response.ToolStateUpdates = conv.kept(outcome, openAfter(outcome))
	return response, nil
}

// AwaitTask waits for the task an async call left the remote agent working
// on, and reports what it came to: its answer, a question, a failure.
//
// It returns an error only when the wait itself was interrupted, which leaves
// whoever runs it free to wait again. Everything the wait can conclude is a
// result, the remote agent's being out of reach or out of time included: a
// durable runtime would repeat a wait that failed, and those would only fail
// the same way.
func (t *AsyncRemoteAgentTool) AwaitTask(ctx context.Context, task BackgroundTaskRef, progress ProgressReporter) (BackgroundResult, error) {
	name := t.remote.Name()
	var payload remoteTaskPayload
	if err := json.Unmarshal(task.Payload, &payload); err != nil || payload.TaskID == "" {
		slog.ErrorContext(ctx, "remote agent task cannot be waited for: its payload is unreadable",
			slog.String("remote_agent", name), slog.String("task_id", task.TaskID), slog.Any("error", err))
		return BackgroundResult{Output: BackgroundText(name + "'s task could not be followed, so its answer is lost.")}, nil
	}
	conv := remoteConversation{threadID: payload.ThreadID}
	call := &ToolCall{
		FunctionCallMessage: &responses.FunctionCallMessage{ID: task.CallID, CallID: task.CallID, Name: task.ToolName},
		AgentName:           task.AgentName,
		Namespace:           task.Namespace,
		ThreadID:            task.ThreadID,
		GroupID:             task.GroupID,
		ConversationID:      task.ConversationID,
		StreamID:            task.TaskStreamID,
		ForwardedProps:      task.ForwardedProps,
		Context:             task.Context,
		Principal:           task.Principal,
		AppState:            task.AppState,
		Progress:            progress,
	}

	// How the wait leaves the task, for the next call to read: the wait is
	// not in the run and can keep nothing itself.
	left := func(kind string) map[string]string {
		return map[string]string{remoteWaitKey(name, payload.ThreadID): remoteWaitEnd(kind, payload.TaskID)}
	}

	started := time.Now()
	outcome, err := t.remote.await(ctx, call, payload)
	if err == nil {
		kind := remoteWaitDone
		switch outcome.state {
		case a2a.TaskStateInputRequired:
			kind = remoteWaitInput
		case a2a.TaskStateAuthRequired:
			kind = remoteWaitAuth
		}
		return BackgroundResult{Output: BackgroundText(t.result(outcome, conv)), ToolStateUpdates: left(kind)}, nil
	}
	if ctx.Err() != nil {
		return BackgroundResult{}, ctx.Err()
	}
	slog.WarnContext(ctx, "remote agent task was not waited to its end",
		slog.String("remote_agent", name),
		slog.String("address", t.remote.origin),
		slog.String("task_id", string(payload.TaskID)),
		slog.Duration("after", time.Since(started)),
		slog.String("error", clipRemoteText(err.Error(), remoteAgentErrorLimit)))
	// The task is lost or stopped, which is the end of it; or it is out of
	// reach, and may be going still.
	text, kind := name+" could not be reached for its answer. Its task may still be going: call this tool again to find out.", remoteWaitLeft
	var reported remoteAgentError
	if errors.As(err, &reported) {
		text, kind = string(reported), remoteWaitDone
	}
	return BackgroundResult{Output: BackgroundText(withRemoteThreadID(text, conv)), ToolStateUpdates: left(kind)}, nil
}

// withRemoteThreadID adds the thread ID the model continues conv by, when it
// holds one.
func withRemoteThreadID(text string, conv remoteConversation) string {
	if conv.threadID == "" {
		return text
	}
	return text + "\n---\nThread ID: " + conv.threadID
}

// begin sends message to the remote agent in conv without waiting for the
// task it starts, within the agent's Timeout. The outcome is the task as the
// remote agent left it when it answered; asked marks the question the message
// answered, if the task still shows it (see remoteTaskPayload.Asked).
func (r *RemoteAgent) begin(parent context.Context, call *ToolCall, conv remoteConversation, message string) (outcome remoteOutcome, begun remoteBegun, asked string, err error) {
	ctx, cancel, conn, err := r.reach(parent, call, r.opts.Timeout, "Asking "+r.opts.Name)
	defer cancel()
	if err != nil {
		return remoteOutcome{}, remoteSettled, "", r.timedOut(parent, ctx, err)
	}

	exchange := &remoteExchange{remote: r, conn: conn, call: call}
	outcome, begun, asked, err = exchange.begin(ctx, conv, message)
	if len(outcome.taskID) > remoteAgentIDLimit || len(outcome.contextID) > remoteAgentIDLimit {
		return remoteOutcome{}, remoteSettled, "", errors.New("the reply names its task or context by an ID too long to keep")
	}
	if err == nil {
		return outcome, begun, asked, nil
	}
	// Nothing is cancelled: a call that got no reply knows no task it
	// started, and a task it went to continue is an earlier call's.
	var remote *a2a.Error
	if ctx.Err() == nil && !errors.As(err, &remote) && !isA2AError(err) {
		// Not an answer of the remote agent's: it may have moved.
		r.forget(conn.client)
	}
	return outcome, remoteSettled, "", r.timedOut(parent, ctx, err)
}

// begin takes the exchange as far as a reply: a task under way, to be waited
// for or already waited for, or an outcome there is nothing to wait for.
func (e *remoteExchange) begin(ctx context.Context, conv remoteConversation, message string) (outcome remoteOutcome, begun remoteBegun, asked string, err error) {
	open := conv.open
	if open.id != "" {
		// Where the task stands is not known here: one waiting for an
		// authorization may have been given it, and one left working may have
		// stopped since.
		task, err := e.conn.client.GetTask(ctx, &a2a.GetTaskRequest{ID: open.id})
		switch {
		case errors.Is(err, a2a.ErrTaskNotFound), errors.Is(err, a2a.ErrMethodNotFound), errors.Is(err, a2a.ErrUnsupportedOperation):
			// The remote agent no longer knows the task, or cannot be asked
			// about one: start afresh.
			open = remoteOpenTask{}
		case err != nil:
			// The task may be there still: it stays open for the next call.
			return remoteOutcome{earlier: open.auth || open.unwatched, left: open.unwatched}, remoteSettled, "", err
		default:
			standing := taskOutcome(task)
			// unsent reports where the task stands and sends it nothing: the
			// message was written for a task that is not as the model thinks.
			unsent := func(left bool) (remoteOutcome, remoteBegun, string, error) {
				standing.earlier, standing.left = true, left
				return standing, begunAs(standing), "", nil
			}
			switch {
			case open.background && standing.state.Terminal():
				// Over, and the wait going for it delivers its answer: the
				// message starts another task in the conversation.
				open = remoteOpenTask{}
			case open.background && waitsOnCaller(standing.state):
				// Stopped since the model last heard of it, to ask something
				// the message cannot be the answer to.
				return standing, remoteHeld, "", nil
			case open.background:
				outcome, begun, err := e.steer(ctx, conv, open.id, message)
				return outcome, begun, "", err
			case open.auth || open.unwatched || standing.state == a2a.TaskStateAuthRequired:
				// The message cannot give an authorization, and was written
				// for nothing the task has come to since: where the task
				// stands is reported, its answer if it has one, and it is
				// waited for if it is at work.
				return unsent(open.unwatched)
			case standing.state == a2a.TaskStateInputRequired:
				// The message is the answer the task asked for.
				if len(standing.mark) <= remoteAgentIDLimit {
					asked = standing.mark
				}
			case standing.state.Terminal():
				// Over without the answer it asked for: the message starts
				// another task in the conversation.
				open = remoteOpenTask{}
			default:
				// At work again without the answer it asked for, and nobody
				// waiting for it.
				return unsent(true)
			}
		}
	}

	outcome, err = e.post(ctx, conv.contextID, open.id, message)
	if err != nil && open.id != "" && ctx.Err() == nil &&
		(errors.Is(err, a2a.ErrInvalidParams) || errors.Is(err, a2a.ErrTaskNotFound) || errors.Is(err, a2a.ErrUnsupportedOperation)) {
		// The task the message was to continue is over or gone. The
		// conversation is not: the message starts a new task in it.
		open = remoteOpenTask{}
		outcome, err = e.post(ctx, conv.contextID, "", message)
	}
	if err != nil {
		return outcome, remoteSettled, "", err
	}
	if open.id != "" && outcome.taskID == open.id && outcome.state == a2a.TaskStateInputRequired && asked != "" && outcome.mark == asked {
		// The remote agent answered before its task took the message up: the
		// question the task shows is the one the message answers. The task is
		// waited for, past that question.
		outcome.state = a2a.TaskStateWorking
		return outcome, remoteStarted, asked, nil
	}
	return outcome, begunAs(outcome), "", nil
}

// steer sends message to a task the remote agent is working on, for it to
// take into that work.
func (e *remoteExchange) steer(ctx context.Context, conv remoteConversation, taskID a2a.TaskID, message string) (remoteOutcome, remoteBegun, error) {
	working := remoteOutcome{state: a2a.TaskStateWorking, taskID: taskID, contextID: conv.contextID}
	outcome, err := e.post(ctx, conv.contextID, taskID, message)
	switch {
	case err == nil && outcome.taskID == taskID:
		// Taken by the task, wherever the task has come to since: the wait
		// already on it delivers what it says.
		return working, remoteSteered, nil
	case err == nil:
		// The remote agent answered with a message, or made another task of
		// it.
		return outcome, begunAs(outcome), nil
	case ctx.Err() != nil:
		return working, remoteSettled, err
	}
	var remote *a2a.Error
	if !errors.As(err, &remote) && !isA2AError(err) {
		// No answer at all, so no telling whether the task has the message:
		// the call failed, and the model is not told the message was refused.
		return working, remoteSettled, err
	}

	// Refused. Either the remote agent takes no message for a task under way,
	// or the task ended as the message was sent.
	slog.DebugContext(ctx, "remote agent did not take a message for its task",
		slog.String("remote_agent", e.remote.opts.Name), slog.String("task_id", string(taskID)), slog.Any("error", err))
	task, lookErr := e.conn.client.GetTask(ctx, &a2a.GetTaskRequest{ID: taskID})
	if lookErr != nil {
		return working, remoteSettled, err
	}
	if !task.Status.State.Terminal() {
		return working, remoteBusy, nil
	}
	outcome, err = e.post(ctx, conv.contextID, "", message)
	if err != nil {
		return outcome, remoteSettled, err
	}
	return outcome, begunAs(outcome), nil
}

// post sends message for the remote agent to answer without waiting for the
// task to finish.
func (e *remoteExchange) post(ctx context.Context, contextID string, taskID a2a.TaskID, text string) (remoteOutcome, error) {
	message := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(text))
	message.ContextID, message.TaskID = contextID, taskID
	return e.sendOnce(ctx, &a2a.SendMessageRequest{
		Message: message,
		Config:  &a2a.SendMessageConfig{ReturnImmediately: true},
	})
}

// begunAs is how a reply leaves a call: with a task to wait for, or with
// nothing more to come.
func begunAs(outcome remoteOutcome) remoteBegun {
	if outcome.taskID != "" && !outcome.state.Terminal() && !waitsOnCaller(outcome.state) {
		return remoteStarted
	}
	return remoteSettled
}

// remoteAgentUnreachableFor is how long a wait keeps asking a remote agent
// that does not answer before it gives the task up as out of reach.
var remoteAgentUnreachableFor = 2 * time.Minute

// await waits for a task to finish or to wait on the caller, asking the
// remote agent for it now and then, until the task's time is up. It sends the
// remote agent nothing else, so it can be run again.
//
// A remote agent that cannot be reached, or stops answering, is tried again
// for as long as remoteAgentUnreachableFor: a task worth an hour's wait is not
// given up for a restart. A task that runs out of time is cancelled.
func (r *RemoteAgent) await(parent context.Context, call *ToolCall, payload remoteTaskPayload) (remoteOutcome, error) {
	name := r.opts.Name
	outcome := remoteOutcome{state: a2a.TaskStateWorking, taskID: payload.TaskID}
	left := r.opts.TaskTimeout
	if !payload.Until.IsZero() {
		left = max(time.Until(payload.Until), 0)
	}
	ctx, cancel := context.WithTimeout(parent, left)
	defer cancel()

	interval := remoteAgentPollStart
	// pause waits out the time between two tries.
	pause := func() {
		select {
		case <-ctx.Done():
		case <-time.After(interval):
		}
		interval = min(interval*2, remoteAgentPollMax)
	}
	var (
		conn             remoteAgentConn
		reached          bool
		said             string
		unreachableSince time.Time
	)
	// unreachable reports whether the remote agent has been out of reach for
	// too long to go on.
	unreachable := func() bool {
		if unreachableSince.IsZero() {
			unreachableSince = time.Now()
		}
		return time.Since(unreachableSince) > remoteAgentUnreachableFor
	}
	for ctx.Err() == nil {
		if !reached {
			// The context it gives is the wait's own, with what each request
			// is to carry.
			reaching, release, found, err := r.reach(ctx, call, left, "")
			if err != nil {
				release()
				if ctx.Err() == nil && unreachable() {
					return outcome, err
				}
				pause()
				continue
			}
			defer release()
			ctx, conn, reached = reaching, found, true
		}
		task, err := conn.client.GetTask(ctx, &a2a.GetTaskRequest{ID: payload.TaskID})
		switch {
		case err == nil:
			unreachableSince = time.Time{}
			outcome = taskOutcome(task)
			answered := outcome.state == a2a.TaskStateInputRequired && payload.Asked != "" && outcome.mark == payload.Asked
			if outcome.state.Terminal() || (waitsOnCaller(outcome.state) && !answered) {
				return outcome, nil
			}
			if status := strings.TrimSpace(statusText(task.Status)); status != "" && status != said {
				said = status
				call.ReportProgress(ctx, ToolProgress{Message: clipRemoteProgress(status)})
			}
		case ctx.Err() != nil:
		case errors.Is(err, a2a.ErrTaskNotFound), errors.Is(err, a2a.ErrMethodNotFound), errors.Is(err, a2a.ErrUnsupportedOperation):
			return outcome, fmt.Errorf("%w: %w", remoteAgentError(name+" no longer has the task it was given, so its answer is lost."), err)
		case unreachable():
			var remote *a2a.Error
			if !errors.As(err, &remote) && !isA2AError(err) {
				r.forget(conn.client)
			}
			return outcome, err
		}
		pause()
	}
	if parent.Err() != nil {
		return outcome, parent.Err()
	}

	// Out of time, and nobody is waiting for the task any more: tell the
	// remote agent, on a context of its own, since this one is over.
	if reached {
		stop, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), remoteAgentCancelTimeout)
		defer cancelStop()
		if _, cancelErr := conn.client.CancelTask(stop, &a2a.CancelTaskRequest{ID: payload.TaskID}); cancelErr != nil {
			slog.WarnContext(stop, "remote agent task was not cancelled",
				slog.String("remote_agent", name), slog.String("task_id", string(payload.TaskID)), slog.Any("error", cancelErr))
		}
	}
	return outcome, fmt.Errorf("%w: %w", remoteAgentError(fmt.Sprintf("%s did not finish its task within %s, so the task was stopped.", name, r.opts.TaskTimeout)), ctx.Err())
}
