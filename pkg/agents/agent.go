package agents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/bytedance/sonic"
	"github.com/google/uuid"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

var (
	tracer = otel.Tracer("Agent")
)

type Agent struct {
	Name                 string
	output               map[string]any
	history              *history.CommonConversationManager
	instruction          SystemPromptProvider
	tools                []Tool
	mcpClient            MCPClient
	llm                  LLM
	parameters           responses.Parameters
	runtime              Runtime
	maxLoops             int
	streamBroker         StreamBroker
	handoffs             []*Handoff
	toolExecutor         ToolExecutor
	durableStep          DurableStep
	stickyHandoff        bool
	singleTurn           bool
	modelCallMiddlewares []ModelCallMiddleware
	// callerMiddlewares wrap the run's calls outside its loop: the agent's
	// own, without the loop's stop and timestamp wraps.
	callerMiddlewares []ModelCallMiddleware
	skillClient       SkillClient
	clientTools       ClientToolOptions
	codeMode          *CodeModeOptions

	// background waits on the tasks this agent's tools start, and is nil where
	// nothing can wait — see BackgroundRunner and ErrBackgroundUnsupported.
	background BackgroundRunner

	// options is what this agent was built from, kept so that a change made
	// after construction reaches whoever else holds them.
	//
	// A durable runtime does: it registers the options and rebuilds the agent
	// from them inside the workflow, so an edge added to the agent alone would
	// exist in this process and nowhere else. See AddHandoffs.
	options *AgentOptions
}

type AgentOptions struct {
	History     *history.CommonConversationManager
	Instruction SystemPromptProvider
	Parameters  responses.Parameters

	Name     string
	LLM      llm.Provider
	Output   map[string]any
	Tools    []Tool
	Handoffs []*Handoff

	// SkillClient lists the agent's skills once per run, hands out the skill
	// tools the enabled ones share and the prompt's hint on reading them.
	// skills.NewClient reads a skills.Store; durable runtimes wrap the client
	// to journal listings and tool calls.
	SkillClient SkillClient
	// ClientTools configures how runs wait for tools the client runs itself.
	ClientTools   ClientToolOptions
	MCPClient     MCPClient
	Runtime       Runtime
	MaxLoops      *int
	ToolExecutor  ToolExecutor
	StreamBroker  StreamBroker
	DurableStep   DurableStep
	StickyHandoff bool

	// Middlewares wrap tool/model calls, history LoadMessages/SaveMessages,
	// and prompt GetPrompt. Embed NoopMiddleware to override selected methods.
	// The first registered is outermost. Each chain executes inside the same
	// activity or run step as its underlying operation, never around a durable
	// proxy. Middleware may run again if that execution step retries.
	Middlewares []Middleware

	// BackgroundRunner waits on the tasks this agent's tools start. A durable
	// runtime supplies its own, since a goroutine there would end with the
	// activity or step that opened it. Left nil, a local agent gets an
	// in-process one and a durable agent gets none — see BackgroundRunner.
	BackgroundRunner BackgroundRunner

	// SelfSpawn, when set, gives the agent a tool that hands a self-contained
	// task to a fresh copy of itself: the same agent, on a hidden thread of its
	// own parented to the calling one, sharing its session (attachments and
	// sandbox) but not its conversation. The zero value is a usable default.
	//
	// The tool is offered only in top-level runs (see BaseTool.TopLevelOnly),
	// so a copy cannot spawn copies, and neither can the agent while it runs
	// as another agent's sub-agent.
	//
	// NewAgent adds the tool to Tools as well as to the agent, as durable
	// runtimes register the agent from these options.
	SelfSpawn *SelfSpawnOptions

	// CodeMode, when set, has the model call tools by writing code that calls
	// them, rather than one at a time. See CodeModeOptions.
	CodeMode *CodeModeOptions

	// SingleTurn ends the run as soon as the model has responded, before any
	// tool is executed. The returned AgentOutput carries exactly what the model
	// emitted — assistant text and/or tool calls — with status completed.
	//
	// This is for evaluating a single decision rather than an outcome: offline
	// single-turn evals score "given this conversation, what does the model do
	// next?", where executing the tool (or faking its result) would replace the
	// thing under test with an improvised continuation.
	//
	// Note this is not the same as MaxLoops=1, which still executes the first
	// round of tools and then fails the run with "exceeded maximum loops".
	SingleTurn bool
}

func NewAgent(opts *AgentOptions) *Agent {
	maxLoops := 50
	if opts.MaxLoops != nil && *opts.MaxLoops > 0 {
		maxLoops = *opts.MaxLoops
	}

	if opts.Output != nil {
		format := map[string]any{
			"type":   "json_schema",
			"name":   "structured_output",
			"strict": false,
			"schema": opts.Output,
		}
		opts.Parameters.Text = &responses.TextFormat{
			Format: format,
		}
	}

	if opts.History == nil {
		opts.History = history.NewConversationManager(history.NewInMemoryConversationPersistence())
	}

	durableStep := opts.DurableStep
	if durableStep == nil {
		durableStep = localDurableStep{}
	}

	toolExecutor := opts.ToolExecutor
	if toolExecutor == nil {
		toolExecutor = &DefaultToolExecutor{}
	}

	streamBroker := opts.StreamBroker
	if streamBroker == nil {
		streamBroker = streambroker.NewMemoryStreamBroker()
	}

	// Hand the executor the same broker the loop uses, so it can watch the
	// stop flag. Executors with no such need don't implement this.
	if aware, ok := toolExecutor.(BrokerAwareToolExecutor); ok {
		toolExecutor = aware.WithStreamBroker(streamBroker)
	}

	// Hand the executor the tool-call side, since running those around each
	// call is its job. Only when the agent was given some: an executor built
	// with middlewares of its own keeps them rather than having them cleared.
	if aware, ok := toolExecutor.(MiddlewareAwareToolExecutor); ok && len(opts.Middlewares) > 0 {
		toolExecutor = aware.WithToolCallMiddlewares(ToolCallMiddlewaresOf(opts.Middlewares))
	}

	modelMiddlewares := ModelCallMiddlewaresOf(opts.Middlewares)
	if opts.DurableStep == nil {
		// Durable adapters install stop middleware inside the provider step.
		modelMiddlewares = append([]ModelCallMiddleware{StopMiddleware{Watcher: StopWatcherFrom(streamBroker)}, TimestampMiddleware{}}, modelMiddlewares...)
	}

	conversationHistory := opts.History
	instruction := opts.Instruction
	if opts.DurableStep == nil && len(opts.Middlewares) > 0 {
		// Copy the manager so agents sharing persistence keep their own chains.
		copy := *conversationHistory
		copy.ConversationPersistenceAdapter = WrapHistoryPersistence(copy.ConversationPersistenceAdapter, HistoryMiddlewaresOf(opts.Middlewares)...)
		conversationHistory = &copy
		instruction = WrapPromptProvider(instruction, PromptMiddlewaresOf(opts.Middlewares)...)
	}

	agent := &Agent{
		Name:                 opts.Name,
		output:               opts.Output,
		history:              conversationHistory,
		instruction:          instruction,
		tools:                slices.Clone(opts.Tools),
		skillClient:          opts.SkillClient,
		clientTools:          opts.ClientTools,
		codeMode:             opts.CodeMode,
		mcpClient:            opts.MCPClient,
		llm:                  &WrappedLLM{opts.LLM},
		parameters:           opts.Parameters,
		runtime:              opts.Runtime,
		maxLoops:             maxLoops,
		handoffs:             opts.Handoffs,
		toolExecutor:         toolExecutor,
		streamBroker:         streamBroker,
		durableStep:          durableStep,
		stickyHandoff:        opts.StickyHandoff,
		singleTurn:           opts.SingleTurn,
		modelCallMiddlewares: modelMiddlewares,
		callerMiddlewares:    ModelCallMiddlewaresOf(opts.Middlewares),
		options:              opts,
	}

	if opts.SelfSpawn != nil {
		// Replacing any an earlier NewAgent on these options added, which
		// would spawn that agent rather than this one.
		base := slices.DeleteFunc(slices.Clone(opts.Tools), spawnsSelf)
		tool := newSelfSpawnTool(agent, *opts.SelfSpawn)
		agent.tools = append(slices.Clone(base), tool)
		opts.Tools = append(base, tool)
	}

	// A runtime that can keep a wait alive past the call that started it says
	// so by supplying a BackgroundRunner. Otherwise only a process that owns
	// the whole run can hold one, in a goroutine: no runtime, or one that runs
	// in process. An agent left with neither fails a tool that tries, rather
	// than losing the task quietly.
	switch {
	case opts.BackgroundRunner != nil:
		agent.background = opts.BackgroundRunner
	case opts.DurableStep == nil && (opts.Runtime == nil || runsInProcess(opts.Runtime)):
		agent.background = newBackgroundSupervisor(agent)
	}

	return agent
}

