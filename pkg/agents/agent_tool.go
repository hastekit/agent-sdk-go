package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/bytedance/sonic"
	"github.com/google/uuid"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
)

type SubAgentContextMode string

const (
	SubAgentContextModeNone     SubAgentContextMode = "None"
	SubAgentContextModeIsolated SubAgentContextMode = "Isolated"
)

// SelfSpawnOptions shape the tool AgentOptions.SelfSpawn gives an agent.
type SelfSpawnOptions struct {
	// ToolName is what the model calls the tool. Empty is
	// DefaultSelfSpawnToolName.
	ToolName string

	// Description tells the model when to use it. Empty is
	// SelfSpawnDescription.
	Description string

	// ContextMode is SubAgentContextModeNone, the default, where each call
	// starts a fresh copy unless the model passes back an earlier copy's
	// thread id to continue it; or SubAgentContextModeIsolated, which keeps
	// one copy per calling thread, continued by every call.
	ContextMode SubAgentContextMode

	// Async makes calls not wait for the copy: its answer arrives as a
	// message of its own when it is done (see NewAsyncAgentTool).
	Async bool
}

// DefaultSelfSpawnToolName is the self-spawn tool's name unless
// SelfSpawnOptions.ToolName says otherwise.
const DefaultSelfSpawnToolName = "spawn_self"

// SelfSpawnDescription is what the model is told of a tool that spawns a copy
// of the agent calling it, unless it is told otherwise.
const SelfSpawnDescription = "Hand a self-contained task to a fresh copy of yourself, with your instructions and tools. " +
	"It starts without this conversation, so the message must say everything it needs; its answer comes back to you. " +
	"Use it to work on independent parts of a task in parallel, or to keep a long side investigation out of this conversation."

// newSelfSpawnTool is the tool AgentOptions.SelfSpawn gives agent.
func newSelfSpawnTool(agent *Agent, spec SelfSpawnOptions) Tool {
	name := spec.ToolName
	if name == "" {
		name = DefaultSelfSpawnToolName
	}
	description := spec.Description
	if description == "" {
		description = SelfSpawnDescription
	}
	mode := spec.ContextMode
	if mode == "" {
		mode = SubAgentContextModeNone
	}
	opts := []AgentToolOption{TopLevelOnly, func(t *AgentTool) { t.selfSpawn = true }}
	if spec.Async {
		return NewAsyncAgentTool(name, description, agent, mode, opts...)
	}
	return NewAgentTool(name, description, agent, mode, opts...)
}

// spawnsSelf reports whether tool is one AgentOptions.SelfSpawn added.
func spawnsSelf(tool Tool) bool {
	switch t := tool.(type) {
	case *AgentTool:
		return t.selfSpawn
	case *AsyncAgentTool:
		return t.selfSpawn
	}
	return false
}

// AgentTool lets a model hand a message to another agent, which works on it in
// a thread of its own: hidden, parented to the calling thread, in the calling
// thread's group, and sharing its session. In SubAgentContextModeNone the model passes
// a thread_id back to follow up in the same thread; in
// SubAgentContextModeIsolated each calling thread keeps one sub-agent thread.
//
// Whether the caller waits is fixed by the constructor, not chosen by the
// model. With NewAgentTool it waits: the sub-agent's answer is the tool's
// result, and a sub-agent that stops for approval stops the caller with it.
// With NewAsyncAgentTool it does not: the tool answers at once with the
// sub-agent's thread id, the sub-agent works in parallel, and its final answer
// is delivered to the calling thread when it is done — into the run still
// going, or as a new run. An async sub-agent cannot stop for approval or
// input, as nobody is waiting on it to answer; one that pauses reports so as
// its answer.
//
// Either way, a follow-up to a sub-agent still working on an async task is
// steered into that task: it joins the run at its next step, and the task's
// answer covers it.
type AgentTool struct {
	*BaseTool
	agent          *Agent
	contextMode    SubAgentContextMode
	withoutTracing bool
	async          bool
	topLevelOnly   bool
	selfSpawn      bool
}

// AsyncAgentTool is an AgentTool whose calls do not wait for the sub-agent.
// It is the one that can be waited on in the background, which is what a
// runtime looks for to keep the wait alive past the call.
type AsyncAgentTool struct {
	*AgentTool
}

var (
	_ BackgroundTool = (*AsyncAgentTool)(nil)
	_ SubAgentTool   = (*AgentTool)(nil)
	_ SubAgentTool   = (*AsyncAgentTool)(nil)
)

