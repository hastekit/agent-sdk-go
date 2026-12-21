package agents_test

import (
	"context"
	"sync"
	"testing"

	"github.com/hastekit/agent-sdk-go/internal/testutil"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	agenttools "github.com/hastekit/agent-sdk-go/pkg/agents/tools"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

// principalToolset records the principal each MCP listing is made for.
type principalToolset struct {
	mu   sync.Mutex
	seen []agents.Principal
}

func (*principalToolset) GetName() string { return "gmail" }

func (s *principalToolset) ListTools(_ context.Context, who agents.Principal) ([]agents.Tool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, who)
	return nil, nil
}

func (s *principalToolset) principals() []agents.Principal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]agents.Principal(nil), s.seen...)
}

// An MCP listing is made for the run's principal. Nothing of the run context
// reaches it, so a value there cannot pose as identity.
func TestMCPListingIsMadeForTheRunsPrincipal(t *testing.T) {
	server := &principalToolset{}
	model := &scriptedLLM{script: []*responses.Response{textResponse("done")}}
	agent := agents.NewAgent(&agents.AgentOptions{Name: "agent", MCPClient: testutil.NewMCPClient([]agents.MCPToolset{server}...)}).WithLLM(model)
	out := runAgent(t, agent, &agents.AgentInput{
		Principal: ada, ThreadID: "thread", ConversationID: "session",
		ForwardedProps: map[string]any{"namespace": "spoofed"}, Message: userMessage("hello"),
	})

	requireStatus(t, out, agentstate.RunStatusCompleted)
	require.Equal(t, []agents.Principal{ada}, server.principals())
}

// A sub-agent reaches its MCP servers as its caller's principal, in its own
// thread: no run context has to be handed down for the connection.
func TestMCPListing_SubAgentConnectsAsItsCallersPrincipal(t *testing.T) {
	server := &principalToolset{}
	child := agents.NewAgent(&agents.AgentOptions{
		Name: "child", MCPClient: testutil.NewMCPClient([]agents.MCPToolset{server}...),
	}).WithLLM(&scriptedLLM{script: []*responses.Response{textResponse("child finished")}})
	parent := newScriptedAgent("parent", &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_delegate", "child_agent", `{"message":"do it"}`),
		textResponse("parent finished"),
	}}, nil, nil, []agents.Tool{
		agenttools.NewAgentTool("child_agent", "delegate to the child agent", child, agenttools.SubAgentContextModeIsolated),
	}, nil)

	out := runAgent(t, parent, &agents.AgentInput{ThreadID: "thread-scope-sub", Message: userMessage("delegate"), Principal: ada})
	requireStatus(t, out, agentstate.RunStatusCompleted)

	require.Equal(t, []agents.Principal{ada}, server.principals())
}

// The run a background result wakes has no request behind it, and still
// reaches its MCP servers for the same principal as the run that started the
// task.
func TestMCPListing_BackgroundWakeConnectsForTheSamePrincipal(t *testing.T) {
	server := &principalToolset{}
	tool := newBackgroundTool("index", "task-1")
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "main", Tools: []agents.Tool{tool}, MCPClient: testutil.NewMCPClient([]agents.MCPToolset{server}...),
	}).WithLLM(&scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_1", "index", "{}"),
		textResponse("indexing started"),
		textResponse("the index is ready"),
	}})

	out := runAgent(t, agent, &agents.AgentInput{ThreadID: "thread-scope-bg", Message: userMessage("index"), Principal: ada})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	close(tool.release)
	agent.WaitForBackgroundTasks()

	seen := server.principals()
	require.GreaterOrEqual(t, len(seen), 2)
	for _, who := range seen {
		require.Equal(t, ada, who, "the wake acts for the first run's principal")
	}
}
