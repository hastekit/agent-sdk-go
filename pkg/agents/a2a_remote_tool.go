package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/bytedance/sonic"
	"github.com/google/uuid"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/genai"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// RemoteAgentTool lets a model hand a message to an agent that runs somewhere
// else, over the A2A protocol, as AgentTool does for an agent in this process:
// the remote agent's answer is the tool's result. The remote agent sees the
// message and nothing else of the run (see RemoteAgentOptions.Headers for what
// a host may add).
//
// The conversation with the remote agent is kept by its A2A context: in
// SubAgentContextModeIsolated, the default, each calling thread has one, which
// every call continues; in SubAgentContextModeNone the model is told each
// conversation's thread ID and passes it back to continue one, or none to
// start afresh.
//
// A remote agent that stops to ask for something does not stop the caller: the
// question is the tool's result, and the next call in the conversation answers
// it. One that waits for an authorization only its own side can give says so
// as its result, and the next call reports where its task stands.
type RemoteAgentTool struct {
	*BaseTool
	remote      *RemoteAgent
	contextMode SubAgentContextMode
}

// RemoteAgentToolOption shapes a RemoteAgentTool.
type RemoteAgentToolOption func(*RemoteAgentTool)

// RemoteAgentTopLevelOnly offers the tool only in runs that are not
// themselves a sub-agent's (see BaseTool.TopLevelOnly).
func RemoteAgentTopLevelOnly(t *RemoteAgentTool) { t.TopLevelOnly = true }

// RemoteAgentRequiresApproval makes each call wait for the user's approval
// before anything is sent to the remote agent.
func RemoteAgentRequiresApproval(t *RemoteAgentTool) { t.RequiresApproval = true }

var _ SubAgentTool = (*RemoteAgentTool)(nil)

// SubAgent marks the tool as a sub-agent's, so durable runtimes run its calls
// in steps fit for an agent's run: long, heartbeating, and not retried, since
// a retry would send the remote agent the message twice.
func (t *RemoteAgentTool) SubAgent() {}

// NewRemoteAgentTool hands the model's message to remote and waits for its
// answer. name is what the model calls the tool, and description tells it what
// the remote agent is for; the remote agent's card is not used for either,
// since the remote side writes it. An empty contextMode is
// SubAgentContextModeIsolated.
func NewRemoteAgentTool(name string, description string, remote *RemoteAgent, contextMode SubAgentContextMode, opts ...RemoteAgentToolOption) *RemoteAgentTool {
	if contextMode == "" {
		contextMode = SubAgentContextModeIsolated
	}
	properties := map[string]any{
		"message": map[string]any{
			"type":        "string",
			"description": "Message for the agent. It does not see this conversation, so say everything it needs.",
		},
	}
	if contextMode == SubAgentContextModeNone {
		properties["thread_id"] = map[string]any{
			"type":        "string",
			"description": "Thread ID for the agent conversation. Leave empty to start a new conversation.",
		}
	}
	t := &RemoteAgentTool{
		remote:      remote,
		contextMode: contextMode,
		BaseTool: &BaseTool{
			ToolUnion: responses.ToolUnion{OfFunction: &responses.FunctionTool{
				Name:        name,
				Description: utils.Ptr(description),
				Parameters: map[string]any{
					"type":                 "object",
					"required":             []string{"message"},
					"properties":           properties,
					"additionalProperties": false,
				},
			}},
			// The remote agent is someone else's: what it does with a message
			// is not known here.
			Annotations: &ToolAnnotations{OpenWorldHint: utils.Ptr(true)},
			Meta:        map[string]any{RemoteAgentMetaKey: remote.Name()},
		},
	}
	for _, opt := range opts {
		opt(t)
	}
	return t
}

// RemoteAgentMetaKey is the BaseTool.Meta key under which a RemoteAgentTool
// names its remote agent, for tool-call middlewares that treat calls leaving
// the process differently.
const RemoteAgentMetaKey = "remote_agent"

