package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/google/uuid"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// A2A exposes an agent using the A2A 1.0 JSON-RPC binding. Retain the adapter
// across requests: its default task store and execution manager are in memory.
type A2A struct {
	agent            *Agent
	namespace        string
	handlerOptions   []a2asrv.RequestHandlerOption
	authorizer       A2AAuthorizer
	principal        A2APrincipalResolver
	InvokeHandler    http.Handler
	AgentCardHandler http.Handler

	// runs holds the run each task has going in this process, as an *a2aRun
	// by a2a.TaskID: where a message sent to the task while it works goes.
	runs sync.Map
	// held holds, as []history.Message by a2a.TaskID, the messages a task
	// took that wait for the answer to what it asked (see hold).
	held sync.Map

	turns threadTurns
}

// threadTurns runs the tasks of one context one after another. A context is
// one conversation: two runs on its thread at once would each read the other
// half done.
type threadTurns struct {
	mu   sync.Mutex
	busy map[string]*threadTurn
}

type threadTurn struct {
	taken chan struct{} // holds a value while a task has the turn
	users int           // tasks with or waiting for the turn
}

// take waits for the thread's turn, in the order tasks ask for it, and returns
// what gives it back.
func (t *threadTurns) take(ctx context.Context, threadID string) (func(), error) {
	t.mu.Lock()
	turn := t.busy[threadID]
	if turn == nil {
		turn = &threadTurn{taken: make(chan struct{}, 1)}
		if t.busy == nil {
			t.busy = map[string]*threadTurn{}
		}
		t.busy[threadID] = turn
	}
	turn.users++
	t.mu.Unlock()

	leave := func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if turn.users--; turn.users == 0 {
			delete(t.busy, threadID)
		}
	}
	select {
	case turn.taken <- struct{}{}:
		return func() { <-turn.taken; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

type A2AOption func(*A2A)

// A2AAuthorizer bridges the host's trusted out-of-band authorization flow.
// Instructions must explain how to authorize the pending actions (for example,
// an approval URL). Authorize waits for a decision and must honor ctx cancellation.
// Resolutions are internal SDK values; they are never requested over A2A.
// The host must authenticate the approver and scope decisions to these interrupts.
type A2AAuthorizer interface {
	Instructions(ctx context.Context, input *AgentInput, interrupts []responses.Interrupt) (string, error)
	Authorize(ctx context.Context, input *AgentInput, interrupts []responses.Interrupt) ([]responses.InterruptResolution, error)
}

func WithA2AAuthorizer(authorizer A2AAuthorizer) A2AOption {
	return func(a *A2A) { a.authorizer = authorizer }
}

// A2APrincipalResolver names who an A2A request's runs act for, from the
// request's service parameters (its headers) or what authentication placed on
// ctx. Returning an error rejects the request.
type A2APrincipalResolver func(ctx context.Context, params *a2asrv.ServiceParams) (Principal, error)

// WithA2APrincipalResolver gives each request's runs a principal, so their MCP
// connections and model calls act for the caller. Without one they act for
// nobody. Unless WithA2ANamespace binds the adapter to one namespace, each
// request's runs, threads and tasks live in its principal's namespace
// ("default" when it names none).
func WithA2APrincipalResolver(resolve A2APrincipalResolver) A2AOption {
	return func(a *A2A) { a.principal = resolve }
}

// WithA2ANamespace binds an adapter to a host-resolved namespace. Client metadata
// and A2A tenant parameters cannot override it, and a request whose principal
// names another namespace is refused. Without it, each request takes its
// principal's namespace.
func WithA2ANamespace(namespace string) A2AOption {
	return func(a *A2A) {
		if strings.TrimSpace(namespace) != "" {
			a.namespace = namespace
		}
	}
}

// WithA2AHandlerOptions configures the upstream task store, queues and limits.
// Stores and queues must be isolated to this adapter's agent. A task store
// must scope tasks by the request's user (a2asrv.NewTaskStoreAuthenticator),
// whose name is the request's namespace, as the default in-memory store does.
func WithA2AHandlerOptions(opts ...a2asrv.RequestHandlerOption) A2AOption {
	return func(a *A2A) { a.handlerOptions = append(a.handlerOptions, opts...) }
}

func (a *Agent) A2A(card *a2a.AgentCard, opts ...A2AOption) *A2A {
	adapter := &A2A{agent: a}
	for _, opt := range opts {
		opt(adapter)
	}
	adapter.handlerOptions = append(adapter.handlerOptions, a2asrv.WithCallInterceptors(a2aNamespaceIdentity{namespace: adapter.namespace, principal: adapter.principal}))
	handler := a2asrv.NewHandler(adapter, adapter.handlerOptions...)
	if intercepted, ok := handler.(*a2asrv.InterceptedHandler); ok {
		// Steering goes where requests end, behind the interceptors and the
		// checks of the handler: nothing reaches a run that they turn away.
		intercepted.Handler = newA2ASteering(intercepted.Handler, adapter)
	}
	adapter.InvokeHandler = a2asrv.NewJSONRPCHandler(handler)
	adapter.AgentCardHandler = a2asrv.NewStaticAgentCardHandler(card)
	return adapter
}

// A2A context IDs identify conversations. Include the agent identity so two
// agents sharing conversation persistence cannot read each other's threads.
func (a *A2A) threadID(contextID string) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte("hastekit:a2a:"+a.agent.Name+"\x00"+contextID)).String()
}
func (a *A2A) streamID(ec *a2asrv.ExecutorContext) string {
	messageID := ""
	if ec.Message != nil {
		messageID = ec.Message.ID
	} else if ec.StoredTask != nil {
		for i := len(ec.StoredTask.History) - 1; i >= 0; i-- {
			message := ec.StoredTask.History[i]
			if message != nil && message.Role == a2a.MessageRoleUser {
				messageID = message.ID
				break
			}
		}
	}
	// Each resumed execution needs a fresh broker channel; completed channels
	// retain their old transcript and cannot be reused without resetting them.
	return StreamIDForTask(a2aNamespace(ec.User), a.threadID(ec.ContextID), string(ec.TaskID)+"\x00"+messageID)
}

