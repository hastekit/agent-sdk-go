package agents_test

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

// A summary made during a run goes through the agent's model middleware,
// marked as one, with the run's identity.
func TestSummaryCallRunsThroughModelMiddleware(t *testing.T) {
	var seen []agents.ModelCall
	record := modelWrap(func(next agents.ModelCallFunc) agents.ModelCallFunc {
		return func(ctx context.Context, call *agents.ModelCall, request *responses.Request) (*responses.Response, error) {
			seen = append(seen, *call)
			return next(ctx, call, request)
		}
	})
	manager := history.NewConversationManager(history.NewInMemoryConversationPersistence())
	summarized := false
	manager.Summarizer = eventSummarizer{enabled: true, run: func(ctx context.Context, messages []history.Message) (*history.SummaryResult, error) {
		if summarized {
			return nil, nil
		}
		summarized = true
		_, err := agents.ExecuteAuxiliaryModelCall(ctx, agents.ModelCallPurposeSummary, &responses.Request{}, func(context.Context, *responses.Request) (*responses.Response, error) {
			return textResponse("summary"), nil
		})
		require.NoError(t, err)
		return &history.SummaryResult{MessagesToKeep: messages}, nil
	}}
	agent := agents.NewAgent(&agents.AgentOptions{
		Name:         "main",
		History:      manager,
		StreamBroker: streambroker.NewMemoryStreamBroker(),
		Middlewares:  []agents.Middleware{middlewareOf(record)},
	}).WithLLM(&scriptedLLM{script: []*responses.Response{textResponse("done")}})

	_, err := agent.ExecuteLocal(t.Context(), &agents.AgentInput{
		Namespace: "test", ThreadID: "thread", StreamID: "stream",
		Message: userMessage("hello"), RunContext: map[string]any{"tenant": "acme"},
	})
	require.NoError(t, err)

	require.Len(t, seen, 2)
	require.Equal(t, agents.ModelCallPurposeSummary, seen[0].Purpose)
	require.Empty(t, seen[1].Purpose)
	for _, call := range seen {
		require.Equal(t, "main", call.AgentName)
		require.Equal(t, "thread", call.ThreadID)
		require.Equal(t, "acme", call.RunContext["tenant"])
		require.Equal(t, seen[0].RunID, call.RunID)
	}
}

// Outside a run, an auxiliary call goes straight to the provider.
func TestAuxiliaryModelCallWithoutRunCallsProvider(t *testing.T) {
	called := false
	_, err := agents.ExecuteAuxiliaryModelCall(t.Context(), agents.ModelCallPurposeSummary, &responses.Request{}, func(context.Context, *responses.Request) (*responses.Response, error) {
		called = true
		return textResponse("ok"), nil
	})
	require.NoError(t, err)
	require.True(t, called)
	require.Nil(t, agents.AuxiliaryModelCall(t.Context()))
}

// middlewareOf lifts a model wrap to a full Middleware.
func middlewareOf(wrap modelWrap) agents.Middleware { return wrappedModel{wrap: wrap} }

type wrappedModel struct {
	agents.NoopMiddleware
	wrap modelWrap
}

func (m wrappedModel) WrapModelCall(next agents.ModelCallFunc) agents.ModelCallFunc {
	return m.wrap(next)
}