// remoteAgentThreadIDLimit bounds a thread ID the model passes back.
const remoteAgentThreadIDLimit = 128

// Execute sends the model's message to the remote agent and answers with what
// it said.
//
// What the remote agent says is the result whatever state its task ends in: an
// answer, a question, a refusal, a failure. An error is returned only when
// there is nothing of the remote agent's to report: it could not be reached,
// refused the request, or did not answer in time. The error names the agent
// and never its address or what it replied, since the model reads it.
func (t *RemoteAgentTool) Execute(ctx context.Context, params *ToolCall) (*ToolCallResponse, error) {
	args, err := remoteAgentArguments(params)
	if err != nil {
		return nil, err
	}
	conv := t.conversation(params, args)
	if conv.open.background {
		// A task an async tool for the same remote agent left working is
		// that tool's to follow: this call starts its own.
		conv.open = remoteOpenTask{}
	}

	ctx, span := t.startSpan(ctx, conv)
	defer span.End()

	started := time.Now()
	outcome, err := t.remote.ask(ctx, params, conv, args.Message)
	if err != nil {
		return nil, t.failed(ctx, span, outcome, started, err)
	}
	span.SetAttributes(attribute.String("a2a.task.state", string(outcome.state)))

	response := ToolCallResult(params, t.result(outcome, conv))
	response.ToolStateUpdates = conv.updates(outcome)
	return response, nil
}

// remoteAgentArguments reads the model's arguments for a call.
func remoteAgentArguments(params *ToolCall) (agentToolArgument, error) {
	var args agentToolArgument
	if err := sonic.Unmarshal([]byte(params.Arguments), &args); err != nil {
		return args, err
	}
	if strings.TrimSpace(args.Message) == "" {
		return args, errors.New("message is required")
	}
	if len(args.ThreadID) > remoteAgentThreadIDLimit {
		return args, errors.New("thread_id is not one this tool gave")
	}
	return args, nil
}

// startSpan opens the span of a call to the remote agent in conv.
func (t *RemoteAgentTool) startSpan(ctx context.Context, conv remoteConversation) (context.Context, trace.Span) {
	ctx, span := tracer.Start(ctx, genai.OpInvokeAgent+" "+t.remote.Name())
	span.SetAttributes(
		attribute.String(genai.AttrOperationName, genai.OpInvokeAgent),
		attribute.String(genai.AttrAgentName, t.remote.Name()),
		attribute.String(genai.AttrConversationID, conv.contextID),
		attribute.String("server.address", t.remote.host),
	)
	return ctx, span
}

// failed records why a call got nothing of the remote agent's to report, and
// returns the error the model reads.
func (t *RemoteAgentTool) failed(ctx context.Context, span trace.Span, outcome remoteOutcome, started time.Time, err error) error {
	detail := clipRemoteText(err.Error(), remoteAgentErrorLimit)
	span.RecordError(errors.New(detail))
	span.SetStatus(codes.Error, detail)
	slog.WarnContext(ctx, "remote agent call failed",
		slog.String("remote_agent", t.remote.Name()),
		slog.String("address", t.remote.origin),
		slog.String("task_id", string(outcome.taskID)),
		slog.Duration("after", time.Since(started)),
		slog.String("error", detail))
	// The caller's own context ending is the run stopping, which the loop
	// reports itself.
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var reported remoteAgentError
	if errors.As(err, &reported) {
		return reported
	}
	return remoteAgentError(fmt.Sprintf("remote agent %s is unavailable", t.remote.Name()))
}

// remoteAgentError is a failure worded for the model: it says what happened
// and nothing of where the remote agent is or what it replied.
type remoteAgentError string

func (e remoteAgentError) Error() string { return string(e) }

