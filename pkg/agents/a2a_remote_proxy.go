package agents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/chat_completion"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/decisions"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/embeddings"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/image_edit"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/image_generation"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/speech"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/transcription"
)

// ErrRemoteAgentProxyModel is what the model of a remote agent's proxy
// answers to anything but a turn of its agent: it is no language model.
var ErrRemoteAgentProxyModel = errors.New("a remote agent's proxy has no model of its own")

// ErrRemoteAgentListsNoTasks is the error of a proxy whose remote agent does
// not list a conversation's tasks (A2A 1.0's tasks/list), which a proxy needs
// to find the task a turn goes to. Agents of A2A 0.3 do not.
var ErrRemoteAgentListsNoTasks = errors.New("the remote agent does not list its tasks (A2A 1.0 tasks/list), which a remote agent's proxy needs")

// ErrRemoteAgentListsNoTasksForCaller is the error of a proxy whose remote
// agent will not list its tasks to this caller, because it does not know who
// the caller is: a2a-go, for one, lists only an authenticated caller's own
// tasks. Give the remote agent credentials with RemoteAgentOptions.Headers.
var ErrRemoteAgentListsNoTasksForCaller = errors.New("the remote agent lists tasks only to a caller it has authenticated, which a remote agent's proxy needs: give it credentials with RemoteAgentOptions.Headers")

// RemoteAgentProxy fills options for an agent that stands in for remote: an
// agent of this process, with threads, history, streams and a runtime like
// any other, whose every turn is answered by the remote agent. Registered and
// served, run as a sub-agent or handed off to, it is called as an agent built
// here is.
//
//	options := agents.RemoteAgentProxy(remote, &agents.AgentOptions{History: history, StreamBroker: broker})
//	support := agents.NewAgent(options)
//
// base carries what the proxy shares with other agents: its name, if it is
// not to be the remote agent's, and its history, broker, runtime and
// middlewares. Its model is replaced, and it gets no instruction or tools, the
// remote agent having its own; base itself is not changed, and may be nil.
//
// The proxy's model is the remote agent. A model call sends it what the user
// has said since the agent last answered, in the A2A conversation of the
// thread, and streams back its answer as the model's: a question it asks is
// the answer, which the user's next message replies to, and so is what it
// says of a failure. A stop cancels the remote task.
//
// The remote agent must speak A2A 1.0 and list a conversation's tasks to this
// caller (tasks/list): that is how a turn finds the task waiting for its
// reply, and how a model call tried again, as durable runtimes try a failed
// one, finds the message it already sent and waits for that task instead of
// sending it twice. One that does not list them fails the call with
// ErrRemoteAgentListsNoTasks, and one that lists them only to callers it has
// authenticated, when this one is not, with
// ErrRemoteAgentListsNoTasksForCaller. Neither is tried again.
//
// A message that arrives while the remote agent works is sent when it has
// answered; only the text of a turn is sent.
func RemoteAgentProxy(remote *RemoteAgent, base *AgentOptions) *AgentOptions {
	options := AgentOptions{}
	if base != nil {
		options = *base
	}
	if options.Name == "" {
		options.Name = remote.Name()
	}
	options.LLM = &remoteAgentModel{remote: remote}
	options.Tools = nil
	options.Instruction = nil
	options.Handoffs = nil
	options.MCPClient = nil
	options.SkillClient = nil
	options.SelfSpawn = nil
	options.Output = nil
	options.SingleTurn = false
	return &options
}

// remoteAgentModel is a proxy's model: the remote agent it stands in for.
type remoteAgentModel struct {
	remote *RemoteAgent
}

var (
	_ llm.Provider      = (*remoteAgentModel)(nil)
	_ ModelCallProvider = (*remoteAgentModel)(nil)
)