// SubAgent marks the tool as a sub-agent's, waited on or not, so durable
// runtimes run its calls in steps fit for an agent's run.
func (t *AgentTool) SubAgent() {}

type agentToolArgument struct {
	Message  string `json:"message"`
	ThreadID string `json:"thread_id"`
}

type AgentToolOption func(*AgentTool)

func WithoutTracing(t *AgentTool) {
	t.withoutTracing = true
}

// TopLevelOnly offers the tool only in runs that are not themselves a
// sub-agent's (see BaseTool.TopLevelOnly). The tool AgentOptions.SelfSpawn
// adds has it, so a copy cannot spawn copies of its own.
func TopLevelOnly(t *AgentTool) {
	t.topLevelOnly = true
}

// withAsync makes calls not wait for the sub-agent's answer.
func withAsync() AgentToolOption {
	return func(t *AgentTool) { t.async = true }
}

// NewAgentTool hands the model's message to agent and waits for its answer.
func NewAgentTool(name string, description string, agent *Agent, contextMode SubAgentContextMode, opts ...AgentToolOption) *AgentTool {
	return newAgentTool(name, description, agent, contextMode, opts...)
}

// NewAsyncAgentTool hands the model's message to agent and returns at once;
// the agent's answer is delivered to the calling thread when it is done.
func NewAsyncAgentTool(name string, description string, agent *Agent, contextMode SubAgentContextMode, opts ...AgentToolOption) *AsyncAgentTool {
	return &AsyncAgentTool{AgentTool: newAgentTool(name, description, agent, contextMode, append(opts, withAsync())...)}
}

func newAgentTool(name string, description string, agent *Agent, contextMode SubAgentContextMode, opts ...AgentToolOption) *AgentTool {
	at := &AgentTool{agent: agent, contextMode: contextMode}
	for _, opt := range opts {
		opt(at)
	}

	properties := map[string]any{
		"message": map[string]any{
			"type":        "string",
			"description": "Message for the agent",
		},
	}
	if contextMode == SubAgentContextModeNone {
		properties["thread_id"] = map[string]any{
			"type":        "string",
			"description": "Thread ID for the agent conversation. Leave empty to start a new conversation.",
		}
	}
	at.BaseTool = &BaseTool{ToolUnion: responses.ToolUnion{OfFunction: &responses.FunctionTool{
		Name:        name,
		Description: utils.Ptr(description),
		Parameters: map[string]any{
			"type":                 "object",
			"required":             []string{"message"},
			"properties":           properties,
			"additionalProperties": false,
		},
	}}, TopLevelOnly: at.topLevelOnly}
	return at
}

// Execute runs the inner agent. When params.ShouldResume is set,
// continues a previously paused call instead of starting a fresh
// one — recovers the inner thread id and prior AgentOutput from
// params.State (written on the earlier pause), then re-enters the
// inner agent with params.ResumeMessages (typically a single
// FunctionCallInterruptResolutionMessage). Otherwise, parses the LLM's
// arguments, picks/derives a thread id per contextMode, and either starts
// the inner agent in the background (async) or runs it to its answer.
//
// A waited-on result is shaped by responseFromResult: a paused inner
// re-emits its Interrupts (and refreshes the saved state entries on
// params.State for the next resume); a completed inner produces the outer
// call's FunctionCallOutputMessage so the outer history regains its
// function_call ↔ function_call_output pair.
func (t *AgentTool) Execute(ctx context.Context, params *ToolCall) (*ToolCallResponse, error) {
	if params.ShouldResume {
		return t.resume(ctx, params)
	}

	var args agentToolArgument
	if err := sonic.Unmarshal([]byte(params.Arguments), &args); err != nil {
		return nil, err
	}

	// An async call's id is fixed by the call, so a retried call starts the
	// same task; a new thread takes it as its id too.
	newThreadID := uuid.NewString()
	if t.async {
		newThreadID = callDerivedID(params)
	}

	threadID, existing := t.threadFor(params, args, newThreadID)
	if existing {
		steered, err := t.steer(ctx, params, threadID, args.Message)
		if err != nil || steered != nil {
			return steered, err
		}
	}

	if t.async {
		return t.start(params, args.Message, threadID)
	}

	return t.run(ctx, params, t.input(params, threadID, "", history.Message{
		SenderID: params.AgentName,
		Messages: []responses.InputMessageUnion{userText(args.Message)},
	}))
}