// WithLLM returns a copy of the agent bound to a different LLM. It copies the
// struct wholesale rather than listing fields: this used to enumerate them,
// and a field added anywhere else was silently dropped here — the copy simply
// lost it, with nothing to fail until the behaviour went missing at runtime.
func (e *Agent) WithLLM(wrappedLLM LLM) *Agent {
	clone := *e
	clone.llm = wrappedLLM

	// The one field a wholesale copy gets wrong: the in-process supervisor
	// points back at the agent it delivers through, and left alone that stays
	// the agent this was copied from — which would answer a finished task with
	// the wrong model.
	if _, ok := clone.background.(*backgroundSupervisor); ok {
		clone.background = newBackgroundSupervisor(&clone)
	}

	// Likewise the self-spawn tool: the copy spawns copies of itself, not of
	// the agent it was copied from.
	if e.options != nil && e.options.SelfSpawn != nil {
		clone.tools = append(slices.DeleteFunc(slices.Clone(e.tools), spawnsSelf), newSelfSpawnTool(&clone, *e.options.SelfSpawn))
	}
	return &clone
}

// PrepareMCPTools delegates discovery and selection to the agent's configured MCP client.
func (e *Agent) PrepareMCPTools(ctx context.Context, in *AgentInput) ([]ConnectorStatus, []Tool, error) {
	if e.mcpClient == nil {
		return nil, nil, nil
	}

	return e.mcpClient.ListTools(ctx, in.Principal, in.MCP)
}

// AddHandoffs appends handoff edges to the agent after construction.
func (e *Agent) AddHandoffs(handoffs ...*Handoff) {
	e.handoffs = append(e.handoffs, handoffs...)

	// And on the options this agent was built from, because they are not only
	// this agent's. A durable runtime registers them and rebuilds the agent
	// from them inside the workflow — so an edge added here and nowhere else
	// works in this process and is missing from every durable run, with
	// nothing to say why.
	if e.options != nil {
		e.options.Handoffs = append(e.options.Handoffs, handoffs...)
	}
}

func (e *Agent) PrepareHandoffTools(ctx context.Context) []Tool {
	coreTools := []Tool{}

	if e.handoffs != nil && len(e.handoffs) > 0 {
		coreTools = append(coreTools, NewHandoffTool(&responses.ToolUnion{
			OfFunction: &responses.FunctionTool{
				Name:        "transfer_to_agent",
				Description: utils.Ptr("Transfer the conversation to another agent"),
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"agent_name": map[string]any{
							"type":        "string",
							"description": "Name of the target agent",
						},
					},
					"required": []string{"agent_name"},
				},
			},
		}))
	}

	return coreTools
}

func (e *Agent) GetRunID(ctx context.Context) string {
	return uuid.NewString()
}

// History returns the agent's conversation manager. Callers can use it
// to inspect stored conversations, e.g. listing threads when the
// persistence adapter implements history.ThreadLister.
func (e *Agent) History() *history.CommonConversationManager {
	return e.history
}

// MCPClient returns the agent's MCP client, or nil when it has none. Callers
// can use it to describe the agent's connectors, e.g. listing them without
// connecting when the client implements mcpclient.ServerLister.
func (e *Agent) MCPClient() MCPClient {
	return e.mcpClient
}

// Stop asks the run on streamID to stop — the same request
// AgentHandle.Stop makes, for callers that don't hold the handle.
//
// It goes to the broker, so with a shared broker any process holding this
// agent can stop a run streaming in another. Returning means the request
// was recorded, not that a run was there to receive it: stopping a
// finished run, or an unknown stream id, is not an error.
func (e *Agent) Stop(ctx context.Context, streamID string) error {
	return e.streamBroker.Stop(ctx, streamID)
}

// contextUsageChunk reports the run's current context token count.
func (e *Agent) contextUsageChunk(runID string, tokens int) *responses.ResponseChunk {
	return &responses.ResponseChunk{OfContextUsage: &responses.ChunkContextUsage[constants.ChunkTypeContextUsage]{
		RunID:     runID,
		AgentName: e.Name,
		Tokens:    tokens,
	}}
}

// StickyHandoff reports whether a new turn resumes in the specialist a prior
// turn ended in, rather than re-entering this agent.
//
// Exported for the same reason StreamBroker and History are: a durable runtime
// rebuilds the agent on the far side of a boundary, and something has to be
// able to check that what it rebuilt is what was configured.
func (e *Agent) StickyHandoff() bool {
	return e.stickyHandoff
}

// SingleTurn reports whether the run ends as soon as the model has responded,
// before any tool is executed.
func (e *Agent) SingleTurn() bool {
	return e.singleTurn
}

// StreamBroker returns the broker the agent streams through, for callers
// that need the run's channel directly — rejoining a stream in flight, or
// folding a turn into a live run (see RunClaimBroker).
func (e *Agent) StreamBroker() StreamBroker {
	return e.streamBroker
}

// ToolExecutor returns the executor the agent runs tool calls through — the
// one it was configured with, after the broker and the agent's tool call middlewares
// were injected into it.
func (e *Agent) ToolExecutor() ToolExecutor {
	return e.toolExecutor
}