// NewStreamingResponsesForCall sends the remote agent what the user has said
// since the agent last answered, and streams its answer as a model would.
//
// A remote agent that lists no tasks is the call's error, returned before
// anything is streamed: no runtime should try it again.
func (m *remoteAgentModel) NewStreamingResponsesForCall(ctx context.Context, call *ModelCall, request *responses.Request) (chan *responses.ResponseChunk, error) {
	if call == nil || request == nil || call.Purpose != "" {
		return nil, ErrRemoteAgentProxyModel
	}
	r := m.remote
	name := r.Name()
	stream := make(chan *responses.ResponseChunk, 64)
	answer := &proxyAnswer{ctx: ctx, stream: stream, limit: r.opts.MaxAnswerBytes}
	said, count := unanswered(request)
	if said == "" {
		go func() {
			defer close(stream)
			answer.finish(name + " takes text messages only, and this one had none.")
		}()
		return stream, nil
	}

	turn, err := m.begin(ctx, call, said, count, answer)
	turn.answers = answers(request)
	if errors.Is(err, ErrRemoteAgentListsNoTasks) || errors.Is(err, ErrRemoteAgentListsNoTasksForCaller) {
		turn.cancel()
		return nil, &ModelCallError{Cause: fmt.Errorf("remote agent %s: %w", name, err), PolicyFinished: true}
	}
	go func() {
		defer close(stream)
		defer turn.cancel()
		if err != nil {
			answer.failed(ctx, r.timedOut(ctx, turn.ctx, err), name)
			return
		}
		m.answer(ctx, turn, said, answer)
	}()
	return stream, nil
}

// proxyTurn is a model call's exchange with the remote agent.
type proxyTurn struct {
	ctx      context.Context
	cancel   context.CancelFunc
	conn     remoteAgentConn
	exchange *remoteExchange
	// contextID is the thread's conversation, and latest its latest task, if
	// it has one.
	contextID string
	latest    *a2a.Task
	// answers are what the agent has answered in the thread so far.
	answers []string
}

// begin reaches the remote agent and finds the thread's conversation as it
// stands.
func (m *remoteAgentModel) begin(parent context.Context, call *ModelCall, said string, count int, answer *proxyAnswer) (proxyTurn, error) {
	r := m.remote
	name := r.Name()
	// What the remote agent's Headers are given: the run's identity. There
	// is no tool call.
	asking := &ToolCall{
		FunctionCallMessage: &responses.FunctionCallMessage{},
		AgentName:           call.AgentName,
		Namespace:           call.Namespace,
		ThreadID:            call.ThreadID,
		ConversationID:      call.ConversationID,
		StreamID:            call.StreamID,
		ForwardedProps:      call.ForwardedProps,
		Principal:           call.Principal,
		AppState:            call.AppState,
	}
	ctx, cancel, conn, err := r.reach(parent, asking, r.opts.Timeout, "")
	turn := proxyTurn{ctx: ctx, cancel: cancel, conn: conn}
	if err != nil {
		return turn, err
	}

	// The thread's conversation, derived as a RemoteAgentTool's is, so the
	// remote agent learns no thread ID of ours. The message's ID is derived
	// from the call, so the call tried again sends the same message, and
	// finds it sent.
	turn.contextID = uuid.NewSHA1(uuid.NameSpaceURL,
		[]byte("hastekit:a2a-remote:"+name+"\x00"+call.Namespace+"\x00"+call.ThreadID)).String()
	messageID := uuid.NewSHA1(uuid.NameSpaceURL, []byte("hastekit:a2a-remote-proxy:"+name+"\x00"+call.Namespace+"\x00"+call.ThreadID+
		"\x00"+call.RunID+"\x00"+strconv.Itoa(call.LoopIteration)+"\x00"+strconv.Itoa(count)+"\x00"+said)).String()
	turn.exchange = &remoteExchange{remote: r, conn: conn, call: asking, messageID: messageID, answered: answer.grow}

	listed, err := conn.client.ListTasks(ctx, &a2a.ListTasksRequest{ContextID: turn.contextID, PageSize: 20, IncludeArtifacts: true})
	switch {
	case errors.Is(err, a2a.ErrMethodNotFound), errors.Is(err, a2a.ErrUnsupportedOperation):
		return turn, ErrRemoteAgentListsNoTasks
	case errors.Is(err, a2a.ErrUnauthenticated):
		return turn, ErrRemoteAgentListsNoTasksForCaller
	case err != nil:
		return turn, err
	}
	turn.latest = latestTask(listed.Tasks)
	return turn, nil
}

