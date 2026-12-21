package sdk

import (
	"context"
	"iter"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

// echoAgent is an A2A agent somewhere else: it answers a message with it.
type echoAgent struct{}

func (echoAgent) Execute(_ context.Context, ec *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		if !yield(a2a.NewSubmittedTask(ec, ec.Message), nil) {
			return
		}
		if yield(a2a.NewArtifactEvent(ec, a2a.NewTextPart("Echo: "+ec.Message.Parts[0].Text())), nil) {
			yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateCompleted, nil), nil)
		}
	}
}

func (echoAgent) Cancel(_ context.Context, ec *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateCanceled, nil), nil)
	}
}

// knownCaller names every caller, as a server that authenticates them does:
// a2a-go lists a caller's own tasks only, and a proxy lists them.
type knownCaller struct {
	a2asrv.PassthroughCallInterceptor
}

func (knownCaller) Before(ctx context.Context, call *a2asrv.CallContext, _ *a2asrv.Request) (context.Context, any, error) {
	call.User = a2asrv.NewAuthenticatedUser("caller", nil)
	return ctx, nil, nil
}

func echoRemote(t *testing.T) *RemoteAgent {
	t.Helper()
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	mux.Handle("/a2a", a2asrv.NewJSONRPCHandler(a2asrv.NewHandler(echoAgent{}, a2asrv.WithCallInterceptors(knownCaller{}))))
	mux.Handle(a2asrv.WellKnownAgentCardPath, a2asrv.NewStaticAgentCardHandler(&a2a.AgentCard{
		Name:                "Echo",
		Version:             "1",
		DefaultInputModes:   []string{"text/plain"},
		DefaultOutputModes:  []string{"text/plain"},
		SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface(server.URL+"/a2a", a2a.TransportProtocolJSONRPC)},
	}))
	remote, err := NewRemoteAgent(RemoteAgentOptions{Name: "support", URL: server.URL, Timeout: 10 * time.Second})
	require.NoError(t, err)
	t.Cleanup(remote.Close)
	return remote
}

// A remote agent's proxy is registered and called as an agent built here is.
func TestRemoteAgentProxyIsRegisteredAndCalledAsAnAgent(t *testing.T) {
	_, err := NewRemoteAgentProxy(nil, nil)
	require.Error(t, err)

	remote := echoRemote(t)
	proxy, err := NewRemoteAgentProxy(remote, &RemoteAgentProxyConfig{Name: "helpdesk", History: testFileHistory(t)})
	require.NoError(t, err)

	registry := NewRegistry()
	require.NoError(t, registry.Register(proxy))
	require.Equal(t, []string{"helpdesk"}, registry.AgentNames())
	agent, ok := registry.Agent("helpdesk")
	require.True(t, ok)

	out, err := agent.Run(t.Context(), &agents.AgentInput{
		Principal: agents.Principal{Namespace: "acme"},
		ThreadID:  "thread-1",
		Message:   messages.New("", []responses.InputMessageUnion{responses.UserMessage("is anyone there?")}),
	})
	require.NoError(t, err)
	require.Equal(t, "Echo: is anyone there?", out.Text())
}

// A runtime is given the proxy as it is given any agent: a name and a model
// to run it by, whatever an option says of the model.
func TestRemoteAgentProxyRegistersWithItsRuntime(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	rt := &registeringRuntime{plainRuntime: plainRuntime{broker: broker}}
	model := NewLLMClient(testConfigs()).Model("OpenAI/test")
	proxy, err := NewRemoteAgentProxy(echoRemote(t), nil, WithRuntime(rt), func(opts *agents.AgentOptions) { opts.LLM = model })
	require.NoError(t, err)
	require.Equal(t, "support", proxy.Name)
	require.Equal(t, 1, rt.calls)
	require.Equal(t, "support", rt.options.Name)
	_, isProxyModel := rt.options.LLM.(agents.ModelCallProvider)
	require.True(t, isProxyModel, "the proxy's model is the remote agent")
	require.Empty(t, rt.options.Tools)
	require.Same(t, broker, rt.options.StreamBroker)
}
