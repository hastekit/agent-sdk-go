package agents

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"sync"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// a2aRun is the run a task has going: the broker channel a message sent to
// the task meanwhile is queued on, for the run to take at its next step.
type a2aRun struct {
	adapter *A2A
	task    a2a.TaskID

	mu sync.Mutex
	// stream is empty once the run is over.
	stream string
	// stopped says the task was cancelled while the run was going.
	stopped bool
}

// steerable lets messages sent to task join the run on stream, until the
// run is released: when it is over.
//
// Queueing a message and releasing the run exclude each other, so a message is
// either refused, taken by the run, or among those release returns: none is
// told it was taken and then left behind.
func (a *A2A) steerable(task a2a.TaskID, stream string) *a2aRun {
	run := &a2aRun{adapter: a, task: task, stream: stream}
	a.runs.Store(task, run)
	return run
}

// release ends the run's taking of messages, and returns those it left on its
// queue: once, and nothing after.
func (r *a2aRun) release() []history.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stream == "" {
		return nil
	}
	stream := r.stream
	r.stream = ""
	r.adapter.runs.CompareAndDelete(r.task, r)
	broker := r.adapter.agent.streamBroker
	if broker == nil {
		return nil
	}
	// The run's context may be what ended it; its queue is read all the same.
	left, err := broker.DrainMessages(context.Background(), stream)
	if err != nil {
		slog.Error("A2A run's queue was not read at its end", "agent", r.adapter.agent.Name, "task_id", r.task, "error", err)
	}
	return left
}

// stop marks the run's task as cancelled, and returns the channel the run is
// on, if it is going still.
func (r *a2aRun) stop() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	return r.stream
}

func (r *a2aRun) wasStopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopped
}

// followUp is the task's next run: one that takes as its turn the messages an
// earlier run left behind, on a channel of its own.
func (a *A2A) followUp(input *AgentInput, task a2a.TaskID, pending []history.Message) *AgentInput {
	var turn []responses.InputMessageUnion
	for _, message := range pending {
		turn = append(turn, message.Messages...)
	}
	next := *input
	next.Message = messages.NewWithID(pending[0].ID, "a2a", turn)
	next.StreamID = StreamIDForTask(input.Principal.Namespace, input.ThreadID, string(task)+"\x00"+next.Message.ID)
	return &next
}

// hold keeps messages a task took but no run of it read, for a task that has
// stopped to ask for something: they were not written as its answer, so they
// wait for the answer and are read along with it.
func (a *A2A) hold(task a2a.TaskID, pending []history.Message) {
	if earlier, ok := a.held.Load(task); ok {
		pending = append(earlier.([]history.Message), pending...)
	}
	a.held.Store(task, pending)
}

// withHeld is input with the messages held for its task ahead of its own, in
// the order they came.
func (a *A2A) withHeld(input *AgentInput, task a2a.TaskID) {
	held, ok := a.held.LoadAndDelete(task)
	if !ok {
		return
	}
	var turn []responses.InputMessageUnion
	for _, message := range held.([]history.Message) {
		turn = append(turn, message.Messages...)
	}
	input.Message.Messages = append(turn, input.Message.Messages...)
}

