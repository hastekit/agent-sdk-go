package agui

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	local_runtime "github.com/hastekit/agent-sdk-go/pkg/agents/runtime/local_runtime"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/hastekit/agent-sdk-go/pkg/routines"
)

type silentLLM struct{}

func (silentLLM) NewStreamingResponses(context.Context, *agents.ModelCall, *responses.Request, func(*responses.ResponseChunk)) (*responses.Response, error) {
	return &responses.Response{}, nil
}

// A client that opens a routine's thread mid-run holds its message from both
// the transcript and the stream: one id, and no context block in either.
func TestRoutineMessageHasOneIDOnTheStreamAndInHistory(t *testing.T) {
	ctx := context.Background()
	store, err := history.NewFileConversationPersistence(t.TempDir())
	require.NoError(t, err)
	defer store.Close()
	broker := streambroker.NewMemoryStreamBroker()
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "assistant", History: history.NewConversationManager(store), StreamBroker: broker,
		Runtime: local_runtime.NewLocalRuntime(broker), Middlewares: []agents.Middleware{agents.NoopMiddleware{}},
	}).WithLLM(silentLLM{})

	stream, err := broker.Subscribe(ctx, agents.StreamIDForThread("tenant", "run-1"))
	require.NoError(t, err)
	routine := routines.Routine{ID: "routine-1", Principal: agents.Principal{Namespace: "tenant"}, Definition: routines.Definition{
		Agent: "assistant", Instruction: "Run the check.\n<context>\nCall the tool.\n</context>",
	}}
	require.NoError(t, (&routines.AgentExecutor{Registry: registry{"assistant": agent}}).Execute(ctx, routine, routines.Run{ID: "run-1", AgentRunID: "attempt-1"}))

	var live []Message
	translator := NewTranslator("run-1", "attempt-1")
	for chunk := range stream {
		for _, event := range translator.Translate(chunk) {
			switch e := event.(type) {
			case *TextMessageStartEvent:
				live = append(live, Message{ID: e.MessageID, Role: e.Role})
			case *TextMessageContentEvent:
				live[len(live)-1].Content += e.Delta
			}
		}
	}
	rows, err := store.LoadMessages(ctx, principal.Principal{Namespace: "tenant"}, "run-1", "")
	require.NoError(t, err)
	stored := HistoryToMessages(rows)

	require.Len(t, live, 1)
	require.Len(t, stored, 1)
	require.Equal(t, "Run the check.", live[0].Content)
	require.Equal(t, live[0].Content, stored[0].Content)
	require.Equal(t, live[0].ID, stored[0].ID)
}