// remoteConversation is the conversation a call belongs to, and where the run
// keeps what it knows of it.
type remoteConversation struct {
	// threadID is the handle the model holds for the conversation in
	// SubAgentContextModeNone; empty otherwise.
	threadID string
	// contextID is the A2A context the call is sent in.
	contextID string
	// derivedContextID is the context ID this side gives the conversation,
	// which holds unless the remote agent answered with one of its own.
	derivedContextID string
	// open is the task an earlier call left unfinished, if any.
	open remoteOpenTask
	// contextKey and taskKey are the run-state keys of contextID and open.
	contextKey, taskKey string
	// waitKey is the run-state key under which the wait for a task left
	// working in the background records how it ended, and waited is what the
	// key holds (see remoteWaitEnd).
	waitKey, waited string
}

// remoteOpenTask is a remote task a call left unfinished: waiting for an
// answer, which the next call's message is; for an authorization, which the
// next call can only look for; or, from an async call, working in the
// background.
type remoteOpenTask struct {
	id   a2a.TaskID
	auth bool
	// background says an async call left the task working, with a wait going
	// for it that delivers what it comes to.
	background bool
	// unwatched says the wait for the task gave it up while it may have been
	// working still. It is never kept: the next call looks, and leaves the
	// task as it finds it.
	unwatched bool
}

func (o remoteOpenTask) String() string {
	switch {
	case o.id == "":
		return ""
	case o.auth:
		return "auth:" + string(o.id)
	case o.background:
		return "task:" + string(o.id)
	}
	return "input:" + string(o.id)
}

func parseRemoteOpenTask(s string) remoteOpenTask {
	kind, id, ok := strings.Cut(s, ":")
	if !ok || id == "" || (kind != "auth" && kind != "input" && kind != "task") {
		return remoteOpenTask{}
	}
	return remoteOpenTask{id: a2a.TaskID(id), auth: kind == "auth", background: kind == "task"}
}

// conversation finds the conversation a call belongs to.
//
// Its A2A context ID is derived from the remote agent, the run's namespace and
// the calling thread (or the thread ID the model holds), so a retried call
// lands in the same conversation, the remote agent learns no thread ID of
// ours, and whatever thread ID a model passes, it cannot name a conversation
// of another namespace.
func (t *RemoteAgentTool) conversation(params *ToolCall, args agentToolArgument) remoteConversation {
	name := t.remote.Name()
	conv := remoteConversation{
		contextKey: "remote_agent_context_id/" + name,
		taskKey:    "remote_agent_task/" + name,
	}
	scope := params.ThreadID
	if t.contextMode == SubAgentContextModeNone {
		conv.threadID = args.ThreadID
		if conv.threadID == "" {
			conv.threadID = uuid.NewString()
		}
		scope = "thread\x00" + conv.threadID
		conv.contextKey += "/" + conv.threadID
		conv.taskKey += "/" + conv.threadID
	}
	conv.waitKey = remoteWaitKey(name, conv.threadID)
	conv.waited = params.ToolState(conv.waitKey)
	conv.derivedContextID = uuid.NewSHA1(uuid.NameSpaceURL,
		[]byte("hastekit:a2a-remote:"+name+"\x00"+params.Principal.Namespace+"\x00"+scope)).String()
	conv.contextID = conv.derivedContextID
	if kept := params.ToolState(conv.contextKey); kept != "" {
		conv.contextID = kept
	}
	conv.open = parseRemoteOpenTask(params.ToolState(conv.taskKey))
	return conv
}

// updates are the run-state changes a call's outcome makes: the context the
// remote agent answered in, when it is not the one derived, and the task left
// unfinished, or none.
func (c remoteConversation) updates(outcome remoteOutcome) map[string]string {
	return c.leaving(outcome, openAfter(outcome))
}

// openAfter is the task an outcome leaves unfinished, if it does: one that
// waits on the caller's side.
func openAfter(outcome remoteOutcome) remoteOpenTask {
	switch outcome.state {
	case a2a.TaskStateInputRequired:
		return remoteOpenTask{id: outcome.taskID}
	case a2a.TaskStateAuthRequired:
		return remoteOpenTask{id: outcome.taskID, auth: true}
	}
	return remoteOpenTask{}
}