// answer is a model call's work: the remote agent's answer to said, given as
// the call's.
func (m *remoteAgentModel) answer(parent context.Context, turn proxyTurn, said string, answer *proxyAnswer) {
	r := m.remote
	name := r.Name()
	ctx, exchange, latest := turn.ctx, turn.exchange, turn.latest

	words := remoteWords{remote: r, proxy: true}
	var outcome remoteOutcome
	var err error
	switch {
	case latest != nil && holds(latest, exchange.messageID):
		// Sent already, by this call before it was tried again: its task is
		// waited for.
		outcome, err = exchange.settle(ctx, taskOutcome(latest))
	case latest != nil && latest.Status.State == a2a.TaskStateInputRequired:
		// The message is the answer the task asked for.
		outcome, err = exchange.run(ctx, remoteConversation{contextID: turn.contextID, open: remoteOpenTask{id: latest.ID}}, said)
	case latest != nil && !latest.Status.State.Terminal():
		// Waiting for an authorization, or at work with nobody waiting for
		// it, as after a call that gave up on it: the message was written for
		// neither. Where the task stands is the answer, once it has one.
		outcome, err = exchange.settle(ctx, taskOutcome(latest))
		outcome.earlier = true
		outcome.left = latest.Status.State != a2a.TaskStateAuthRequired
	case latest != nil && latest.Status.State != a2a.TaskStateCanceled && !seen(turn.answers, words.result(taskOutcome(latest), remoteConversation{})):
		// Finished after its turn gave up on it, as one waiting for an
		// authorization, and the user has not had its answer: it is the
		// answer now, and the message was written without it. A cancelled
		// task is not: it was stopped, by the user or the remote agent.
		outcome = taskOutcome(latest)
		outcome.earlier, outcome.left = true, true
	default:
		outcome, err = exchange.run(ctx, remoteConversation{contextID: turn.contextID}, said)
	}
	if err != nil {
		if ctx.Err() != nil && outcome.taskID != "" && !outcome.earlier {
			// Nobody is waiting for the task any more: tell the remote agent,
			// on a context of its own, since this one is over.
			stop, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), remoteAgentCancelTimeout)
			if _, cancelErr := turn.conn.client.CancelTask(stop, &a2a.CancelTaskRequest{ID: outcome.taskID}); cancelErr != nil {
				slog.WarnContext(stop, "remote agent task was not cancelled",
					slog.String("remote_agent", name), slog.String("task_id", string(outcome.taskID)), slog.Any("error", cancelErr))
			}
			cancelStop()
		}
		var remote *a2a.Error
		if ctx.Err() == nil && !errors.As(err, &remote) && !isA2AError(err) {
			// Not an answer of the remote agent's: it may have moved.
			r.forget(turn.conn.client)
		}
		answer.failed(parent, r.timedOut(parent, ctx, err), name)
		return
	}
	if outcome.contextID != "" && outcome.contextID != turn.contextID {
		slog.WarnContext(ctx, "remote agent answered in a conversation of its own; the next turn will not continue it",
			slog.String("remote_agent", name), slog.String("context_id", outcome.contextID))
	}
	answer.finish(words.result(outcome, remoteConversation{}))
}

// seen reports whether one of the agent's answers gave result.
func seen(answers []string, result string) bool {
	for _, answer := range answers {
		if strings.Contains(answer, result) {
			return true
		}
	}
	return false
}

// answers are the texts of the assistant messages request carries.
func answers(request *responses.Request) []string {
	var texts []string
	for _, item := range request.Input.OfInputMessageList {
		if message := item.OfOutputMessage; message != nil {
			if message.Content == nil {
				continue
			}
			var text strings.Builder
			for _, part := range *message.Content {
				if part.OfOutputText != nil {
					text.WriteString(part.OfOutputText.Text)
				}
			}
			texts = append(texts, text.String())
			continue
		}
		if _, role, text := inputMessageText(item); constants.Role(role) == constants.RoleAssistant {
			texts = append(texts, text)
		}
	}
	return texts
}