type AgentInput struct {
	// GroupID groups new conversations within a namespace (for example a routine or project). Empty selects "default".
	GroupID string `json:"group_id,omitempty"`
	// ParentThreadID records the thread that started a new conversation. Empty
	// marks a user-started conversation; restored threads keep their own.
	ParentThreadID string `json:"parent_thread_id,omitempty"`
	// Hidden marks a new conversation as internal (a sub-agent's, say) so listing
	// UIs can skip it. Restored threads keep their own.
	Hidden bool `json:"hidden,omitempty"`
	// Skills disables user-owned skills by name for this execution, including resumes.
	Skills SkillSelection `json:"skills,omitempty"`
	MCP    MCPSelection   `json:"mcp,omitempty"`
	// ClientTools are tools the client runs itself for this execution,
	// including resumes. Server-side tools win name collisions.
	ClientTools []ClientToolDefinition `json:"client_tools,omitempty"`
	// RunID optionally identifies this execution. History generates one when omitted.
	RunID         string          `json:"run_id,omitempty"`
	ThreadID      string          `json:"thread_id"`
	PreviousRunID string          `json:"previous_run_id"`
	Message       history.Message `json:"messages"`

	// ForwardedProps is what the request passes along for this run only, such
	// as AG-UI's forwardedProps. Prompts and per-call MCP metadata read it as
	// {{ForwardedProps.x}}, and tool calls carry it. It is not saved.
	ForwardedProps map[string]any `json:"forwarded_props,omitempty"`
	// AppState seeds the application's state for the thread, over what earlier
	// runs left (see ConversationRunManager.AppState), such as AG-UI's state.
	AppState map[string]any `json:"app_state,omitempty"`

	// Context is what the turn tells the model about where it was sent from.
	// The agent renders it as a <context> block on the turn's user message,
	// except a background result's notice, and the run's tool calls carry it.
	// Sub-agents and the runs a background result wakes get the same.
	Context []ContextItem `json:"context,omitempty"`

	// Principal is who the run acts for. See Principal.
	Principal Principal `json:"principal,omitzero"`

	// StreamID is the broker channel used for streaming chunks and for
	// stop signaling. The runtime and the agent loop use it to publish
	// and to poll IsStopped. Execute generates one if empty.
	StreamID string `json:"stream_id,omitempty"`

	// ConversationID is the conversation shared by parent agents, sub-agents
	// and forked threads. When provided, it also seeds new conversation history.
	ConversationID string `json:"conversation_id,omitempty"`

	// owner is the agent the run entered at, set by ExecuteLocal.
	//
	// A handoff runs a specialist inside the run it was handed, on the same
	// input — so the agent executing the loop is not necessarily the one the
	// thread belongs to. Anything that outlives the run has to be settled
	// against the owner: its history is the conversation, its broker is the
	// stream, and it is where a later run has to enter for sticky handoff to
	// route back to the specialist.
	//
	// Unexported, and never serialized: a handoff is always in-process, even
	// inside a workflow, so this never has to survive a boundary.
	owner *Agent
}

// AgentOutput represents the result of agent execution
type AgentOutput struct {
	RunID      string                        `json:"run_id"`
	Status     agentstate.RunStatus          `json:"status"`
	Output     []responses.InputMessageUnion `json:"output"`
	Interrupts []responses.Interrupt         `json:"interrupts,omitempty"`
}

// ExecuteWithoutTrace dispatches to the configured runtime, falling back
// to the in-process loop when none is set. Runtime workflow handlers
// (Temporal, Restate) call this directly after constructing their proxy
// agent so it skips tracing setup.
func (e *Agent) ExecuteWithoutTrace(ctx context.Context, in *AgentInput) (*AgentOutput, error) {
	if e.runtime != nil {
		return e.runtime.Run(ctx, e, in)
	}
	return e.ExecuteLocal(ctx, in)
}

// ExecuteLocal runs the agent's state machine in the calling goroutine.
// LocalRuntime calls this inside its goroutine; ExecuteWithoutTrace calls
// it when no runtime is set.
//
// ExecuteLocal owns the broker stream's lifecycle: it closes the stream
// channel on return so subscribers terminate cleanly. Callers (Agent.Execute,
// the gateway's runtime workflows, etc.) don't need to call Close themselves.
func (e *Agent) ExecuteLocal(ctx context.Context, in *AgentInput) (output *AgentOutput, executionErr error) {
	// Whoever the run enters at owns it. Set before the sticky-handoff routing
	// below, so a run that resumes straight into a specialist still records the
	// agent it entered at rather than the one it ended up in.
	if in.owner == nil {
		in.owner = e
	}

	if e.streamBroker != nil && in.StreamID != "" {
		defer e.streamBroker.Close(context.Background(), in.StreamID)

		// Stop broker-owned liveness before applying replay retention.
		defer e.streamBroker.StartHeartbeat(ctx, in.StreamID)()
	}

	run, err := history.NewRun(ctx, e.history, in.Principal, in.ThreadID, in.PreviousRunID, history.WithGroupID(in.GroupID), history.WithParentThreadID(in.ParentThreadID), history.WithHidden(in.Hidden), history.WithRunID(in.RunID), history.WithDefaultConversationID(in.ConversationID), history.WithAgentName(in.owner.Name))
	if err != nil {
		return &AgentOutput{Status: agentstate.RunStatusError, RunID: ""}, err
	}

	// What the caller sends of the app's state lies over what earlier runs left.
	run.AppState = applyAppState(run.AppState, in.AppState)

	// Add the incoming message to the run, with what the turn tells the model.
	run.AddMessages(ctx, withContextBlock(in.Message, in.Context), history.AsInput())

	// A turn made only of tool outputs that answer nothing — a client tool's
	// result arriving after its run moved on — leaves the model nothing to
	// respond to, so the run ends without calling it.
	if run.OnlyStaleToolOutputs() {
		run.RunState.TransitionToComplete()
	}

	runId := run.GetRunID()

	// The thread's stored conversation wins. A caller's ConversationID only picks
	// the conversation of a new thread (WithDefaultConversationID above); a
	// thread with history keeps the one it is stored under, forks included,
	// and everything the run hands its middleware and tools has to agree with
	// what it saves.
	if id := run.GetConversationID(); id != "" {
		in.ConversationID = id
	}

	// Every record logged from here on says which run it belongs to.
	ctx = withRunLog(ctx, in.owner.Name, runId, in)
	started := time.Now()
	slog.InfoContext(ctx, "agent run started", slog.String("previous_run_id", in.PreviousRunID))
	defer func() { logRunEnd(ctx, output, executionErr, run.RunState.Usage, time.Since(started)) }()

	// The run's trace id comes from the ambient span (an externally-provided
	// invoke_agent span, or the surrounding workflow span) and is echoed in the
	// run.* chunks for client correlation.
	var traceid string
	if sc := trace.SpanFromContext(ctx).SpanContext(); sc.IsValid() {
		traceid = sc.TraceID().String()
	}
	run.RunState.TraceID = traceid

	// Make the conversation and its opening message visible before clients
	// receive run.created or the run feed's start event. SaveMessages uses the
	// history adapter, including its durable-runtime boundary, and subsequent
	// saves append to this same run.
	if err := run.SaveMessages(ctx); err != nil {
		return &AgentOutput{Status: agentstate.RunStatusError, RunID: runId}, err
	}

	// Emit run.created once (durable step: not resent on replay).
	//
	// The turn that opened the run goes out with it, and after it: a client
	// following the stream has to see the run begin before it can place
	// anything inside it.
	e.durableStep.Do(func() {
		e.runCreated(ctx, in.StreamID, runId, traceid)
		publishInputMessages(e.publisher(in.StreamID), in.Message)
		e.publishRunEvent(ctx, RunEventStarted, in, runId, run.GetGroupID())
	})

	// And its end, however it ends. In the defer rather than beside
	// run.completed, so a run that fails still tells a watcher it is over —
	// otherwise a browser badges the conversation as busy and never unbadges.
	//
	// Through the durable step like its opposite number: a workflow replays
	// this function from the top, and an unguarded publish here would announce
	// the same run finishing once per replay.
	defer func() {
		e.durableStep.Do(func() {
			e.publishRunEvent(context.WithoutCancel(ctx), RunEventFinished, in, runId, run.GetGroupID())
		})
	}()

	// Persist and publish terminal failures before the broker closes, including handoff failures.
	defer func() {
		if executionErr == nil {
			return
		}
		failureCtx := context.WithoutCancel(ctx)
		run.RunState.TransitionToError(executionErr)
		if saveErr := run.SaveMessages(failureCtx); saveErr != nil {
			executionErr = errors.Join(executionErr, fmt.Errorf("persist failed run: %w", saveErr))
		}
		e.durableStep.Do(func() {
			e.publisher(in.StreamID)(&responses.ResponseChunk{
				OfRunFailed: &responses.ChunkRun[constants.ChunkTypeRunFailed]{RunState: responses.ChunkRunData{
					Id:      run.GetRunID(),
					Object:  "run",
					Status:  "error",
					Error:   executionErr.Error(),
					Usage:   run.RunState.Usage,
					TraceID: run.RunState.TraceID,
				}},
			})
		})
	}()

	// Sticky handoff: if a prior turn on this thread ended inside a
	// specialist reached via handoff, resume there instead of
	// re-entering this root agent. LastAgentName was carried forward by
	// NewRun and hasn't been overwritten yet (GetMessages does that, and
	// it runs later inside the loop). Routing happens only here at the
	// top-level entry — never in ExecuteWithRun, which is also the
	// handoff target's own entry point.
	if e.stickyHandoff {
		if target := e.stickyHandoffTarget(run.RunState.LastAgentName); target != nil {
			slog.InfoContext(ctx, "run resumes in the agent it was handed off to", slog.String("to_agent", target.Name))
			return target.ExecuteWithRun(ctx, in, run)
		}
	}

	return e.ExecuteWithRun(ctx, in, run)
}