// threadFor is the thread a call goes to, and whether it is one already
// started.
func (t *AgentTool) threadFor(params *ToolCall, args agentToolArgument, newThreadID string) (string, bool) {
	switch {
	case t.contextMode == SubAgentContextModeIsolated && params.ToolState(t.getSubAgentThreadIdStateKey()) != "":
		return params.ToolState(t.getSubAgentThreadIdStateKey()), true
	case t.contextMode == SubAgentContextModeNone && args.ThreadID != "":
		return args.ThreadID, true
	}
	return newThreadID, false
}

// resume continues a waited-on call whose sub-agent paused.
func (t *AgentTool) resume(ctx context.Context, params *ToolCall) (*ToolCallResponse, error) {
	if params.RunState == nil {
		return nil, fmt.Errorf("agent_tool: cannot resume — params.RunState missing")
	}

	runStateRaw := params.ToolState(t.getRunStateKey(params.ID))
	if runStateRaw == "" {
		return nil, fmt.Errorf("agent_tool: cannot resume — saved run state missing for tool call %s", params.ID)
	}
	var savedResult AgentOutput
	if err := sonic.Unmarshal([]byte(runStateRaw), &savedResult); err != nil {
		return nil, fmt.Errorf("agent_tool: malformed saved run state: %w", err)
	}
	if savedResult.RunID == "" {
		return nil, fmt.Errorf("agent_tool: saved run state has empty RunID for tool call %s", params.ID)
	}

	savedThreadId := params.ToolState(t.getResumeThreadIdStateKey(params.ID))
	if savedThreadId == "" {
		return nil, fmt.Errorf("agent_tool: cannot resume — thread id missing for tool call %s", params.ID)
	}

	return t.run(ctx, params, t.input(params, savedThreadId, savedResult.RunID, history.Message{
		SenderID: params.AgentName,
		Messages: params.ResumeMessages,
	}))
}

// input is the sub-agent's run: in the caller's namespace and group (a
// routine's, say), parented to the calling thread — the one link between the
// two — hidden from listing UIs, and sharing the caller's session for its
// attachments and sandbox (not its history).
func (t *AgentTool) input(params *ToolCall, threadID, previousRunID string, message history.Message) *AgentInput {
	return &AgentInput{
		Namespace:      params.Namespace,
		GroupID:        params.GroupID,
		ParentThreadID: params.ThreadID,
		Hidden:         true,
		ThreadID:       threadID,
		PreviousRunID:  previousRunID,
		Message:        message,
		ConversationID: params.ConversationID,
		Principal:      params.Principal,
		Context:        params.Context,
		// The same request's props, and the app's state as the caller sees it.
		// The sub-agent's RunState is its own thread's; the caller keeps only
		// its records of the sub-agent, in its ToolState.
		ForwardedProps: params.ForwardedProps,
		AppState:       params.AppState,
	}
}

// run runs the sub-agent to its answer, which is the call's result.
//
// The call's ctx ends when the caller's run is stopped, and that stops the
// sub-agent's run too. The sub-agent runs on a ctx that is never cancelled,
// so it ends as a stopped run does rather than dying mid-save.
func (t *AgentTool) run(ctx context.Context, params *ToolCall, input *AgentInput) (*ToolCallResponse, error) {
	if input.StreamID == "" {
		input.StreamID = uuid.NewString()
	}
	if broker := t.agent.StreamBroker(); broker != nil {
		stopWatch := context.AfterFunc(ctx, func() {
			stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = broker.Stop(stopCtx, input.StreamID)
		})
		defer stopWatch()
	}
	runCtx := context.WithoutCancel(ctx)

	var result *AgentOutput
	var err error
	if t.withoutTracing {
		result, err = t.agent.ExecuteWithoutTrace(runCtx, input)
	} else {
		var handle *AgentHandle
		if handle, err = t.agent.Execute(runCtx, input); err == nil {
			// The parent agent reports tool output, not chunks. Result drains
			// the sub-agent's chunk stream and returns the aggregated output.
			result, err = handle.Result()
		}
	}
	// A sub-agent that ended because its caller was stopped was cancelled,
	// whatever it answered.
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}

	return t.responseFromResult(params, result, input.ThreadID)
}

// agentTaskPayload travels from an async call to AwaitTask, which under a
// durable runtime runs in another process.
type agentTaskPayload struct {
	ThreadID  string `json:"thread_id"`
	MessageID string `json:"message_id"`
	SenderID  string `json:"sender_id"`
	Message   string `json:"message"`
}