// latestTask is the most recently updated of a conversation's tasks, which a
// remote agent lists first.
func latestTask(tasks []*a2a.Task) *a2a.Task {
	for _, task := range tasks {
		if task != nil {
			return task
		}
	}
	return nil
}

// holds reports whether task's history has the message with id.
func holds(task *a2a.Task, id string) bool {
	for _, message := range task.History {
		if message != nil && message.ID == id {
			return true
		}
	}
	return false
}

// unanswered is what the user has said since an agent last answered in the
// conversation request carries, and how many items it holds.
func unanswered(request *responses.Request) (said string, count int) {
	if text := request.Input.OfString; text != nil {
		return strings.TrimSpace(*text), 1
	}
	var turn []string
	for _, item := range request.Input.OfInputMessageList {
		switch {
		case item.OfOutputMessage != nil:
			// An agent has answered: what came before is dealt with.
			turn = nil
		case item.OfFunctionCall != nil, item.OfFunctionCallOutput != nil:
			// Another agent's work in a shared thread, such as the call that
			// handed the turn over.
		default:
			_, role, text := inputMessageText(item)
			switch constants.Role(role) {
			case constants.RoleAssistant:
				turn = nil
			case constants.RoleUser:
				if strings.TrimSpace(text) != "" && !isModelNote(item, text) {
					turn = append(turn, text)
				}
			}
		}
	}
	return strings.Join(turn, "\n\n"), len(request.Input.OfInputMessageList)
}

// isModelNote reports whether a user-role item is a note the run adds to a
// model's input for the model's benefit, and no part of what the user said.
func isModelNote(item responses.InputMessageUnion, text string) bool {
	if history.IsSteeringNotice(text) {
		return true
	}
	for _, remaining := range []int{1, 2} {
		if _, _, reminder := inputMessageText(*budgetReminder(remaining)); text == reminder {
			return item.OfInputMessage != nil
		}
	}
	return false
}

// proxyAnswer is the stream of a proxy's model call: the remote agent's
// answer, given as an assistant message as it grows.
type proxyAnswer struct {
	ctx    context.Context
	stream chan<- *responses.ResponseChunk
	// limit is how much of the answer is streamed as it grows; the rest
	// comes, clipped, with the end.
	limit int

	id      string
	emitted string
}

func (a *proxyAnswer) send(chunk *responses.ResponseChunk) bool {
	select {
	case a.stream <- chunk:
		return true
	case <-a.ctx.Done():
		return false
	}
}

func (a *proxyAnswer) item() responses.ChunkOutputItemData {
	return responses.ChunkOutputItemData{Type: "message", Id: a.id, Role: constants.RoleAssistant}
}

// write streams text after what was streamed already.
func (a *proxyAnswer) write(text string) bool {
	if a.id == "" {
		a.id = responses.NewOutputItemMessageID()
		if !a.send(&responses.ResponseChunk{OfOutputItemAdded: &responses.ChunkOutputItem[constants.ChunkTypeOutputItemAdded]{Item: a.item()}}) {
			return false
		}
	}
	if text == "" {
		return true
	}
	a.emitted += text
	return a.send(&responses.ResponseChunk{OfOutputTextDelta: &responses.ChunkOutputText[constants.ChunkTypeOutputTextDelta]{ItemId: a.id, Delta: text}})
}

// grow streams the part of answer not streamed yet. An answer the remote
// agent rewrote rather than added to waits for the end.
func (a *proxyAnswer) grow(answer string) {
	if len(answer) > a.limit || !strings.HasPrefix(answer, a.emitted) {
		return
	}
	a.write(answer[len(a.emitted):])
}