func (e *Agent) ExecuteWithRun(ctx context.Context, in *AgentInput, run *history.ConversationRunManager) (*AgentOutput, error) {
	publish := e.publisher(in.StreamID)

	// The run's conversation is the session: see ExecuteLocal.
	if id := run.GetConversationID(); id != "" {
		in.ConversationID = id
	}

	// Prepare handoffs
	handoffTools := e.PrepareHandoffTools(ctx)
	tools := append(slices.Clone(e.tools), handoffTools...)

	// Prepare skills
	tools, skills, skillHint, err := e.prepareSkills(ctx, in, tools)
	if err != nil {
		return &AgentOutput{Status: agentstate.RunStatusError, RunID: run.GetRunID()}, err
	}

	// Prepare MCP tools
	connectorStatus, mcpTools, err := e.PrepareMCPTools(ctx, in)
	if err != nil {
		return &AgentOutput{Status: agentstate.RunStatusError, RunID: run.GetRunID()}, err
	}
	tools = append(tools, mcpTools...)

	// Prepare client tools
	tools, err = e.prepareClientTools(ctx, in, tools)
	if err != nil {
		return &AgentOutput{Status: agentstate.RunStatusError, RunID: run.GetRunID()}, err
	}

	// A sub-agent's run is not offered the tools only a top-level run may
	// call, such as the one that spawns a copy of this agent. The parent
	// thread is the stored one on a restored thread, so a sub-agent's thread
	// resumed by whoever sends it a message is still one.
	if run.GetParentThreadID() != "" {
		tools = slices.DeleteFunc(tools, func(tool Tool) bool {
			descriptor := tool.GetToolDescriptor()
			return descriptor != nil && descriptor.TopLevelOnly
		})
	}

	// Move tools into code. After the filter above, so a script is not offered
	// a tool the run is not.
	tools, offeredDirectly, err := e.prepareCodeMode(ctx, tools, mcpTools)
	if err != nil {
		return &AgentOutput{Status: agentstate.RunStatusError, RunID: run.GetRunID()}, err
	}

	// Create tool schemas for input payload
	var toolDefs []responses.ToolUnion
	var deferredTools []Tool
	if len(tools) > 0 {
		// Collect deferred tools
		for _, coreTool := range tools {
			if descriptor := coreTool.GetToolDescriptor(); descriptor != nil && descriptor.Deferred {
				deferredTools = append(deferredTools, coreTool)
			}
		}

		// Add a search tool if any deferred tools are present
		if len(deferredTools) > 0 {
			tools = append(tools, NewToolSearchTool(deferredTools))
		}

		// Convert core tools to tool definitions
		toolDefs = make([]responses.ToolUnion, 0, len(tools)-len(deferredTools))
		for _, coreTool := range tools {
			// Skip deferred tools, and any that cannot describe themselves.
			descriptor := coreTool.GetToolDescriptor()
			if descriptor == nil || descriptor.Deferred {
				continue
			}
			// The code tool declares these itself.
			if !offeredDirectly(functionName(coreTool)) {
				continue
			}

			toolDefs = append(toolDefs, descriptor.ToolUnion)
		}
	}

	// Load run state from meta (in-memory, no DB call)
	runId := run.GetRunID()

	messageIDs := newMessageIDs(runId, in.Message.ID)

	// Get the prompt
	instruction := "You are a helpful assistant."
	if e.instruction != nil {
		// Project deferred tools into a JSON-serializable view so the
		// Dependencies struct survives Temporal's activity boundary.
		var deferredToolInfos []DeferredToolInfo
		if len(deferredTools) > 0 {
			deferredToolInfos = make([]DeferredToolInfo, 0, len(deferredTools))
			for _, dt := range deferredTools {
				descriptor := dt.GetToolDescriptor()
				if descriptor == nil || descriptor.ToolUnion.OfFunction == nil {
					continue
				}
				schema := descriptor.ToolUnion.OfFunction
				info := DeferredToolInfo{Name: schema.Name}
				if schema.Description != nil {
					info.Description = strings.SplitN(strings.TrimPrefix(*schema.Description, "\n"), "\n", 2)[0]
				}
				deferredToolInfos = append(deferredToolInfos, info)
			}
		}

		prompt, err := e.instruction.GetPrompt(ctx, &Dependencies{
			ForwardedProps: in.ForwardedProps,
			AppState:       maps.Clone(run.AppState),
			Context:        in.Context,
			Handoffs:       e.handoffs,
			DeferredTools:  deferredToolInfos,
			Skills:         skills,
			SkillHint:      skillHint,
			Connectors:     connectorStatus,
		})
		if err != nil {
			return &AgentOutput{Status: agentstate.RunStatusError, RunID: runId}, err
		}
		instruction = prompt
	}

	// Apply structured output format if configured
	parameters := e.parameters
	if e.output != nil {
		format := map[string]any{
			"type":   "json_schema",
			"name":   "structured_output",
			"strict": false,
			"schema": e.output,
		}
		parameters.Text = &responses.TextFormat{
			Format: format,
		}
	}

	finalOutput := []responses.InputMessageUnion{}

	// overflowAttempt counts context-overflow recoveries since the last model
	// call that fit.
	overflowAttempt := 0

	// Main loop - driven by state machine
	for run.RunState.LoopIteration < e.maxLoops {
		// Drain queued input messages from the broker.
		if in.StreamID != "" && e.streamBroker != nil && !run.RunState.IsComplete() {
			queued, _ := e.streamBroker.DrainMessages(context.Background(), in.StreamID)
			run.AddMessagesToQueue(ctx, queued)
		}

		// Honor an external stop signal at iteration boundaries.
		// The caller (typically via ExecuteAsync's handle.Stop) sets a
		// flag on the broker for in.StreamID; we transition cleanly to
		// completed so the StepComplete branch persists state and emits
		// the run.completed event.
		if in.StreamID != "" && e.streamBroker != nil && !run.RunState.IsComplete() {
			stopped, _ := e.streamBroker.IsStopped(context.Background(), in.StreamID)
			if stopped {
				slog.InfoContext(ctx, "run stopped by request", slog.Int("unanswered_tool_calls", len(run.RunState.PendingToolCalls)+len(run.RunState.ToolsAwaitingApproval)))
				// The LLM may have already requested tool calls that we never
				// got to execute (pending immediate calls, or calls parked
				// awaiting approval). Their function_call messages are already
				// in history, so completing now would leave them without a
				// matching function_call_output — every subsequent turn on this
				// thread would then fail the provider's "each tool call needs a
				// result" invariant. Emit a synthetic cancelled result for each
				// so history stays consistent.
				cancelledCalls := append([]responses.FunctionCallMessage{}, run.RunState.PendingToolCalls...)
				cancelledCalls = append(cancelledCalls, run.RunState.ToolsAwaitingApproval...)
				for _, tc := range cancelledCalls {
					result := toolResponse(tc, toolCancelledBeforeExec)

					// Publish once (durable step) so streaming clients don't see
					// a dangling tool call either.
					e.durableStep.Do(func() {
						publish(&responses.ResponseChunk{
							OfFunctionCallOutput: result.FunctionCallOutputMessage,
						})
					})

					toolResultMsg := []responses.InputMessageUnion{
						{OfFunctionCallOutput: result.FunctionCallOutputMessage},
					}
					run.AddMessages(ctx, messages.NewWithID(
						messageIDs.Next(), in.Message.SenderID, toolResultMsg))
					finalOutput = append(finalOutput, toolResultMsg...)
				}

				// The stop notice is streamed as well as stored, so a client
				// watching the run sees the turn end rather than finding out
				// on the next reload. These are the same three chunks the LLM
				// emits for a message, so every translator downstream already
				// knows what to do with them. The id comes from the run, which
				// keeps it stable when a durable runtime replays the loop —
				// and matches the id history hands back afterwards.
				cancelID := "msg_" + runId + "-cancelled"
				cancelMsg := responses.InputMessageUnion{
					OfInputMessage: &responses.InputMessage{
						ID:   cancelID,
						Role: constants.RoleAssistant,
						Content: responses.InputContent{
							{OfOutputText: &responses.OutputTextContent{Text: runCancelledNotice}},
						},
					},
				}

				e.durableStep.Do(func() {
					item := responses.ChunkOutputItemData{
						Type: "message",
						Id:   cancelID,
						Role: constants.RoleAssistant,
					}
					publish(&responses.ResponseChunk{
						OfOutputItemAdded: &responses.ChunkOutputItem[constants.ChunkTypeOutputItemAdded]{Item: item},
					})
					publish(&responses.ResponseChunk{
						OfOutputTextDelta: &responses.ChunkOutputText[constants.ChunkTypeOutputTextDelta]{
							ItemId: cancelID,
							Delta:  runCancelledNotice,
						},
					})
					publish(&responses.ResponseChunk{
						OfOutputItemDone: &responses.ChunkOutputItem[constants.ChunkTypeOutputItemDone]{Item: item},
					})
				})

				run.AddMessages(ctx, messages.NewWithID(
					messageIDs.Next(), in.Message.SenderID, []responses.InputMessageUnion{cancelMsg}))
				finalOutput = append(finalOutput, cancelMsg)
				run.RunState.ToolsAwaitingApproval = nil
				run.RunState.TransitionToComplete()
			}
		}

		switch run.RunState.NextStep() {

		case agentstate.StepCallLLM:
			// A summary made on the way is made for whom the run acts.
			convMessages, err := run.GetMessages(ctx, e.Name, in.Principal, summarizationObserver(ctx, e, publish, runId, summarizationAuto))
			if err != nil {
				return &AgentOutput{Status: agentstate.RunStatusError, RunID: runId}, err
			}

			// Anything that arrived while the run was working has just been
			// folded in. Reported here rather than where it was queued: it can
			// sit on the queue through several tool calls, and a client told
			// earlier would place it before work that in fact came first.
			if steered := run.TakeSteeredMessages(); len(steered) > 0 {
				slog.InfoContext(ctx, "run took in messages sent while it worked", slog.Int("messages", len(steered)))
				publishInputMessages(publish, steered...)
			}

			if reminder := budgetReminder(e.maxLoops - run.RunState.LoopIteration); reminder != nil {
				convMessages = append(convMessages, *reminder)
			}

			var activatedDeferredToolsDef []responses.ToolUnion
			if activated := run.RunState.ActivatedDeferredTools; len(activated) > 0 {
				for _, tool := range deferredTools {
					descriptor := tool.GetToolDescriptor()
					if descriptor == nil || descriptor.ToolUnion.OfFunction == nil {
						continue
					}
					if slices.Contains(activated, descriptor.ToolUnion.OfFunction.Name) {
						activatedDeferredToolsDef = append(activatedDeferredToolsDef, descriptor.ToolUnion)
					}
				}
			}

			request := &responses.Request{
				Instructions: utils.Ptr(instruction),
				Input: responses.InputUnion{
					OfInputMessageList: convMessages,
				},
				Tools:      append(toolDefs, activatedDeferredToolsDef...),
				Parameters: parameters,
			}

			// A wrap sees the call and the request. One that answers for the
			// model (an exhausted budget, say) returns the reply without
			// calling next, and the provider is never contacted.
			call := e.modelCall(in, runId, run)
			call.Model = request.Model
			resp, err := ExecuteModelCallWithMiddleware(ctx, e.modelCallMiddlewares, call, request, func(callCtx context.Context, call *ModelCall, prepared *responses.Request) (*responses.Response, error) {
				return e.llm.NewStreamingResponses(callCtx, call, prepared, publish)
			})
			if errors.Is(err, ErrModelCallStopped) {
				// Not a failure: the user stopped the run while the model was
				// still talking. Go back to the top of the loop, where the stop
				// check ends the run the same way it would have between
				// iterations — one cancellation path, not two.
				//
				// Whatever the model had said by then is dropped. It reached
				// the client as it streamed, but a stopped turn is recorded as
				// cancelled rather than as a half-answer the model never
				// finished and would be asked to continue from.
				continue
			}
			if llm.IsContextOverflow(err) && overflowAttempt < len(overflowKeepFractions) {
				// The prompt did not fit. Compact harder and ask again; the
				// refused call produced nothing, so nothing is undone.
				compacted, compactErr := e.compactAfterOverflow(ctx, run, in.Principal, publish, runId, &overflowAttempt)
				if compactErr != nil {
					return &AgentOutput{Status: agentstate.RunStatusError, RunID: runId}, compactErr
				}
				if compacted {
					continue
				}
			}
			if err != nil {
				return &AgentOutput{Status: agentstate.RunStatusError, RunID: runId}, err
			}
			overflowAttempt = 0
			if resp.Routing != nil && !resp.Routing.Pinned {
				if run.RunState.Routes == nil {
					run.RunState.Routes = map[string]responses.Routing{}
				}
				run.RunState.Routes[e.Name] = *resp.Routing
			}

			// Track the LLM's usage
			run.TrackUsage(resp.Usage)
			if resp.Usage != nil {
				publish(e.contextUsageChunk(runId, run.ContextTokens()))
			}

			// Convert output to input messages and add to history
			inputMsgs := []responses.InputMessageUnion{}
			for _, outMsg := range resp.Output {
				inputMsg, err := outMsg.AsInput()
				if err != nil {
					slog.ErrorContext(ctx, "output msg conversion failed", slog.Any("error", err))
					return &AgentOutput{Status: agentstate.RunStatusError, RunID: runId}, err
				}
				if inputMsg.OfReasoning != nil {
					// Its encrypted content is only valid at this provider;
					// the gateway drops it from requests to any other.
					inputMsg.OfReasoning.Provider = resp.Provider
				}
				inputMsgs = append(inputMsgs, inputMsg)
			}

			// AlreadyMeasured: TrackUsage above counted this reply against the
			// context window as part of the call's reported total, so
			// estimating it here would count it twice.
			reply := messages.NewWithID(messageIDs.Next(), e.Name, inputMsgs)
			reply.Generation = messages.GenerationOf(resp)
			// When the model call returned, as stamped inside its step. It is
			// a display nicety: a reply without a readable one is still the
			// model's answer, and joins the run at the run clock's time.
			if at, ok, stampErr := resp.CreatedAt(); stampErr != nil {
				slog.WarnContext(ctx, "unreadable created_at on a model reply", slog.Any("error", stampErr))
			} else if ok {
				reply.CreatedAt = at
			}
			run.AddMessages(ctx, reply, history.AlreadyMeasured())
			finalOutput = append(finalOutput, inputMsgs...)

			// Extract tool calls
			toolCalls := []responses.FunctionCallMessage{}
			for _, msg := range resp.Output {
				if msg.OfFunctionCall != nil {
					toolCalls = append(toolCalls, *msg.OfFunctionCall)
				}
			}

			if e.singleTurn {
				// Single turn: the model has responded, and that response — text
				// and/or tool calls, already in finalOutput — is the whole result.
				// Complete before any tool runs.
				run.RunState.TransitionToComplete()
			} else if len(toolCalls) == 0 {
				// No tools = done, unless a turn reached the queue while the model
				// was answering. Its sender has been told a run has it, and this
				// is the last run that can: the next one starts by clearing the
				// queue. So it goes round again, the same as after a tool call —
				// budget permitting, since running out of loops is a failure and
				// this run has otherwise succeeded. What comes after this look
				// waits for the next run.
				var queued []history.Message
				if in.StreamID != "" && e.streamBroker != nil && run.RunState.LoopIteration+1 < e.maxLoops {
					queued, _ = e.streamBroker.DrainOrFinish(context.Background(), in.StreamID)
				}
				if len(queued) > 0 {
					run.AddMessagesToQueue(ctx, queued)
					run.RunState.TransitionToLLM()
				} else {
					run.RunState.TransitionToComplete()
				}
			} else {
				// Partition tools by approval requirement
				needsApproval, immediate := partitionByApproval(tools, toolCalls)

				// Execute immediate tools first (if any), then handle approval
				if len(immediate) > 0 {
					for _, tc := range immediate {
						run.RunState.QueuedApprovals = append(run.RunState.QueuedApprovals, tc.CallID)
					}
					run.RunState.TransitionToExecuteTools(immediate)
					// Store tools needing approval for after immediate execution
					if len(needsApproval) > 0 {
						run.RunState.ToolsAwaitingApproval = needsApproval
					}
				} else if len(needsApproval) > 0 {
					// Only approval-required tools, no immediate ones
					run.RunState.TransitionToAwaitApproval(needsApproval)
				}
			}

		case agentstate.StepExecuteTools:
			// Execute pending tool calls
			var handoffFn func() (*AgentOutput, error)
			var executableToolCalls []ExecutableToolCall

			// Flatten nested tool calls
			pendingToolCalls := []responses.FunctionCallMessage{}
			seenPausedToolCalls := map[string]bool{}
			for _, toolCall := range run.RunState.PendingToolCalls {
				parentToolCallID, isNestedTool := run.RunState.PendingNestedToolCalls[toolCall.CallID]
				if isNestedTool {
					if _, ok := seenPausedToolCalls[parentToolCallID]; !ok {
						pendingToolCalls = append(pendingToolCalls, run.RunState.PausedToolCalls[parentToolCallID])
					}
					seenPausedToolCalls[parentToolCallID] = true
				} else {
					pendingToolCalls = append(pendingToolCalls, toolCall)
				}
			}

			toolResults := make([]*ToolCallResponse, len(pendingToolCalls))
			for i, toolCall := range pendingToolCalls {
				if rejected := slices.Contains(run.RunState.QueuedRejections, toolCall.CallID); rejected {
					toolResults[i] = toolResponse(toolCall, "User has declined the request to call this tool")
					continue
				}

				if approved := slices.Contains(run.RunState.QueuedApprovals, toolCall.CallID); !approved {
					run.RunState.ToolsAwaitingApproval = append(run.RunState.ToolsAwaitingApproval, toolCall)
					continue
				}

				if toolCall.Name == "transfer_to_agent" {
					var param map[string]any
					if err := sonic.Unmarshal([]byte(toolCall.Arguments), &param); err != nil {
						return &AgentOutput{Status: agentstate.RunStatusError, RunID: runId}, err
					}

					for _, handoff := range e.handoffs {
						if handoff.Name == param["agent_name"] {
							toolResults[i] = toolResponse(toolCall, "Transferred to agent")

							handoffFn = func() (*AgentOutput, error) {
								slog.InfoContext(ctx, "run handed off to another agent", slog.String("to_agent", handoff.Name))
								return handoff.Agent.ExecuteWithRun(ctx, in, run)
							}
							break
						}
					}

					if toolResults[i] == nil {
						toolResults[i] = toolResponse(toolCall, "Failed to transfer to agent. Target agent not found")
					}
				} else {
					// Regular tool: queued for the executor, which runs read-only batches in parallel
					tool := findTool(tools, toolCall.Name)
					if tool == nil && run.RunState.Interrupts[toolCall.CallID].Mode == responses.InterruptModeClientTool {
						// A client tool the run paused on, resumed by a request that
						// does not define it again (a result sent after a reload, an
						// approval answered elsewhere): the client's answer still
						// reaches it.
						tool = e.clientToolStandIn(toolCall.Name)
					}
					if tool == nil {
						slog.ErrorContext(ctx, "tool not found", slog.String("tool_name", toolCall.Name))
						toolResults[i] = toolResponse(toolCall, "Tool not found: "+toolCall.Name)
						continue
					}

					_, resuming := run.RunState.PausedToolCalls[toolCall.CallID]

					var resumeMessages []responses.InputMessageUnion
					if resuming {
						approvedInner, rejectedInner := run.RunState.CollectNestedApprovalsForParent(toolCall.CallID)
						if len(approvedInner) > 0 || len(rejectedInner) > 0 {
							resolutions := make([]responses.InterruptResolution, 0, len(approvedInner)+len(rejectedInner))
							for _, id := range approvedInner {
								// Prefer the resolution the user actually submitted
								// (it carries mode-specific Content, e.g. a filled
								// form for a data elicitation); fall back to a bare
								// approve for plain approvals.
								if res, ok := run.RunState.Resolutions[id]; ok {
									resolutions = append(resolutions, res)
								} else {
									resolutions = append(resolutions, responses.InterruptResolution{CallID: id, Action: responses.InterruptActionApprove})
								}
							}
							for _, id := range rejectedInner {
								resolutions = append(resolutions, responses.InterruptResolution{CallID: id, Action: responses.InterruptActionReject})
							}
							resumeMessages = []responses.InputMessageUnion{
								{
									OfFunctionCallInterruptResolution: &responses.FunctionCallInterruptResolutionMessage{
										Resolutions: resolutions,
									},
								},
							}
						}
					}

					executableToolCalls = append(executableToolCalls, ExecutableToolCall{
						Index:    i,
						ToolName: toolCall.Name,
						Tool:     tool,
						ToolCall: &ToolCall{
							FunctionCallMessage: &toolCall,
							AgentName:           e.Name,

							ConversationID: in.ConversationID,
							ThreadID:       in.ThreadID,
							GroupID:        run.GetGroupID(), // the calling thread's group, which threads this call starts join
							StreamID:       in.StreamID,
							ForwardedProps: in.ForwardedProps,
							Context:        in.Context,
							Principal:      in.Principal,
							AppState:       maps.Clone(run.AppState),
							RunState:       run.RunState.Clone(),
							ShouldResume:   resuming,
							ResumeMessages: resumeMessages,
							Progress:       e.progressReporter(in.StreamID, toolCall.CallID, toolCall.Name),
						},
					})
				}
			}

			// Execute tools. Calls the stop unwound come back flagged
			// cancelled; the loop keeps history consistent for those and
			// ends the run at the next boundary, where the journaled stop
			// check decides.
			if len(executableToolCalls) > 0 {
				results := e.toolExecutor.ExecuteAll(ctx, executableToolCalls)

				for j, pe := range executableToolCalls {
					result := results[j]
					switch {
					case result.Err == nil && result.Response != nil:
						toolResults[pe.Index] = result.Response

						// A task id means the tool answered now and is still
						// working. The run carries on; the outcome arrives
						// later as its own turn.
						if result.Response.TaskID != "" {
							if err := e.startBackgroundTask(ctx, in, runId, pe, result.Response, run.RunState); err != nil {
								return &AgentOutput{Status: agentstate.RunStatusError, RunID: runId}, err
							}
						}

						// If the tool response has interrupts process it
						if len(result.Response.Interrupts) > 0 {
							run.ProcessInterrupts(*pe.ToolCall.FunctionCallMessage, result.Response.Interrupts)
						}

					case result.Err != nil && ctx.Err() != nil:
						// The caller's context went away (not a user stop) —
						// abort the run.
						return &AgentOutput{Status: agentstate.RunStatusError, RunID: runId}, result.Err

					case result.Cancelled:
						// Record a synthetic result so the function_call
						// already in history keeps its matching output.
						slog.InfoContext(ctx, "tool execution cancelled by stop signal", slog.String("tool_name", pe.ToolCall.Name))
						toolResults[pe.Index] = toolResponse(*pe.ToolCall.FunctionCallMessage, toolCancelledDuringExec)

					case IsToolCallAborted(result.Err):
						// A middleware gave up on the run rather than refusing the
						// call. Reporting this to the model would be the
						// opposite of what it asked for: the run ends here,
						// leaving the function_call unanswered the same way a
						// cancelled context does.
						slog.ErrorContext(ctx, "tool call aborted by middleware", slog.String("tool_name", pe.ToolCall.Name), slog.Any("error", result.Err))
						return &AgentOutput{Status: agentstate.RunStatusError, RunID: runId}, result.Err

					case result.Err != nil:
						// Tool error — report to LLM as error result
						slog.ErrorContext(ctx, "tool execution failed", slog.String("tool_name", pe.ToolCall.Name), slog.Any("error", result.Err))
						toolResults[pe.Index] = toolResponse(*pe.ToolCall.FunctionCallMessage, fmt.Sprintf("Tool execution failed: %v", result.Err))

					default:
						// No response and no error — still needs an output to
						// keep the call/result pairing intact.
						slog.ErrorContext(ctx, "tool returned no response", slog.String("tool_name", pe.ToolCall.Name))
						toolResults[pe.Index] = toolResponse(*pe.ToolCall.FunctionCallMessage, "Tool execution failed: tool returned no response")
					}
				}
			}

			// Process all results in original order
			for _, toolResult := range toolResults {
				if toolResult == nil {
					continue
				}

				// The tool's records, the app's state, and the tools it made
				// available, for the rest of the run and the thread.
				run.RunState.ApplyToolState(toolResult.ToolStateUpdates)
				run.AppState = applyAppState(run.AppState, toolResult.AppStateUpdates)
				run.RunState.ActivateDeferredTools(toolResult.ActivatedDeferredTools...)

				// Tool had interrupts, don't count it as completed
				if len(toolResult.Interrupts) > 0 {
					continue
				}

				// Durable step: publish the tool output chunk once, not on
				// every replay.
				e.durableStep.Do(func() {
					publish(&responses.ResponseChunk{
						OfFunctionCallOutput: toolResult.FunctionCallOutputMessage,
					})
				})

				toolResultMsg := []responses.InputMessageUnion{
					{OfFunctionCallOutput: toolResult.FunctionCallOutputMessage},
				}

				resultBundle := messages.NewWithID(messageIDs.Next(), in.Message.SenderID, toolResultMsg)
				// When the tool call returned, as stamped inside its step; like
				// a reply's, an unreadable one does not cost the result.
				if at, ok, stampErr := toolResult.CreatedAt(); stampErr != nil {
					slog.WarnContext(ctx, "unreadable created_at on a tool result", slog.Any("error", stampErr))
				} else if ok {
					resultBundle.CreatedAt = at
				}
				run.AddMessages(ctx, resultBundle)
				finalOutput = append(finalOutput, toolResultMsg...)
			}

			run.RunState.ClearPendingTools()

			// Check if there are tools waiting for approval (queued during immediate execution)
			if run.RunState.HasToolsAwaitingApproval() {
				run.RunState.PromoteAwaitingToApproval()
			} else {
				run.RunState.TransitionToLLM()
			}

			if handoffFn != nil {
				return handoffFn()
			}

		case agentstate.StepAwaitApproval:
			err := run.SaveMessages(ctx)
			if err != nil {
				return &AgentOutput{Status: agentstate.RunStatusError, RunID: runId}, err
			}

			// Durable step: emit run.paused once, not on every replay.
			e.durableStep.Do(func() {
				e.runPaused(ctx, in.StreamID, runId, run.RunState)
			})
			slog.InfoContext(ctx, "run paused for the client", slog.Int("awaiting_approval", len(run.RunState.ToolsAwaitingApproval)),
				slog.Int("interrupts", len(run.RunState.PendingInterrupts())))

			return &AgentOutput{
				RunID:      runId,
				Status:     agentstate.RunStatusPaused,
				Interrupts: run.RunState.PendingInterrupts(),
			}, nil

		case agentstate.StepComplete:
			err := run.SaveMessages(ctx)
			if err != nil {
				return &AgentOutput{Status: agentstate.RunStatusError, RunID: runId}, err
			}

			// Durable step: emit run.completed once, not on every replay.
			e.durableStep.Do(func() {
				e.runCompleted(ctx, in.StreamID, runId, run.RunState)
			})

			return &AgentOutput{
				RunID:  runId,
				Status: agentstate.RunStatusCompleted,
				Output: finalOutput,
			}, nil
		}
	}

	// Max loops exceeded
	return &AgentOutput{Status: agentstate.RunStatusError, RunID: runId}, fmt.Errorf("exceeded maximum loops (%d)", e.maxLoops)
}