func (a *A2A) Execute(ctx context.Context, ec *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		input, err := a.input(ec)
		if err != nil {
			yield(nil, fmt.Errorf("%w: %v", a2a.ErrInvalidParams, err))
			return
		}
		if ec.StoredTask == nil && !yield(a2a.NewSubmittedTask(ec, ec.Message), nil) {
			return
		}
		// What the task took before it stopped to ask is read with the answer.
		a.withHeld(input, ec.TaskID)
		// Messages sent to the task that no run took: each run's leftovers,
		// which the next takes as its turn.
		var pending []history.Message
		for {
			if !yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateWorking, nil), nil) {
				return
			}
			fail := func(err error) {
				slog.ErrorContext(ctx, "A2A execution failed", "agent", a.agent.Name, "task_id", ec.TaskID, "error", err)
				yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateFailed, a2a.NewMessageForTask(a2a.MessageRoleAgent, ec, a2a.NewTextPart("Agent execution failed."))), nil)
			}
			// From here to the run's end, a message sent to the task joins
			// the run instead of being refused, one sent while it waits for its
			// turn included.
			run := a.steerable(ec.TaskID, input.StreamID)
			defer run.release()
			// One adapter serves every namespace, so the same context in two of
			// them is two threads.
			done, err := a.turns.take(ctx, input.Principal.Namespace+"\x00"+input.ThreadID)
			if err != nil {
				return // cancelled while it waited
			}
			handle, err := a.agent.Execute(ctx, input)
			if err != nil {
				done()
				fail(err)
				return
			}
			// The turn lasts as long as the run, which outlives this call when
			// the task is cancelled, and not as long as a wait for authorization.
			go func() {
				defer done()
				_, _ = handle.Wait(context.WithoutCancel(ctx))
			}()
			// The agent handle detaches execution from HTTP subscriptions. The A2A SDK
			// owns task lifetime; cancellation of its executor must also stop remote work.
			stop := func() {
				stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				if err := handle.Stop(stopCtx); err != nil {
					slog.ErrorContext(stopCtx, "A2A stop failed", "error", err)
				}
			}
			stopWatch := context.AfterFunc(ctx, stop)
			defer stopWatch()
			var artifactID a2a.ArtifactID
			for {
				select {
				case <-ctx.Done():
					return
				case chunk, ok := <-handle.Chunks:
					if !ok {
						goto finished
					}
					if chunk == nil || chunk.OfOutputTextDelta == nil || chunk.OfOutputTextDelta.Delta == "" {
						continue
					}
					event := a2a.NewArtifactEvent(ec, a2a.NewTextPart(chunk.OfOutputTextDelta.Delta))
					if artifactID == "" {
						artifactID = event.Artifact.ID
					} else {
						event.Artifact.ID = artifactID
						event.Append = true
					}
					if !yield(event, nil) {
						stop()
						return
					}
				}
			}
		finished:
			output, err := handle.Wait(ctx)
			stopWatch()
			pending = append(pending, run.release()...)
			if err != nil {
				if ctx.Err() == nil {
					fail(err)
				}
				return
			}
			if output == nil {
				fail(fmt.Errorf("agent returned no output"))
				return
			}
			if output.Status == agentstate.RunStatusError {
				fail(fmt.Errorf("agent returned error status"))
				return
			}
			if text := output.Text(); text != "" || artifactID != "" {
				part := a2a.NewTextPart(text)
				if a.agent.output != nil && json.Valid([]byte(text)) {
					var data any
					if json.Unmarshal([]byte(text), &data) == nil {
						part = a2a.NewDataPart(data)
					}
				}
				event := a2a.NewArtifactEvent(ec, part)
				if artifactID != "" {
					event.Artifact.ID = artifactID
				}
				// Replace provisional deltas with the authoritative final output. This also
				// handles runtimes that only publish their completed response.
				event.LastChunk = true
				if !yield(event, nil) {
					return
				}
			}
			state := a2a.TaskStateCompleted
			var message *a2a.Message
			if output.Status == agentstate.RunStatusPaused {
				var parts []*a2a.Part
				state, parts = a2aPause(output.Interrupts)
				message = a2a.NewMessageForTask(a2a.MessageRoleAgent, ec, parts...)
			}
			if state == a2a.TaskStateAuthRequired {
				if a.authorizer == nil {
					yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateFailed, a2a.NewMessageForTask(a2a.MessageRoleAgent, ec, a2a.NewTextPart("Authorization is required, but the agent host has not configured an authorization handler."))), nil)
					return
				}
				instructions, err := a.authorizer.Instructions(ctx, input, output.Interrupts)
				if err != nil || strings.TrimSpace(instructions) == "" {
					fail(fmt.Errorf("authorization instructions unavailable: %v", err))
					return
				}
				message.Parts = append(message.Parts, a2a.NewTextPart(instructions))
			}
			if state != a2a.TaskStateAuthRequired && len(pending) > 0 {
				// A message reached the task as its run was ending. Its sender
				// was told the task has it.
				switch {
				case run.wasStopped() || ctx.Err() != nil:
					// The task was cancelled: nothing follows.
					pending = nil
				case state == a2a.TaskStateInputRequired:
					// The task asks for something first, and the message was
					// not written as the answer: it waits for that.
					a.hold(ec.TaskID, pending)
					pending = nil
				default:
					// The task is not over: the message is its next turn.
					input, pending = a.followUp(input, ec.TaskID, pending), nil
					continue
				}
			}
			if !yield(a2a.NewStatusUpdateEvent(ec, state, message), nil) || state != a2a.TaskStateAuthRequired {
				return
			}
			resolutions, err := a.authorizer.Authorize(ctx, input, output.Interrupts)
			if ctx.Err() != nil {
				return
			}
			if err != nil || len(resolutions) == 0 {
				fail(fmt.Errorf("authorization did not produce a decision: %v", err))
				return
			}
			// Resume the same thread with the trusted host decision and a fresh
			// stream. Do not replay the caller's original message.
			next := *input
			messageID := uuid.NewString()
			next.StreamID = StreamIDForTask(input.Principal.Namespace, input.ThreadID, string(ec.TaskID)+"\x00"+messageID)
			next.Message = messages.NewWithID(messageID, "host", []responses.InputMessageUnion{{
				OfFunctionCallInterruptResolution: &responses.FunctionCallInterruptResolutionMessage{ID: messageID, Resolutions: resolutions},
			}})
			input = &next
		}
	}
}

