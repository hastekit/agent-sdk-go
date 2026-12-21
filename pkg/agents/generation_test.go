package agents_test

import (
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/stretchr/testify/require"
)

// The accumulator keeps who answered from the response's lifecycle events,
// the completed one winning.
func TestAccumulatorKeepsWhoAnswered(t *testing.T) {
	created := responses.ChunkResponseData{Id: "resp_1", Provider: "Anthropic"}
	created.Model = "claude-sonnet-4-5"
	completed := responses.ChunkResponseData{Id: "resp_1", Provider: "Anthropic"}
	completed.Model = "claude-sonnet-4-5-20250929"
	stream := make(chan *responses.ResponseChunk, 2)
	stream <- &responses.ResponseChunk{OfResponseCreated: &responses.ChunkResponse[constants.ChunkTypeResponseCreated]{Response: created}}
	stream <- &responses.ResponseChunk{OfResponseCompleted: &responses.ChunkResponse[constants.ChunkTypeResponseCompleted]{Response: completed}}
	close(stream)

	var acc agents.Accumulator
	resp, err := acc.ReadStream(t.Context(), stream, func(*responses.ResponseChunk) {})
	require.NoError(t, err)
	require.Equal(t, "Anthropic", resp.Provider)
	require.Equal(t, "claude-sonnet-4-5-20250929", resp.Model)
	require.Equal(t, "resp_1", resp.ID)
}

// Each model reply is stored with the model that wrote it and what that call
// cost; a reply no model wrote is stored with none.
func TestRepliesRecordTheirGeneration(t *testing.T) {
	ctx := t.Context()
	persistence := history.NewInMemoryConversationPersistence()
	manager := history.NewConversationManager(persistence)

	answered := textResponse("from claude")
	answered.ID, answered.Provider, answered.Model = "resp_1", "Anthropic", "claude-sonnet-4-5"
	answered.Usage = &responses.Usage{InputTokens: 100, OutputTokens: 20, TotalTokens: 120}
	routed := textResponse("from gemini")
	routed.Provider, routed.Model = "Gemini", "gemini-2.5-flash"
	llm := &scriptedLLM{script: []*responses.Response{answered, routed, textResponse("from a middleware")}}
	a := newScriptedAgent("test", llm, manager, streambroker.NewMemoryStreamBroker(), nil, nil)

	for _, text := range []string{"one", "two", "three"} {
		_, err := a.ExecuteLocal(ctx, &agents.AgentInput{Principal: agents.Principal{Namespace: "ns"}, ThreadID: "thread", Message: userMessage(text)})
		require.NoError(t, err)
	}

	rows, err := persistence.LoadTranscript(ctx, principal.Principal{Namespace: "ns"}, "thread")
	require.NoError(t, err)
	var gens []*history.Message
	for _, row := range rows {
		for i := range row.Messages {
			if row.Messages[i].SenderID == "test" {
				gens = append(gens, &row.Messages[i])
			}
		}
	}
	require.Len(t, gens, 3)
	require.Equal(t, "Anthropic", gens[0].Generation.Provider)
	require.Equal(t, "claude-sonnet-4-5", gens[0].Generation.Model)
	require.Equal(t, "resp_1", gens[0].Generation.ResponseID)
	require.Equal(t, 120, gens[0].Generation.Usage.TotalTokens)
	require.Equal(t, "Gemini", gens[1].Generation.Provider)
	require.Nil(t, gens[2].Generation, "a reply no model wrote names no model")
}

// A reply's reasoning is stored with the provider that produced it, for the
// gateway to keep it from any other.
func TestReplyReasoningNamesItsProvider(t *testing.T) {
	ctx := t.Context()
	persistence := history.NewInMemoryConversationPersistence()
	manager := history.NewConversationManager(persistence)

	resp := textResponse("done")
	resp.Provider, resp.Model = "Anthropic", "claude-sonnet-4-5"
	sig := "claude-signature"
	resp.Output = append([]responses.OutputMessageUnion{{OfReasoning: &responses.ReasoningMessage{ID: "rs_1", EncryptedContent: &sig}}}, resp.Output...)
	a := newScriptedAgent("test", &scriptedLLM{script: []*responses.Response{resp}}, manager, streambroker.NewMemoryStreamBroker(), nil, nil)
	_, err := a.ExecuteLocal(ctx, &agents.AgentInput{Principal: agents.Principal{Namespace: "ns"}, ThreadID: "thread", Message: userMessage("hi")})
	require.NoError(t, err)

	rows, err := persistence.LoadTranscript(ctx, principal.Principal{Namespace: "ns"}, "thread")
	require.NoError(t, err)
	var tagged []string
	for _, row := range rows {
		for _, bundle := range row.Messages {
			for _, m := range bundle.Messages {
				if m.OfReasoning != nil {
					tagged = append(tagged, m.OfReasoning.Provider)
				}
			}
		}
	}
	require.Equal(t, []string{"Anthropic"}, tagged)
}
