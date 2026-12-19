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

// scopeToolset records the scope each MCP listing is made for.
type scopeToolset struct {
	mu     sync.Mutex
	scopes []agents.Scope
}

func (*scopeToolset) GetName() string { return "gmail" }

func (s *scopeToolset) ListTools(_ context.Context, scope agents.Scope) ([]agents.Tool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scopes = append(s.scopes, scope)
	return nil, nil
}

func (s *scopeToolset) seen() []agents.Scope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]agents.Scope(nil), s.scopes...)
}

// An MCP listing is made for the run's scope: its principal, namespace and
// thread. Nothing of the run context reaches it, so a value there cannot pose
// as identity.
func TestMCPListingIsMadeForTheRunsScope(t *testing.T) {
	server := &scopeToolset{}
	model := &scriptedLLM{script: []*responses.Response{textResponse("done")}}
	agent := agents.NewAgent(&agents.AgentOptions{Name: "agent", MCPClient: testutil.NewMCPClient([]agents.MCPToolset{server}...)}).WithLLM(model)
	out := runAgent(t, agent, &agents.AgentInput{
		Principal: ada, Namespace: "authenticated-user", ThreadID: "thread", ConversationID: "session",
		ForwardedProps: map[string]any{"namespace": "spoofed"}, Message: userMessage("hello"),
	})

	requireStatus(t, out, agentstate.RunStatusCompleted)
	require.Equal(t, []agents.Scope{{Principal: ada, Namespace: "authenticated-user", ThreadID: "thread", ConversationID: "session"}}, server.seen())
}

// A sub-agent reaches its MCP servers as its caller's principal, in its own
// thread: no run context has to be handed down for the connection.
func TestMCPListing_SubAgentConnectsAsItsCallersPrincipal(t *testing.T) {
	server := &scopeToolset{}
	child := agents.NewAgent(&agents.AgentOptions{
		Name: "child", MCPClient: testutil.NewMCPClient([]agents.MCPToolset{server}...),
	}).WithLLM(&scriptedLLM{script: []*responses.Response{textResponse("child finished")}})
	parent := newScriptedAgent("parent", &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_delegate", "child_agent", `{"message":"do it"}`),
		textResponse("parent finished"),
	}}, nil, nil, []agents.Tool{
		agenttools.NewAgentTool("child_agent", "delegate to the child agent", child, agenttools.SubAgentContextModeIsolated),
	}, nil)

	out := runAgent(t, parent, &agents.AgentInput{Namespace: "test", ThreadID: "thread-scope-sub", Message: userMessage("delegate"), Principal: ada})
	requireStatus(t, out, agentstate.RunStatusCompleted)

	scopes := server.seen()
	require.Len(t, scopes, 1)
	require.Equal(t, ada, scopes[0].Principal)
	require.Equal(t, "test", scopes[0].Namespace)
	require.NotEmpty(t, scopes[0].ThreadID)
}

// The run a background result wakes has no request behind it, and still
// reaches its MCP servers for the same scope as the run that started the task.
func TestMCPListing_BackgroundWakeConnectsForTheSameScope(t *testing.T) {
	server := &scopeToolset{}
	tool := newBackgroundTool("index", "task-1")
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "main", Tools: []agents.Tool{tool}, MCPClient: testutil.NewMCPClient([]agents.MCPToolset{server}...),
	}).WithLLM(&scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_1", "index", "{}"),
		textResponse("indexing started"),
		textResponse("the index is ready"),
	}})

	out := runAgent(t, agent, &agents.AgentInput{Namespace: "test", ThreadID: "thread-scope-bg", Message: userMessage("index"), Principal: ada})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	close(tool.release)
	agent.WaitForBackgroundTasks()

	scopes := server.seen()
	require.GreaterOrEqual(t, len(scopes), 2)
	require.Equal(t, ada, scopes[0].Principal)
	require.Equal(t, "thread-scope-bg", scopes[0].ThreadID)
	for _, scope := range scopes[1:] {
		require.Equal(t, scopes[0], scope, "the wake's scope is the first run's")
	}
}