// leaving are the run-state changes of a call that answered in outcome's
// context and left open unfinished.
func (c remoteConversation) leaving(outcome remoteOutcome, open remoteOpenTask) map[string]string {
	updates := map[string]string{}
	if outcome.contextID != "" && outcome.contextID != c.contextID {
		updates[c.contextKey] = outcome.contextID
	}
	if open != c.open {
		updates[c.taskKey] = open.String()
	}
	if len(updates) == 0 {
		return nil
	}
	return updates
}

// remoteOutcome is where a call left the remote agent's work.
type remoteOutcome struct {
	// state is the task's state; empty when the remote agent answered with a
	// message and no task.
	state a2a.TaskState
	// text is the remote agent's answer, or what it said of why there is none.
	text      string
	taskID    a2a.TaskID
	contextID string
	// earlier says the outcome is of a task an earlier call left unfinished,
	// and this call's message was not sent: the task was waiting for an
	// authorization, or, with left, working with nobody waiting for it.
	earlier, left bool
	// mark tells one status of a task from the next in the same state; see
	// statusMark.
	mark string
}

// result words an outcome for the model.
func (t *RemoteAgentTool) result(outcome remoteOutcome, conv remoteConversation) string {
	return remoteWords{remote: t.remote}.result(outcome, conv)
}

// unsent says which earlier task an outcome is of, and that the call's
// message was not sent to it.
func (t *RemoteAgentTool) unsent(outcome remoteOutcome) string {
	return remoteWords{remote: t.remote}.unsent(outcome)
}

// remoteWords words a remote agent's outcomes: for a model that called it as
// a tool, or, as the proxy's, for the user who reads them as the agent's
// answer.
type remoteWords struct {
	remote *RemoteAgent
	proxy  bool
}

// result words an outcome.
func (t remoteWords) result(outcome remoteOutcome, conv remoteConversation) string {
	name := t.remote.Name()
	text := clipRemoteText(strings.TrimSpace(outcome.text), t.remote.opts.MaxAnswerBytes)
	said := func(lead, otherwise string) string {
		if text == "" {
			return otherwise
		}
		return lead + "\n\n" + text
	}

	var result string
	switch outcome.state {
	case "", a2a.TaskStateCompleted:
		result = text
		if result == "" {
			result = name + " finished without an answer."
		}
	case a2a.TaskStateInputRequired:
		if t.proxy {
			// The question is the agent's answer, and the user's next message
			// the reply to it.
			if result = text; result == "" {
				result = name + " needs more before it can go on, and did not say what."
			}
			break
		}
		result = said(name+" needs more before it can go on. It asks:", name+" needs more before it can go on, and did not say what.") +
			"\n\nCall this tool again with the answer to continue."
	case a2a.TaskStateAuthRequired:
		next := "call this tool again"
		if t.proxy {
			next = "send a message"
		}
		result = said(name+" is waiting for an authorization that has to be given outside this conversation. It says:",
			name+" is waiting for an authorization that has to be given outside this conversation.") +
			"\n\nIts task is on hold until then. Once it is given, " + next + " to get the answer."
	case a2a.TaskStateFailed:
		result = said(name+" could not complete the task. It says:", name+" could not complete the task.")
	case a2a.TaskStateRejected:
		result = said(name+" declined the task. It says:", name+" declined the task.")
	case a2a.TaskStateCanceled:
		result = said(name+"'s task was cancelled. It says:", name+"'s task was cancelled.")
	default:
		result = said(name+" has not finished the task. It says:", name+" has not finished the task.")
	}
	if outcome.earlier {
		result = t.unsent(outcome) + "\n\n" + result
	}
	if conv.threadID != "" {
		result += "\n---\nThread ID: " + conv.threadID
	}
	return result
}