// A2A standardizes pause states, not tool-call resolution payloads. Keep the
// internal interrupt model on the server and describe the required action in
// ordinary message parts. Authorization must be fulfilled through the host's
// trusted out-of-band flow; incoming A2A content never grants tool approval.
func a2aPause(interrupts []responses.Interrupt) (a2a.TaskState, []*a2a.Part) {
	state := a2a.TaskStateInputRequired
	var instructions []string
	for _, interrupt := range interrupts {
		switch interrupt.Mode {
		case responses.InterruptModeForm:
			instructions = append(instructions, "Additional information is required.")
		case responses.InterruptModeURL:
			state = a2a.TaskStateAuthRequired
			instructions = append(instructions, "Complete authorization at the following URL before continuing.")
		default:
			// Approval is also the conservative fallback for unknown modes.
			state = a2a.TaskStateAuthRequired
			instructions = append(instructions, fmt.Sprintf("Approval is required for %q. Contact the agent host to approve or decline this action through its authorization flow. A reply to this task does not grant approval.", interrupt.FunctionCallMessage.Name))
		}
		for _, elicitation := range interrupt.Elicitations {
			if elicitation.Message != "" {
				instructions = append(instructions, elicitation.Message)
			}
			if elicitation.URL != "" {
				instructions = append(instructions, elicitation.URL)
			}
			if elicitation.RequestedSchema != nil {
				if schema, err := json.Marshal(elicitation.RequestedSchema); err == nil {
					instructions = append(instructions, "Requested information (JSON Schema): "+string(schema))
				}
			}
		}
	}
	if len(instructions) == 0 {
		instructions = append(instructions, "Additional input is required to continue this task.")
	}
	return state, []*a2a.Part{a2a.NewTextPart(strings.Join(instructions, "\n"))}
}

