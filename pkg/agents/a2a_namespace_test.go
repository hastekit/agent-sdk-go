package agents_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

type testPrincipalKey struct{}

// principalServer serves adapter as who: the host's authentication, which
// puts the caller on the request's context for the resolver to read.
func principalServer(t *testing.T, adapter *agents.A2A, who agents.Principal) *a2aclient.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		adapter.InvokeHandler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), testPrincipalKey{}, who)))
	}))
	t.Cleanup(server.Close)
	client, err := a2aclient.NewFromEndpoints(t.Context(), []*a2a.AgentInterface{a2a.NewAgentInterface(server.URL, a2a.TransportProtocolJSONRPC)})
	require.NoError(t, err)
	return client
}

func contextPrincipal(ctx context.Context, _ *a2asrv.ServiceParams) (agents.Principal, error) {
	who, _ := ctx.Value(testPrincipalKey{}).(agents.Principal)
	return who, nil
}

// recordingAgent's tool records the namespace and principal of each call.
func recordingAgent(script []*responses.Response) (*agents.Agent, func() []agents.ToolCall) {
	var (
		mu    sync.Mutex
		calls []agents.ToolCall
	)
	tool := newFakeTool("lookup", false, "done")
	inner := tool.execute
	tool.execute = func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		mu.Lock()
		calls = append(calls, *call)
		mu.Unlock()
		return inner(ctx, call)
	}
	agent := agents.NewAgent(&agents.AgentOptions{Name: "lookup", Tools: []agents.Tool{tool}}).WithLLM(&scriptedLLM{script: script})
	return agent, func() []agents.ToolCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]agents.ToolCall(nil), calls...)
	}
}

func TestA2ARunsInThePrincipalsNamespace(t *testing.T) {
	agent, calls := recordingAgent([]*responses.Response{toolCallResponse("call-1", "lookup", "{}"), textResponse("found")})
	adapter := agent.A2A(&a2a.AgentCard{Name: "lookup"}, agents.WithA2APrincipalResolver(contextPrincipal))
	ada := principalServer(t, adapter, agents.Principal{ID: "ada", Namespace: "acme"})
	bob := principalServer(t, adapter, agents.Principal{ID: "bob", Namespace: "beta"})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	result, err := ada.SendMessage(ctx, &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("look it up"))})
	require.NoError(t, err)
	task := result.(*a2a.Task)
	require.Equal(t, a2a.TaskStateCompleted, task.Status.State)
	require.Len(t, calls(), 1)
	require.Equal(t, "acme", calls()[0].Principal.Namespace)
	require.Equal(t, "ada", calls()[0].Principal.ID)

	// The task is acme's: a caller in another namespace cannot find it.
	_, err = bob.GetTask(ctx, &a2a.GetTaskRequest{ID: task.ID})
	require.ErrorIs(t, err, a2a.ErrTaskNotFound)
	_, err = ada.GetTask(ctx, &a2a.GetTaskRequest{ID: task.ID})
	require.NoError(t, err)
}

func TestA2ANamespaceWithoutOneOnThePrincipalIsDefault(t *testing.T) {
	agent, calls := recordingAgent([]*responses.Response{toolCallResponse("call-1", "lookup", "{}"), textResponse("found")})
	adapter := agent.A2A(&a2a.AgentCard{Name: "lookup"}, agents.WithA2APrincipalResolver(contextPrincipal))
	client := principalServer(t, adapter, agents.Principal{ID: "ada", Namespace: "  "})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	result, err := client.SendMessage(ctx, &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("look it up"))})
	require.NoError(t, err)
	require.Equal(t, a2a.TaskStateCompleted, result.(*a2a.Task).Status.State)
	require.Equal(t, "default", calls()[0].Principal.Namespace)
}

func TestA2ABoundNamespaceRefusesAnotherNamespacesPrincipal(t *testing.T) {
	agent, calls := recordingAgent([]*responses.Response{toolCallResponse("call-1", "lookup", "{}"), textResponse("found")})
	adapter := agent.A2A(&a2a.AgentCard{Name: "lookup"}, agents.WithA2ANamespace("acme"), agents.WithA2APrincipalResolver(contextPrincipal))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	bob := principalServer(t, adapter, agents.Principal{ID: "bob", Namespace: "beta"})
	_, err := bob.SendMessage(ctx, &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("look it up"))})
	require.ErrorIs(t, err, a2a.ErrUnauthorized)
	require.Empty(t, calls())

	// A principal naming no namespace takes the adapter's.
	ada := principalServer(t, adapter, agents.Principal{ID: "ada"})
	result, err := ada.SendMessage(ctx, &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("look it up"))})
	require.NoError(t, err)
	require.Equal(t, a2a.TaskStateCompleted, result.(*a2a.Task).Status.State)
	require.Equal(t, "acme", calls()[0].Principal.Namespace)
}
