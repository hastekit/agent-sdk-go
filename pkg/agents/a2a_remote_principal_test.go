package agents_test

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

// Every request to a remote agent is made for the principal of the run behind
// it, so Headers can give it that principal's credential: a proxy's turn, an
// async call, and the wait that goes on after the call.
func TestRemoteAgent_HeadersAreGivenTheRunsPrincipal(t *testing.T) {
	newFake := func(t *testing.T) (*fakeRemote, *agents.RemoteAgent) {
		fake := newFakeRemote(t, fakeRemoteOptions{}, worksUntil(closed(), "You asked: "))
		return fake, fake.agent(t, func(o *agents.RemoteAgentOptions) {
			o.Headers = func(_ context.Context, call *agents.ToolCall) (map[string]string, error) {
				return map[string]string{"X-User": call.Principal.Namespace + "/" + call.Principal.ID}, nil
			}
		})
	}
	// Each request, the card's and the polls' included.
	allFor := func(t *testing.T, fake *fakeRemote, who string) {
		t.Helper()
		fake.mu.Lock()
		defer fake.mu.Unlock()
		require.NotEmpty(t, fake.requests)
		for _, request := range fake.requests {
			require.Equal(t, who, request.Header.Get("X-User"), request.URL.Path)
		}
	}

	t.Run("proxy", func(t *testing.T) {
		fake, remote := newFake(t)
		turn := proxyTurn("thread-1", "hello")
		turn.Principal.ID = "ada"
		runAgent(t, agents.NewAgent(agents.RemoteAgentProxy(remote, nil)), turn)
		allFor(t, fake, "acme/ada")
	})

	t.Run("async call and its wait", func(t *testing.T) {
		fake, remote := newFake(t)
		tool := agents.NewAsyncRemoteAgentTool("ask_support", "d", remote, "")
		llm := &scriptedLLM{script: []*responses.Response{
			toolCallResponse("call-1", "ask_support", `{"message":"hello"}`), textResponse("asked"), textResponse("told"), textResponse("told"),
		}}
		caller := agents.NewAgent(&agents.AgentOptions{Name: "assistant", Tools: []agents.Tool{tool}}).WithLLM(llm)
		turn := proxyTurn("thread-1", "ask support")
		turn.Principal.ID = "ada"
		runAgent(t, caller, turn)
		caller.WaitForBackgroundTasks()
		require.Len(t, fake.messages(), 1)
		allFor(t, fake, "acme/ada")
	})
}

// A call with a purpose is made for a model, such as a summary: none of it is
// for the remote agent to see.
func TestRemoteAgentProxy_AnswersOnlyItsAgentsTurns(t *testing.T) {
	fake := newFakeRemote(t, fakeRemoteOptions{}, worksUntil(closed(), ""))
	_, err := proxyFor(t, fake).CallModel(t.Context(), &agents.ModelCall{Purpose: "summary", Principal: agents.Principal{Namespace: "acme"}, ThreadID: "thread-1"},
		&responses.Request{Input: responses.InputUnion{OfInputMessageList: userMessage("summarize this").Messages}})
	require.ErrorIs(t, err, agents.ErrRemoteAgentProxyModel)
	require.Empty(t, fake.messages())
}
