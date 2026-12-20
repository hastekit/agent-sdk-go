package workflow_test

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/workflow"
	"github.com/stretchr/testify/require"
)

// recordingAgent keeps the input of each run.
type recordingAgent struct{ inputs chan *agents.AgentInput }

func (a recordingAgent) Run(_ context.Context, in *agents.AgentInput) (*agents.AgentOutput, error) {
	a.inputs <- in
	return &agents.AgentOutput{Status: agentstate.RunStatusCompleted}, nil
}

// recordingTool keeps the calls it runs.
type recordingTool struct {
	agents.BaseTool
	calls chan *agents.ToolCall
}

func (t *recordingTool) Execute(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
	t.calls <- call
	return &agents.ToolCallResponse{FunctionCallOutputMessage: &responses.FunctionCallOutputMessage{CallID: call.CallID, Output: responses.FunctionCallOutputContentUnion{OfString: new(string)}}}, nil
}

// recordingServer keeps the scope it lists for.
type recordingServer struct {
	tool   agents.Tool
	scopes chan agents.Scope
}

func (recordingServer) GetName() string { return "demo" }
func (s recordingServer) ListTools(_ context.Context, scope agents.Scope, _ ...agents.MCPSelection) ([]agents.ConnectorStatus, []agents.Tool, error) {
	s.scopes <- scope
	return nil, []agents.Tool{s.tool}, nil
}
func (s recordingServer) CallTool(ctx context.Context, _ *agents.BaseTool, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
	return s.tool.Execute(ctx, call)
}

// A workflow called as a tool acts for its caller: its agent steps run, and
// its MCP steps list and call, for the caller's principal.
func TestWorkflowStepsActForTheCaller(t *testing.T) {
	agent := recordingAgent{inputs: make(chan *agents.AgentInput, 8)}
	tool := &recordingTool{BaseTool: agents.BaseTool{ToolUnion: responses.ToolUnion{OfFunction: &responses.FunctionTool{Name: "record"}}}, calls: make(chan *agents.ToolCall, 8)}
	server := recordingServer{tool: tool, scopes: make(chan agents.Scope, 8)}
	graph := workflow.NewGraph("steps")
	n, err := workflow.NewAgentNode("agent", workflow.AgentNodeConfig{Agent: agent, Message: "hello"})
	graph.AddNode("agent", mustNode(t, n, err))
	n, err = workflow.NewMCPNode("mcp", workflow.MCPNodeConfig{Server: server, Tool: "record"})
	graph.AddNode("mcp", mustNode(t, n, err))
	graph.AddEdge("START", "agent").AddEdge("agent", "mcp").AddEdge("mcp", "END")
	compiled, err := graph.Compile()
	require.NoError(t, err)
	steps, err := workflow.NewTool("steps", "", nil, compiled)
	require.NoError(t, err)

	ada := agents.Principal{ID: "ada@acme.io", Namespace: "acme-ada", Attributes: map[string]string{"tenant": "acme"}}
	_, err = steps.Execute(t.Context(), &agents.ToolCall{
		Principal: ada, ThreadID: "thread",
		FunctionCallMessage: &responses.FunctionCallMessage{CallID: "call", Name: "steps", Arguments: `{}`},
	})
	require.NoError(t, err)

	in := <-agent.inputs
	require.Equal(t, ada, in.Principal)
	require.Equal(t, "acme-ada", in.Principal.Namespace)
	require.Equal(t, ada, (<-server.scopes).Principal)
	require.Equal(t, ada, (<-tool.calls).Principal)
}