// start answers an async call at once and leaves the task for AwaitTask.
func (t *AgentTool) start(params *ToolCall, message, threadID string) (*ToolCallResponse, error) {
	taskID := callDerivedID(params)
	payload, err := json.Marshal(agentTaskPayload{ThreadID: threadID, MessageID: taskID, SenderID: params.AgentName, Message: message})
	if err != nil {
		return nil, err
	}
	text := t.withThreadID(fmt.Sprintf("Started %s. It is working in the background; its answer will arrive on its own when it is done, so carry on rather than waiting.", t.agent.Name), threadID)
	return &ToolCallResponse{
		FunctionCallOutputMessage: &responses.FunctionCallOutputMessage{
			ID:     params.ID,
			CallID: params.CallID,
			Output: responses.FunctionCallOutputContentUnion{OfString: utils.Ptr(text)},
		},
		ToolStateUpdates:  map[string]string{t.getSubAgentThreadIdStateKey(): threadID},
		TaskID:            taskID,
		TaskPayload:       payload,
		TaskAgentThreadID: threadID,
	}, nil
}

// AwaitTask runs an async call's sub-agent thread to its end and reports its
// answer.
func (t *AsyncAgentTool) AwaitTask(ctx context.Context, task BackgroundTaskRef, _ ProgressReporter) (BackgroundResult, error) {
	var payload agentTaskPayload
	if err := json.Unmarshal(task.Payload, &payload); err != nil {
		return BackgroundResult{}, fmt.Errorf("agent task %s: reading its payload: %w", task.TaskID, err)
	}

	// The sub-agent gets what a sync one would: the caller's principal, turn
	// context, forwarded props and app state, as they were when it started.
	input := t.input(&ToolCall{Namespace: task.Namespace, ThreadID: task.ThreadID, GroupID: task.GroupID, ConversationID: task.ConversationID,
		Principal: task.Principal, Context: task.Context, ForwardedProps: task.ForwardedProps, AppState: task.AppState}, payload.ThreadID, "", history.Message{
		ID:       payload.MessageID,
		SenderID: payload.SenderID,
		Messages: []responses.InputMessageUnion{userText(payload.Message)},
	})
	// The thread's own channel, so a client can rejoin it and a second
	// message cannot start a second run on it.
	input.StreamID = StreamIDForThread(task.Namespace, payload.ThreadID)

	// Safe to retry: a wait retried after its worker died finds the turn the
	// first attempt started instead of starting it again. A follow-up that
	// raced past Execute's check joins the run already going.
	outcome, err := RunAgentTask(ctx, t.agent, input)
	if err != nil {
		return BackgroundResult{}, fmt.Errorf("agent task %s: %w", task.TaskID, err)
	}
	if outcome.Joined {
		return BackgroundResult{Output: BackgroundText(t.withThreadID(
			"The agent was still working, so this message was added to its current task; its answer to that task will cover it.", payload.ThreadID))}, nil
	}
	result := outcome.Output
	if result != nil && result.Status == agentstate.RunStatusPaused {
		return BackgroundResult{Output: BackgroundText(t.withThreadID(
			"The agent stopped to ask for approval or input, which cannot be given to an agent working in the background, so its task is unfinished.", payload.ThreadID))}, nil
	}
	return BackgroundResult{Output: BackgroundText(t.withThreadID(agentOutputText(result), payload.ThreadID))}, nil
}

// steer folds a follow-up into the run already going on the sub-agent's
// thread, as a user's message joins a busy conversation: the run takes it at
// its next step, and the answer its task delivers covers it. It answers nil
// when no run is going there.
//
// A run that ends between the check and the enqueue leaves the message on the
// thread's queue for its next turn rather than starting one on a guess.
func (t *AgentTool) steer(ctx context.Context, params *ToolCall, threadID, message string) (*ToolCallResponse, error) {
	// Get the stream broker
	broker := t.agent.StreamBroker()
	if broker == nil {
		return nil, nil
	}

	// Get the idempotent stream id for the thread
	stream := StreamIDForThread(params.Namespace, threadID)

	// Check if the stream is active
	active, err := broker.IsActive(ctx, stream)
	if err != nil {
		return nil, fmt.Errorf("check the agent on thread %s: %w", threadID, err)
	}

	// If not return early
	if !active {
		return nil, nil
	}

	// If it is active, try to enqueue the message for steering
	if err := broker.EnqueueMessage(ctx, stream, history.Message{
		ID:       callDerivedID(params),
		SenderID: params.AgentName,
		Messages: []responses.InputMessageUnion{userText(message)},
	}); err != nil {
		return nil, fmt.Errorf("send to the agent on thread %s: %w", threadID, err)
	}

	text := t.withThreadID(fmt.Sprintf("%s is still working on its current task, so this message was added to it; the answer to that task will arrive on its own and cover it.", t.agent.Name), threadID)

	return &ToolCallResponse{
		FunctionCallOutputMessage: &responses.FunctionCallOutputMessage{
			ID:     params.ID,
			CallID: params.CallID,
			Output: responses.FunctionCallOutputContentUnion{OfString: utils.Ptr(text)},
		},
		ToolStateUpdates: map[string]string{t.getSubAgentThreadIdStateKey(): threadID},
	}, nil
}