// unsent says which earlier task an outcome is of, and that the message was
// not sent to it.
func (t remoteWords) unsent(outcome remoteOutcome) string {
	about := " was waiting to be authorized for"
	if outcome.left {
		about = " was given earlier"
	}
	which := "the message of this call"
	if t.proxy {
		which = "your last message"
	}
	return "This is about the task " + t.remote.Name() + about + "; " + which + " was not sent."
}

// clipRemoteText cuts text to limit bytes, on a character boundary, and says
// that it did.
func clipRemoteText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + fmt.Sprintf("\n\n[The answer was cut here: it was %d bytes long, and %d are kept.]", len(text), cut)
}

// ask sends message to the remote agent in conv and waits for the outcome,
// for at most the agent's Timeout. The outcome carries the task's ID as soon
// as it is known, whatever the error.
func (r *RemoteAgent) ask(parent context.Context, call *ToolCall, conv remoteConversation, message string) (remoteOutcome, error) {
	ctx, cancel, conn, err := r.reach(parent, call, r.opts.Timeout, "Asking "+r.opts.Name)
	defer cancel()
	if err != nil {
		return remoteOutcome{}, r.timedOut(parent, ctx, err)
	}

	exchange := &remoteExchange{remote: r, conn: conn, call: call}
	outcome, err := exchange.run(ctx, conv, message)
	if len(outcome.taskID) > remoteAgentIDLimit || len(outcome.contextID) > remoteAgentIDLimit {
		return remoteOutcome{}, errors.New("the reply names its task or context by an ID too long to keep")
	}
	if err == nil {
		return outcome, nil
	}
	// The task this call was working on: the one its reply named, or the one
	// its message went to continue. A task the call only looked in on is not
	// its to stop.
	taskID := outcome.taskID
	if taskID == "" && !conv.open.auth {
		taskID = conv.open.id
	}
	if outcome.earlier {
		taskID = ""
	}
	if ctx.Err() != nil && taskID != "" {
		// Nobody is waiting for the task any more: tell the remote agent, on
		// a context of its own, since this one is over.
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), remoteAgentCancelTimeout)
		if _, cancelErr := conn.client.CancelTask(stop, &a2a.CancelTaskRequest{ID: taskID}); cancelErr != nil {
			slog.WarnContext(stop, "remote agent task was not cancelled",
				slog.String("remote_agent", r.opts.Name), slog.String("task_id", string(taskID)), slog.Any("error", cancelErr))
		}
		cancel()
	}
	var remote *a2a.Error
	if ctx.Err() == nil && !errors.As(err, &remote) && !isA2AError(err) {
		// Not an answer of the remote agent's: it may have moved.
		r.forget(conn.client)
	}
	return outcome, r.timedOut(parent, ctx, err)
}

// reach readies an exchange for call: the headers the host adds, the time the
// exchange has, and the agent's client. The context it returns is the one to
// make the exchange's requests with, and is there whatever the error.
func (r *RemoteAgent) reach(parent context.Context, call *ToolCall, timeout time.Duration, announce string) (context.Context, context.CancelFunc, remoteAgentConn, error) {
	var headers map[string]string
	if r.opts.Headers != nil {
		var err error
		if headers, err = r.opts.Headers(parent, call); err != nil {
			return parent, func() {}, remoteAgentConn{}, fmt.Errorf("headers: %w", err)
		}
	}

	ctx, cancel := context.WithTimeout(parent, timeout)
	// A run that began as an A2A request carries that request's tenant in its
	// context, and the client would pass it on. Whoever called this agent
	// does not get to say which of the remote agent's tenants is asked.
	ctx = a2a.AttachTenant(ctx, "")

	if announce != "" {
		call.ReportProgress(ctx, ToolProgress{Message: announce})
	}
	conn, err := r.connect(ctx, headers)
	if err != nil {
		return ctx, cancel, remoteAgentConn{}, err
	}
	if len(headers) > 0 {
		params := a2aclient.ServiceParams{}
		for name, value := range headers {
			params.Append(name, value)
		}
		ctx = a2aclient.AttachServiceParams(ctx, params)
	}
	return ctx, cancel, conn, nil
}