// publisher returns a function that publishes a chunk to the broker on
// the given stream channel. When the agent has no broker configured or
// no stream id, the returned function is a no-op so internal callers can
// invoke it unconditionally.
// budgetReminder returns an ephemeral developer-role message warning
// the agent that it is running out of iteration budget, or nil if the
// remaining budget is comfortable. The two-turn variant gives the
// agent room to wind down its work; the one-turn variant tells it to
// stop calling tools and produce a final answer immediately.
func budgetReminder(remaining int) *responses.InputMessageUnion {
	var text string
	switch remaining {
	case 2:
		text = "You have 2 turns remaining in this run. Start wrapping up: finish any in-flight work and prepare a final answer to the user."
	case 1:
		text = "This is your last allowed turn. Do not call any more tools. Provide a final answer to the user now using whatever information you have gathered."
	default:
		return nil
	}
	return &responses.InputMessageUnion{
		OfInputMessage: &responses.InputMessage{
			Role: constants.RoleUser,
			Content: responses.InputContent{
				{OfInputText: &responses.InputTextContent{Text: text}},
			},
		},
	}
}

// modelCall describes a model call made for the run at this point of its
// loop. The caller fills in Model, and Purpose when it is not the loop's own.
func (e *Agent) modelCall(in *AgentInput, runID string, run *history.ConversationRunManager) *ModelCall {
	return &ModelCall{
		AgentName: e.Name,

		ThreadID:       in.ThreadID,
		ConversationID: in.ConversationID,
		StreamID:       in.StreamID,
		RunID:          runID,
		ForwardedProps: in.ForwardedProps,
		Principal:      in.Principal,
		LoopIteration:  run.RunState.LoopIteration,
		Routing:        runRouting(run.RunState.Routes, e.Name),
		ContextTokens:  run.ContextTokens(),
		Usage:          run.RunState.Usage,
		// A snapshot: a wrap reads the app's state and never writes it.
		AppState: maps.Clone(run.AppState),
	}
}