// finish ends the stream with text as the whole answer. Text that does not
// carry on from what was streamed follows it.
func (a *proxyAnswer) finish(text string) {
	if a.emitted != "" && !strings.HasPrefix(text, a.emitted) {
		text = a.emitted + "\n\n" + text
	}
	if !a.write(text[len(a.emitted):]) {
		return
	}
	done := a.item()
	done.Status = "completed"
	done.Content = &responses.ChunkOutputItemContent{{OfOutputText: &responses.OutputTextContent{Text: text}}}
	if !a.send(&responses.ResponseChunk{OfOutputItemDone: &responses.ChunkOutputItem[constants.ChunkTypeOutputItemDone]{Item: done}}) {
		return
	}
	a.send(&responses.ResponseChunk{OfResponseCompleted: &responses.ChunkResponse[constants.ChunkTypeResponseCompleted]{
		Response: responses.ChunkResponseData{Id: "resp_" + uuid.NewString(), Object: "response", Status: "completed", Output: []responses.OutputMessageUnion{{
			OfOutputMessage: &responses.OutputMessage{ID: a.id, Role: constants.RoleAssistant, Content: &responses.OutputContent{{OfOutputText: &responses.OutputTextContent{Text: text}}}},
		}}},
	}})
}

// failed ends the stream on err. A stop ends it bare, as the run reports the
// stop itself; anything else the remote side did is said as the answer, there
// being no model to make something of an error.
func (a *proxyAnswer) failed(parent context.Context, err error, name string) {
	if parent.Err() != nil {
		return
	}
	text := fmt.Sprintf("Remote agent %s is unavailable.", name)
	var reported remoteAgentError
	if errors.As(err, &reported) {
		text = sentence(string(reported))
	}
	a.finish(text)
}

// sentence is text as a sentence of its own: capitalized, and ended.
func sentence(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return text
	}
	text = strings.ToUpper(text[:1]) + text[1:]
	if !strings.ContainsRune(".!?", rune(text[len(text)-1])) {
		text += "."
	}
	return text
}

func (m *remoteAgentModel) NewResponses(context.Context, *responses.Request) (*responses.Response, error) {
	return nil, ErrRemoteAgentProxyModel
}

// NewStreamingResponses is refused: a proxy's model answers for a call (see
// NewStreamingResponsesForCall), which InvokeModelCall hands it.
func (m *remoteAgentModel) NewStreamingResponses(context.Context, *responses.Request) (chan *responses.ResponseChunk, error) {
	return nil, ErrRemoteAgentProxyModel
}

func (*remoteAgentModel) NewEmbedding(context.Context, *embeddings.Request) (*embeddings.Response, error) {
	return nil, ErrRemoteAgentProxyModel
}

func (*remoteAgentModel) NewChatCompletion(context.Context, *chat_completion.Request) (*chat_completion.Response, error) {
	return nil, ErrRemoteAgentProxyModel
}

func (*remoteAgentModel) NewStreamingChatCompletion(context.Context, *chat_completion.Request) (chan *chat_completion.ResponseChunk, error) {
	return nil, ErrRemoteAgentProxyModel
}

func (*remoteAgentModel) NewSpeech(context.Context, *speech.Request) (*speech.Response, error) {
	return nil, ErrRemoteAgentProxyModel
}

func (*remoteAgentModel) NewStreamingSpeech(context.Context, *speech.Request) (chan *speech.ResponseChunk, error) {
	return nil, ErrRemoteAgentProxyModel
}

func (*remoteAgentModel) NewTranscription(context.Context, *transcription.Request) (*transcription.Response, error) {
	return nil, ErrRemoteAgentProxyModel
}

func (*remoteAgentModel) NewImageGeneration(context.Context, *image_generation.Request) (*image_generation.Response, error) {
	return nil, ErrRemoteAgentProxyModel
}

func (*remoteAgentModel) NewDecision(context.Context, *decisions.Request) (*decisions.Response, error) {
	return nil, ErrRemoteAgentProxyModel
}

func (*remoteAgentModel) NewImageEdit(context.Context, *image_edit.Request) (*image_edit.Response, error) {
	return nil, ErrRemoteAgentProxyModel
}