// timedOut words err as running out of the remote agent's Timeout, when that
// is what it is: the call's context is over and the caller's is not.
func (r *RemoteAgent) timedOut(parent, ctx context.Context, err error) error {
	if parent.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", remoteAgentError(fmt.Sprintf("remote agent %s did not answer within %s", r.opts.Name, r.opts.Timeout)), err)
	}
	return err
}

// isA2AError reports whether err is one the remote agent answered with, as
// opposed to a failure to reach it.
func isA2AError(err error) bool {
	for _, sentinel := range []error{
		a2a.ErrInvalidParams, a2a.ErrInvalidRequest, a2a.ErrMethodNotFound, a2a.ErrTaskNotFound,
		a2a.ErrTaskNotCancelable, a2a.ErrUnsupportedOperation, a2a.ErrUnsupportedContentType,
		a2a.ErrUnauthenticated, a2a.ErrUnauthorized, a2a.ErrInternalError, a2a.ErrServerError,
	} {
		if errors.Is(err, sentinel) {
			return true
		}
	}
	return false
}

// remoteExchange is one call's exchange with a remote agent.
type remoteExchange struct {
	remote *RemoteAgent
	conn   remoteAgentConn
	call   *ToolCall
	// messageID is the ID the message is sent with; empty, a fresh one.
	messageID string
	// answered, when set, is told the answer as it grows over a stream.
	answered func(answer string)
}

// run takes the exchange to an outcome: a task that is finished or that waits
// on something only the caller's side can give, or a message.
func (e *remoteExchange) run(ctx context.Context, conv remoteConversation, message string) (remoteOutcome, error) {
	open := conv.open
	if open.auth {
		// The message cannot give an authorization, so look where the task
		// stands instead of sending it.
		task, err := e.conn.client.GetTask(ctx, &a2a.GetTaskRequest{ID: open.id})
		switch {
		case errors.Is(err, a2a.ErrTaskNotFound), errors.Is(err, a2a.ErrMethodNotFound), errors.Is(err, a2a.ErrUnsupportedOperation):
			// The remote agent no longer knows the task, or cannot be asked
			// about one: start afresh.
			open = remoteOpenTask{}
		case err != nil:
			// The task may be there still: it stays open for the next call.
			return remoteOutcome{earlier: true}, err
		default:
			// Whatever the task has come to, an answer or a question of its
			// own, is reported; the message was written for neither.
			outcome, err := e.settle(ctx, taskOutcome(task))
			outcome.earlier = true
			return outcome, err
		}
	}

	outcome, err := e.send(ctx, conv.contextID, open.id, message)
	if err != nil && open.id != "" && outcome.taskID == "" && ctx.Err() == nil &&
		(errors.Is(err, a2a.ErrInvalidParams) || errors.Is(err, a2a.ErrTaskNotFound) || errors.Is(err, a2a.ErrUnsupportedOperation)) {
		// The task the message was to continue is over or gone. The
		// conversation is not: the message starts a new task in it.
		outcome, err = e.send(ctx, conv.contextID, "", message)
	}
	if err != nil {
		if outcome.taskID == "" || ctx.Err() != nil || isA2AError(err) {
			return outcome, err
		}
		// The answer's stream broke with the task under way: ask for the task
		// instead.
		slog.DebugContext(ctx, "remote agent stream ended early", slog.String("remote_agent", e.remote.opts.Name), slog.Any("error", err))
		outcome.state = a2a.TaskStateWorking
	}
	return e.settle(ctx, outcome)
}