// steer queues a message sent to a task on the run the task has going, and
// reports whether it did, with the task as it stood. A message for a task with
// no run going here is left for the handler: it starts the task's next
// execution, or is refused.
//
// handler's own GetTask runs first, so whoever may not read the task cannot
// write to its run.
func (a *A2A) steer(ctx context.Context, handler a2asrv.RequestHandler, request *a2a.SendMessageRequest) (*a2a.Task, bool, error) {
	if request == nil || request.Message == nil || request.Message.TaskID == "" {
		return nil, false, nil
	}
	message := request.Message
	found, ok := a.runs.Load(message.TaskID)
	if !ok {
		return nil, false, nil
	}
	run := found.(*a2aRun)

	task, err := handler.GetTask(ctx, &a2a.GetTaskRequest{ID: message.TaskID})
	if err != nil {
		return nil, false, err
	}
	if message.ID == "" {
		return nil, false, fmt.Errorf("message ID is required: %w", a2a.ErrInvalidParams)
	}
	if message.ContextID != "" && message.ContextID != task.ContextID {
		return nil, false, fmt.Errorf("the message names another context than its task's: %w", a2a.ErrInvalidParams)
	}
	input, err := a2aUserInput(message)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %v", a2a.ErrInvalidParams, err)
	}

	run.mu.Lock()
	defer run.mu.Unlock()
	if run.stream == "" {
		// The run ended meanwhile.
		return nil, false, nil
	}
	if err := a.agent.streamBroker.EnqueueMessage(ctx, run.stream, messages.NewWithID(message.ID, "a2a", input)); err != nil {
		return nil, false, fmt.Errorf("the message was not delivered to its task: %w", err)
	}
	return task, true, nil
}

// a2aSteering takes a message sent to a task whose run is still going into
// that run, as a user's message joins a busy conversation: the run takes it
// at its next step, and the task's answer covers it. The A2A SDK's handler
// would refuse it, a task having one execution at a time.
//
// It stands where that handler does, behind the interceptors and checks every
// message passes: a message they would turn away joins nothing.
//
// The sender is answered with the task as it stands, still working, however
// it asked: a call that would have waited for the task's end waits for it as
// for any task it was handed back unfinished. A streamed call is subscribed
// to the task instead, and reads what it does from there on.
//
// It reaches runs started in this process only. With the A2A SDK's cluster
// mode a task may be running in another, and a message for it is then
// answered as the handler answers it.
type a2aSteering struct {
	a2asrv.RequestHandler
	adapter *A2A
	// streams says the handler serves streams: one that does not is left to
	// refuse a streamed message itself.
	streams bool
}

// newA2ASteering wraps handler, the one requests end at.
func newA2ASteering(handler a2asrv.RequestHandler, adapter *A2A) a2aSteering {
	streams := true
	// A handler that serves no streams says so before it looks at the
	// request.
	for _, err := range handler.SubscribeToTask(context.Background(), nil) {
		streams = !errors.Is(err, a2a.ErrUnsupportedOperation)
		break
	}
	return a2aSteering{RequestHandler: handler, adapter: adapter, streams: streams}
}

func (h a2aSteering) SendMessage(ctx context.Context, request *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
	task, steered, err := h.adapter.steer(ctx, h.RequestHandler, request)
	if err != nil {
		return nil, err
	}
	if !steered {
		return h.RequestHandler.SendMessage(ctx, request)
	}
	// The message is the task's now, whatever becomes of this answer.
	if now, err := h.RequestHandler.GetTask(ctx, &a2a.GetTaskRequest{ID: request.Message.TaskID}); err == nil {
		return now, nil
	}
	return task, nil
}

func (h a2aSteering) SendStreamingMessage(ctx context.Context, request *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
	if !h.streams {
		return h.RequestHandler.SendStreamingMessage(ctx, request)
	}
	return func(yield func(a2a.Event, error) bool) {
		task, steered, err := h.adapter.steer(ctx, h.RequestHandler, request)
		if err != nil {
			yield(nil, err)
			return
		}
		if !steered {
			h.RequestHandler.SendStreamingMessage(ctx, request)(yield)
			return
		}
		subscribed := false
		for event, err := range h.RequestHandler.SubscribeToTask(ctx, &a2a.SubscribeToTaskRequest{ID: request.Message.TaskID}) {
			if err != nil && !subscribed {
				// The task ended before it could be subscribed to: it is
				// answered with as it stands.
				break
			}
			subscribed = true
			if !yield(event, err) {
				return
			}
		}
		if !subscribed {
			if now, err := h.RequestHandler.GetTask(ctx, &a2a.GetTaskRequest{ID: request.Message.TaskID}); err == nil {
				task = now
			}
			yield(task, nil)
		}
	}
}