func (a *A2A) Cancel(ctx context.Context, ec *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		// The run going for the task now, which is not the one its first
		// message started once the task has been resumed or steered.
		stream := a.streamID(ec)
		if run, ok := a.runs.Load(ec.TaskID); ok {
			if current := run.(*a2aRun).stop(); current != "" {
				stream = current
			}
		}
		a.held.Delete(ec.TaskID)
		if err := a.agent.Stop(ctx, stream); err != nil {
			yield(nil, err)
			return
		}
		yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateCanceled, nil), nil)
	}
}

func (a *A2A) input(ec *a2asrv.ExecutorContext) (*AgentInput, error) {
	input, err := a2aUserInput(ec.Message)
	if err != nil {
		return nil, err
	}
	in := &AgentInput{Principal: a2aPrincipal(ec.User), ThreadID: a.threadID(ec.ContextID), StreamID: a.streamID(ec), Message: messages.NewWithID(ec.Message.ID, "a2a", input),
		// What the A2A request says of itself, for prompts and tools.
		ForwardedProps: map[string]any{"A2A": map[string]any{"task_id": ec.TaskID, "context_id": ec.ContextID, "metadata": ec.Metadata}}}

	return in, nil
}

// a2aUserInput is a user's A2A message as the agent's input.
func a2aUserInput(message *a2a.Message) ([]responses.InputMessageUnion, error) {
	if message == nil || message.Role != a2a.MessageRoleUser || len(message.Parts) == 0 {
		return nil, fmt.Errorf("a nonempty user message is required")
	}
	var input []responses.InputMessageUnion
	for _, part := range message.Parts {
		if part == nil {
			return nil, fmt.Errorf("message contains a null part")
		}
		var text string
		switch content := part.Content.(type) {
		case a2a.Text:
			text = string(content)
		case a2a.Data:
			data, err := json.Marshal(content.Value)
			if err != nil {
				return nil, fmt.Errorf("invalid data part: %w", err)
			}
			text = string(data)
		default:
			return nil, fmt.Errorf("only text and JSON data parts are supported")
		}
		input = append(input, responses.InputMessageUnion{OfEasyInput: &responses.EasyMessage{Role: constants.RoleUser, Content: responses.EasyInputContentUnion{OfString: &text}}})
	}
	return input, nil
}