// send sends message and reads the remote agent's reply: the events of a
// stream when the agent offers one, or one message or task. The outcome names
// a task only once the reply has.
func (e *remoteExchange) send(ctx context.Context, contextID string, taskID a2a.TaskID, text string) (remoteOutcome, error) {
	message := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(text))
	message.ContextID, message.TaskID = contextID, taskID
	if e.messageID != "" {
		message.ID = e.messageID
	}
	request := &a2a.SendMessageRequest{Message: message}

	if !e.conn.streaming {
		return e.sendOnce(ctx, request)
	}

	var outcome remoteOutcome
	var artifacts remoteArtifacts
	var status string
	// reply is the outcome with what the remote agent has said so far.
	reply := func() remoteOutcome {
		outcome.text = replyText(outcome.state, artifacts.text(), status)
		return outcome
	}
	for event, err := range e.conn.client.SendStreamingMessage(ctx, request) {
		if err != nil {
			return reply(), err
		}
		switch event := event.(type) {
		case *a2a.Message:
			return remoteOutcome{text: partsText(event.Parts), contextID: event.ContextID}, nil
		case *a2a.Task:
			outcome = remoteOutcome{state: event.Status.State, taskID: event.ID, contextID: event.ContextID}
			artifacts = remoteArtifacts{}
			for _, artifact := range event.Artifacts {
				artifacts.set(artifact, false)
			}
			status = statusText(event.Status)
		case *a2a.TaskStatusUpdateEvent:
			outcome.taskID, outcome.contextID, outcome.state = event.TaskID, event.ContextID, event.Status.State
			status = statusText(event.Status)
			if status != "" && !waitsOnCaller(outcome.state) {
				e.call.ReportProgress(ctx, ToolProgress{Message: clipRemoteProgress(status)})
			}
		case *a2a.TaskArtifactUpdateEvent:
			outcome.taskID, outcome.contextID = event.TaskID, event.ContextID
			artifacts.set(event.Artifact, event.Append)
			if e.answered != nil {
				e.answered(artifacts.text())
			}
		}
		if waitsOnCaller(outcome.state) {
			// The stream may stay open while the task waits; the wait is the
			// caller's to end.
			return reply(), nil
		}
	}
	if outcome.taskID == "" {
		return outcome, errors.New("the stream ended without a reply")
	}
	return reply(), nil
}

// sendOnce sends request and reads the remote agent's one response: a message,
// or a task as it stands when the remote agent answers.
func (e *remoteExchange) sendOnce(ctx context.Context, request *a2a.SendMessageRequest) (remoteOutcome, error) {
	result, err := e.conn.client.SendMessage(ctx, request)
	if err != nil {
		return remoteOutcome{}, err
	}
	switch reply := result.(type) {
	case *a2a.Message:
		return remoteOutcome{text: partsText(reply.Parts), contextID: reply.ContextID}, nil
	case *a2a.Task:
		return taskOutcome(reply), nil
	}
	return remoteOutcome{}, fmt.Errorf("unexpected reply %T", result)
}

// replyText is what a task in state has to say: its answer when it completed
// with one, and otherwise its status, which is where a question, a refusal or
// a failure is put.
func replyText(state a2a.TaskState, answer, status string) string {
	if answer == "" || (state != a2a.TaskStateCompleted && status != "") {
		return status
	}
	return answer
}

// waitsOnCaller reports whether a task in state will not move until the
// caller's side does something.
func waitsOnCaller(state a2a.TaskState) bool {
	return state == a2a.TaskStateInputRequired || state == a2a.TaskStateAuthRequired
}

const (
	remoteAgentPollStart = 250 * time.Millisecond
	remoteAgentPollMax   = 5 * time.Second
)

// settle waits for an outcome's task to finish or to wait on the caller,
// asking the remote agent for it now and then. An outcome already there, or
// with no task to ask for, is returned as it is.
func (e *remoteExchange) settle(ctx context.Context, outcome remoteOutcome) (remoteOutcome, error) {
	interval := remoteAgentPollStart
	for outcome.taskID != "" && !outcome.state.Terminal() && !waitsOnCaller(outcome.state) {
		select {
		case <-ctx.Done():
			return outcome, ctx.Err()
		case <-time.After(interval):
		}
		interval = min(interval*2, remoteAgentPollMax)
		task, err := e.conn.client.GetTask(ctx, &a2a.GetTaskRequest{ID: outcome.taskID})
		if err != nil {
			return outcome, err
		}
		earlier := outcome.earlier
		outcome = taskOutcome(task)
		outcome.earlier = earlier
	}
	return outcome, nil
}