func (e *Agent) publisher(streamID string) func(chunk *responses.ResponseChunk) {
	if e.streamBroker == nil || streamID == "" {
		return func(*responses.ResponseChunk) {}
	}
	broker := e.streamBroker
	return func(chunk *responses.ResponseChunk) {
		if err := broker.Publish(context.Background(), streamID, chunk); err != nil {
			slog.Error("agent stream publish failed", "stream_id", streamID, "chunk_type", chunk.ChunkType(), "error", err)
		}
	}
}

func (e *Agent) runCreated(ctx context.Context, streamID, runId, traceId string) {
	publish := e.publisher(streamID)
	publish(&responses.ResponseChunk{
		OfRunCreated: &responses.ChunkRun[constants.ChunkTypeRunCreated]{
			RunState: responses.ChunkRunData{
				Id:      runId,
				Object:  "run",
				Status:  "created",
				TraceID: traceId,
			},
		},
	})

	publish(&responses.ResponseChunk{
		OfRunInProgress: &responses.ChunkRun[constants.ChunkTypeRunInProgress]{
			RunState: responses.ChunkRunData{
				Id:      runId,
				Object:  "run",
				Status:  "in_progress",
				TraceID: traceId,
			},
		},
	})
}

func (e *Agent) runPaused(ctx context.Context, streamID, runId string, runState *agentstate.RunState) {
	e.publisher(streamID)(&responses.ResponseChunk{
		OfRunPaused: &responses.ChunkRun[constants.ChunkTypeRunPaused]{
			RunState: responses.ChunkRunData{
				Id:                runId,
				Object:            "run",
				Status:            "paused",
				PendingInterrupts: runState.PendingInterrupts(),
				Usage:             runState.Usage,
				TraceID:           runState.TraceID,
			},
		},
	})
}