var _ a2asrv.AgentExecutor = (*A2A)(nil)

// Task ownership follows the request's namespace, matching the AG-UI APIs: the
// adapter's own (WithA2ANamespace), else the resolved principal's, else
// "default". This supplies the SDK's task-list identity; authentication
// remains with the host.
type a2aNamespaceIdentity struct {
	a2asrv.PassthroughCallInterceptor
	namespace string
	principal A2APrincipalResolver
}

// a2aPrincipalAttribute is where the request's principal rides on the A2A
// user, the A2A server's own channel from a request to its executor.
const a2aPrincipalAttribute = "hastekit.principal"

func (i a2aNamespaceIdentity) Before(ctx context.Context, call *a2asrv.CallContext, _ *a2asrv.Request) (context.Context, any, error) {
	var (
		attributes map[string]any
		who        Principal
	)
	if i.principal != nil {
		var err error
		if who, err = i.principal(ctx, call.ServiceParams()); err != nil {
			return ctx, nil, fmt.Errorf("%w: unable to resolve principal", a2a.ErrUnauthenticated)
		}
		if strings.TrimSpace(who.Namespace) == "" {
			who.Namespace = ""
		}
		attributes = map[string]any{a2aPrincipalAttribute: who}
	}
	namespace := i.namespace
	switch {
	case namespace == "":
		namespace = who.Namespace
	case who.Namespace != "" && who.Namespace != namespace:
		// A run never stores in one namespace while acting for a caller in
		// another: refuse it here, before any task exists.
		return ctx, nil, fmt.Errorf("%w: principal belongs to another namespace", a2a.ErrUnauthorized)
	}
	call.User = a2asrv.NewAuthenticatedUser(a2aNamespaceOrDefault(namespace), attributes)
	return ctx, nil, nil
}

// a2aNamespace is the namespace the request's interceptor settled on, carried
// as the A2A user's name.
func a2aNamespace(user *a2asrv.User) string {
	if user == nil {
		return a2aNamespaceOrDefault("")
	}
	return a2aNamespaceOrDefault(user.Name)
}

func a2aNamespaceOrDefault(namespace string) string {
	if namespace == "" {
		return "default"
	}
	return namespace
}

// a2aPrincipal is the principal the request's interceptor resolved.
func a2aPrincipal(user *a2asrv.User) Principal {
	if user == nil {
		return Principal{Namespace: a2aNamespace(nil)}
	}
	who, _ := user.Attributes[a2aPrincipalAttribute].(Principal)
	who = who.Clone()
	// The interceptor settled the namespace into the user's name, which also
	// survives where the attribute does not (a2a-go's context codec).
	who.Namespace = a2aNamespace(user)
	return who
}