// taskOutcome reads a task as an outcome: its answer is its artifacts' text
// when it completed, and otherwise what its status says.
func taskOutcome(task *a2a.Task) remoteOutcome {
	outcome := remoteOutcome{state: task.Status.State, taskID: task.ID, contextID: task.ContextID, mark: statusMark(task.Status)}
	var artifacts remoteArtifacts
	for _, artifact := range task.Artifacts {
		artifacts.set(artifact, false)
	}
	outcome.text = replyText(outcome.state, artifacts.text(), statusText(task.Status))
	return outcome
}

// statusMark is what tells a status from another of the same state: when the
// remote agent recorded it, and the message it carries. Empty when the remote
// agent gives neither.
func statusMark(status a2a.TaskStatus) string {
	var mark string
	if status.Timestamp != nil {
		mark = status.Timestamp.UTC().Format(time.RFC3339Nano)
	}
	if status.Message != nil && status.Message.ID != "" {
		mark += "/" + status.Message.ID
	}
	return mark
}

func statusText(status a2a.TaskStatus) string {
	if status.Message == nil {
		return ""
	}
	return partsText(status.Message.Parts)
}

// partsText is the text of parts. Text parts run on from one another, as the
// chunks of a streamed answer do; a data part is its JSON on a line of its
// own; a file is named, not read.
func partsText(parts a2a.ContentParts) string {
	var text strings.Builder
	apart := false // the next part starts on a new line
	line := func(s string) {
		if text.Len() > 0 && !strings.HasSuffix(text.String(), "\n") {
			text.WriteByte('\n')
		}
		text.WriteString(s)
		apart = true
	}
	for _, part := range parts {
		if part == nil {
			continue
		}
		switch content := part.Content.(type) {
		case a2a.Text:
			if apart && content != "" {
				text.WriteByte('\n')
				apart = false
			}
			text.WriteString(string(content))
		case a2a.Data:
			if encoded, err := json.Marshal(content.Value); err == nil {
				line(string(encoded))
			}
		default:
			name := part.Filename
			if name == "" {
				name = part.MediaType
			}
			line(strings.TrimSpace("[file "+name) + ": not shown]")
		}
	}
	return text.String()
}

// remoteArtifacts gathers a task's artifacts as they arrive: whole, or in
// chunks appended to what came before.
type remoteArtifacts struct {
	order []a2a.ArtifactID
	parts map[a2a.ArtifactID]*strings.Builder
}

func (a *remoteArtifacts) set(artifact *a2a.Artifact, appendTo bool) {
	if artifact == nil {
		return
	}
	if a.parts == nil {
		a.parts = map[a2a.ArtifactID]*strings.Builder{}
	}
	text := a.parts[artifact.ID]
	if text == nil {
		text = &strings.Builder{}
		a.parts[artifact.ID] = text
		a.order = append(a.order, artifact.ID)
	}
	chunk := partsText(artifact.Parts)
	switch {
	case !appendTo:
		text.Reset()
		text.WriteString(chunk)
	case text.Len()+len(chunk) <= remoteAgentMaxResponseBytes:
		// A remote agent may send chunks without end; no more is kept than a
		// response may hold.
		text.WriteString(chunk)
	}
}

func (a *remoteArtifacts) text() string {
	texts := make([]string, 0, len(a.order))
	for _, id := range a.order {
		if text := a.parts[id].String(); text != "" {
			texts = append(texts, text)
		}
	}
	return strings.Join(texts, "\n\n")
}

// clipRemoteProgress keeps a status line short enough for a progress update.
func clipRemoteProgress(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	const limit = 200
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…"
}