func (e *Agent) runCompleted(ctx context.Context, streamID, runId string, runState *agentstate.RunState) {
	e.publisher(streamID)(&responses.ResponseChunk{
		OfRunCompleted: &responses.ChunkRun[constants.ChunkTypeRunCompleted]{
			RunState: responses.ChunkRunData{
				Id:      runId,
				Object:  "run",
				Status:  "completed",
				Usage:   runState.Usage,
				TraceID: runState.TraceID,
			},
		},
	})
}

func toolResponse(toolCall responses.FunctionCallMessage, textOutput string) *ToolCallResponse {
	return &ToolCallResponse{
		FunctionCallOutputMessage: &responses.FunctionCallOutputMessage{
			ID:     toolCall.ID,
			CallID: toolCall.CallID,
			Output: responses.FunctionCallOutputContentUnion{
				OfString: utils.Ptr(textOutput),
			},
		},
	}
}

// stickyHandoffTarget resolves the thread's last-active agent name to a
// concrete agent reachable from this one through the handoff graph.
// Returns nil when the name is empty, is this agent itself, or isn't a
// reachable handoff target (e.g. handoffs were reconfigured since the
// last turn) — in every such case the caller falls back to running this
// agent normally.
func (e *Agent) stickyHandoffTarget(name string) *Agent {
	if name == "" || name == e.Name {
		return nil
	}
	return e.findHandoffAgent(name, map[string]bool{})
}

// findHandoffAgent searches this agent's handoff graph (depth-first,
// cycle-safe) for an agent whose name — or the name it was registered
// under — matches. Only *Agent handoff targets are considered.
func (e *Agent) findHandoffAgent(name string, visited map[string]bool) *Agent {
	if visited[e.Name] {
		return nil
	}
	visited[e.Name] = true

	for _, h := range e.handoffs {
		target, ok := h.Agent.(*Agent)
		if !ok {
			continue
		}
		if h.Name == name || target.Name == name {
			return target
		}
		if found := target.findHandoffAgent(name, visited); found != nil {
			return found
		}
	}
	return nil
}

// applyAppState writes updates into state, a nil value removing its key, and
// returns it.
func applyAppState(state, updates map[string]any) map[string]any {
	for key, value := range updates {
		if value == nil {
			delete(state, key)
			continue
		}
		if state == nil {
			state = map[string]any{}
		}
		state[key] = value
	}
	return state
}

// runRouting is the routing choice the run made for agent, or nil.
func runRouting(routes map[string]responses.Routing, agent string) *responses.Routing {
	r, ok := routes[agent]
	if !ok {
		return nil
	}
	return &r
}