// responseFromResult shapes an inner AgentOutput into the outer
// ToolCallResponse. Shared between Execute and Resume so the two
// paths stay in lockstep on shape, state-key naming, and the
// pause-vs-completion branch.
func (t *AgentTool) responseFromResult(params *ToolCall, result *AgentOutput, threadId string) (*ToolCallResponse, error) {
	if result != nil && result.Status == agentstate.RunStatusPaused {
		resultBuf, err := sonic.Marshal(result)
		if err != nil {
			return nil, err
		}
		return &ToolCallResponse{
			ToolStateUpdates: map[string]string{
				t.getResumeThreadIdStateKey(params.ID): threadId,
				t.getRunStateKey(params.ID):            string(resultBuf),
			},
			Interrupts: result.Interrupts,
		}, nil
	}

	return &ToolCallResponse{
		FunctionCallOutputMessage: &responses.FunctionCallOutputMessage{
			ID:     params.ID,
			CallID: params.CallID,
			Output: responses.FunctionCallOutputContentUnion{
				OfString: utils.Ptr(t.withThreadID(agentOutputText(result), threadId)),
			},
		},
		ToolStateUpdates: map[string]string{
			t.getSubAgentThreadIdStateKey(): threadId,
		},
	}, nil
}

// withThreadID adds the thread id where the model can send a follow-up to it.
func (t *AgentTool) withThreadID(text, threadID string) string {
	if t.contextMode != SubAgentContextModeNone {
		return text
	}
	return text + fmt.Sprintf("\n---\nThread ID: %s", threadID)
}

func (t *AgentTool) getSubAgentThreadIdStateKey() string {
	return fmt.Sprintf("sub_agent_thread_id/%s", t.agent.Name)
}

func (t *AgentTool) getResumeThreadIdStateKey(toolCallId string) string {
	return fmt.Sprintf("resume_thread_id/%s/%s", t.agent.Name, toolCallId)
}

func (t *AgentTool) getRunStateKey(toolCallId string) string {
	return fmt.Sprintf("run_state/%s/%s", t.agent.Name, toolCallId)
}

func userText(text string) responses.InputMessageUnion {
	return responses.InputMessageUnion{OfEasyInput: &responses.EasyMessage{
		Role:    constants.RoleUser,
		Content: responses.EasyInputContentUnion{OfString: &text},
	}}
}

// agentOutputText is the sub-agent's answer: the text of its output.
func agentOutputText(result *AgentOutput) string {
	var data strings.Builder
	if result == nil {
		return ""
	}
	for _, out := range result.Output {
		if out.OfOutputMessage != nil {
			for _, content := range *out.OfOutputMessage.Content {
				if content.OfOutputText != nil {
					data.WriteString(content.OfOutputText.Text)
				}
			}
		}

		if out.OfEasyInput != nil {
			if out.OfEasyInput.Content.OfString != nil {
				data.WriteString(*out.OfEasyInput.Content.OfString)
			}
			for _, message := range out.OfEasyInput.Content.OfInputMessageList {
				if message.OfOutputText != nil {
					data.WriteString(message.OfOutputText.Text)
				}
			}
		}
	}
	return data.String()
}

// callDerivedID is an id fixed by the calling thread and tool call, so a
// retried call reuses it.
func callDerivedID(call *ToolCall) string {
	callID := call.CallID
	if callID == "" {
		callID = call.ID
	}
	if callID == "" {
		return uuid.NewString()
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(call.Namespace+"\x00"+call.ThreadID+"\x00"+callID)).String()
}
