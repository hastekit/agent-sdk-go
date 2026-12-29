package agents

import (
	"context"
	"encoding/json"

	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

type ToolCall struct {
	*responses.FunctionCallMessage
	AgentName      string `json:"agent_name"`
	AgentVersion   string `json:"agent_version"`
	ConversationID string `json:"conversation_id"`
	ThreadID       string `json:"thread_id"`
	GroupID        string `json:"group_id,omitempty"` // the calling thread's group (a routine's, say), which threads started from this call join
	StreamID       string `json:"stream_id,omitempty"`
	// ForwardedProps are the run's; see AgentInput.ForwardedProps.
	ForwardedProps map[string]any `json:"forwarded_props,omitempty"`
	// Context is the context of the turn the call belongs to.
	Context []ContextItem `json:"context,omitempty"`
	// Principal is who the run making the call acts for.
	Principal Principal `json:"principal,omitzero"`

	// AppState is a copy of the application's state for the thread when the
	// call was made. Write with ToolCallResponse.AppStateUpdates, not by
	// assigning here: a durable runtime rebuilds it from a serialized payload,
	// so writes on the far side reach nothing.
	AppState map[string]any `json:"app_state,omitempty"`

	// RunState is a copy of the run's bookkeeping when the call was made: its
	// step, usage, background tasks, activated deferred tools, and the records
	// the SDK's tools keep (ToolState; see ToolCall.ToolState). Read it; the
	// loop alone changes the run's.
	RunState *agentstate.RunState `json:"run_state,omitempty"`

	// ShouldResume tells Execute to continue an in-flight call
	// instead of starting a fresh one. The tool implementation reads
	// this flag and switches to its resume code path — typically
	// recovering saved per-call state from State (e.g., a sub-agent's
	// thread id and prior run id) and feeding ResumeMessages into
	// the underlying run as a continuation.
	ShouldResume bool `json:"should_resume,omitempty"`

	// ResumeMessages carries the continuation messages the tool
	// should forward into its inner run on resume — typically a
	// single FunctionCallInterruptResolutionMessage built by the agent
	// loop from QueuedApprovals / QueuedRejections. Nil when
	// ShouldResume is false.
	ResumeMessages []responses.InputMessageUnion `json:"resume_messages,omitempty"`

	// Progress is the sink for mid-execution progress updates. It is
	// injected by whoever runs the tool in-process (the agent loop for the
	// local runtime; the tool activity/step for durable runtimes) and is
	// deliberately not serialized — it does not survive an activity
	// boundary and is re-injected on the far side. Tools should emit via
	// ReportProgress, which is nil-safe, rather than touching this directly.
	Progress ProgressReporter `json:"-"`
}

// SubAgentTool is a tool whose calls hand work to another agent — a
// sub-agent. A call can take as long as an agent's run, and repeating it would
// start that work over, so durable runtimes give every call of one a step of
// its own: as long as a run may take, alive only while its worker is, and
// never retried. SubAgent only marks the tool.
type SubAgentTool interface {
	Tool
	SubAgent()
}

// IsSubAgentTool reports whether tool's calls go to a sub-agent — see
// SubAgentTool.
func IsSubAgentTool(tool Tool) bool {
	_, ok := tool.(SubAgentTool)
	return ok
}

type ToolCallResponse struct {
	*responses.FunctionCallOutputMessage
	// ToolStateUpdates writes the tool's records into RunState.ToolState; an
	// empty value removes its key. For the SDK's own tools.
	ToolStateUpdates map[string]string `json:"tool_state_updates,omitempty"`
	// AppStateUpdates writes keys of the application's state; a nil value
	// removes its key.
	AppStateUpdates map[string]any        `json:"app_state_updates,omitempty"`
	Interrupts      []responses.Interrupt `json:"interrupts,omitempty"`

	// ActivatedDeferredTools names deferred tools to make available from the
	// next model call on; the loop records them in RunState.
	ActivatedDeferredTools []string `json:"activated_deferred_tools,omitempty"`

	// TaskID says the tool has started work that outlives this call, and
	// names it. The Output alongside it is what the model reads now — "started
	// indexing, job 41ff" — and the run carries on rather than waiting.
	//
	// The tool must implement BackgroundTool: the agent calls AwaitTask to
	// wait for the outcome, and delivers it to the thread when it arrives. A
	// task id from a tool that cannot be waited on fails the run, because the
	// work has already started and nothing would ever report it.
	TaskID string `json:"task_id,omitempty"`

	// TaskPayload is whatever the tool needs when it is asked to wait, carried
	// back to it on BackgroundTaskRef.Payload.
	//
	// It exists because starting a task and waiting for one are not the same
	// call, and under a durable runtime they are not even the same process:
	// anything the wait needs — the call's arguments, a cursor, a handle — has
	// to travel, and a field in memory does not.
	TaskPayload json.RawMessage `json:"task_payload,omitempty"`

	// TaskAgentThreadID is the thread a sub-agent task runs in, so a client
	// can follow the agent's own transcript. Empty for any other task.
	TaskAgentThreadID string `json:"task_agent_thread_id,omitempty"`

	// Metadata is what the runtime knows about the call besides its result,
	// such as when it was produced (ToolCallCreatedAtMetadataKey). It is not shown to the
	// model.
	Metadata map[string]any `json:"metadata,omitempty"`
}

type Tool interface {
	Execute(ctx context.Context, params *ToolCall) (*ToolCallResponse, error)

	// GetToolDescriptor projects the tool onto the plain data every tool has in
	// common — its schema, its name, and the flags the loop reads off it. That
	// projection is the only form of the tool that can cross a durable
	// runtime's boundary or reach a middleware, and it is also what the loop itself
	// reads, so a tool describes itself in exactly one place. Embedding
	// *BaseTool satisfies this.
	//
	// Describing itself is not something a tool is allowed to fail at: nil is
	// the only way to say nothing, and every caller treats a tool that says
	// nothing as one that is not there.
	GetToolDescriptor() *BaseTool
}

type BaseTool struct {
	// MCPServerName routes MCP calls across durable execution; ToolCall supplies the namespace.
	MCPServerName string `json:"mcp_server_name,omitempty"`

	// Name is the tool's own name, without any prefix the model-facing name
	// carries. Only sources that have a name of their own set it — an MCP
	// server's tools do, a locally defined function tool does not, since for it
	// the two are the same name. A middleware is always shown it filled in either way
	// (see SerializeTool).
	Name             string
	ToolUnion        responses.ToolUnion
	RequiresApproval bool
	Deferred         bool

	// TopLevelOnly offers the tool only in runs that are not a sub-agent's:
	// runs on a thread with no parent thread. The tool AgentOptions.SelfSpawn
	// adds sets it, so the copy it spawns is not offered the tool again and
	// copies cannot nest without end.
	TopLevelOnly bool `json:"top_level_only,omitempty"`

	// Annotations are the tool's self-reported behavioural hints (read-only,
	// destructive, ...). Nil when the tool declared none. They ride along with
	// the rest of BaseTool across a durable runtime's serialization boundary,
	// so a policy on the far side sees the same hints the server sent.
	Annotations *ToolAnnotations

	// OutputSchema is the JSON schema of the tool's output, for tools whose
	// output is JSON of a known shape. Providers are not sent it; code mode
	// tells the model with it what a call returns.
	OutputSchema map[string]any `json:"output_schema,omitempty"`

	Meta map[string]any
}

// GetToolDescriptor implements Tool. A tool that embeds *BaseTool is already
// the plain data, so this hands back the embedded value itself.
func (t *BaseTool) GetToolDescriptor() *BaseTool {
	return t
}

// toolDescriptor is GetToolDescriptor for the call sites that hold a tool they
// may not have found — a nil tool describes itself as nothing, same as a tool
// that has nothing to say.
func toolDescriptor(tool Tool) *BaseTool {
	if tool == nil {
		return nil
	}
	return tool.GetToolDescriptor()
}

// functionName is the model-facing name of a tool, or "" for one that is not a
// function tool (a provider-side web search, say) or does not describe itself.
func functionName(tool Tool) string {
	descriptor := toolDescriptor(tool)
	if descriptor == nil || descriptor.ToolUnion.OfFunction == nil {
		return ""
	}
	return descriptor.ToolUnion.OfFunction.Name
}

// partitionByApproval splits tool calls into those needing approval and those that can execute immediately
func partitionByApproval(tools []Tool, toolCalls []responses.FunctionCallMessage) (needsApproval []responses.FunctionCallMessage, immediate []responses.FunctionCallMessage) {
	for _, toolCall := range toolCalls {
		tool := findTool(tools, toolCall.Name)
		if descriptor := toolDescriptor(tool); descriptor != nil && descriptor.RequiresApproval {
			needsApproval = append(needsApproval, toolCall)
		} else {
			immediate = append(immediate, toolCall)
		}
	}
	return needsApproval, immediate
}

// findTool finds a tool by name
func findTool(tools []Tool, toolName string) Tool {
	for _, tool := range tools {
		if name := functionName(tool); name != "" && name == toolName {
			return tool
		}
	}
	return nil
}

// ToolState is the record the run keeps under key for its tools, "" when
// there is none.
func (c *ToolCall) ToolState(key string) string {
	if c == nil || c.RunState == nil {
		return ""
	}
	return c.RunState.ToolState[key]
}
