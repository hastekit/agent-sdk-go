package gateway

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

func completedChunk(provider, model string) *responses.ResponseChunk {
	data := responses.ChunkResponseData{Id: "resp_1", Provider: provider}
	data.Model = model
	return &responses.ResponseChunk{OfResponseCompleted: &responses.ChunkResponse[constants.ChunkTypeResponseCompleted]{Response: data}}
}

// streamAdapter answers with the chunks it is given, as a remote gateway or a
// fallback below the client would.
type streamAdapter struct {
	LLMGatewayAdapter
	chunks []*responses.ResponseChunk
}

func (a *streamAdapter) HandleStreamingRequest(context.Context, llm.ProviderName, string, *llm.Request) (*llm.StreamingResponse, error) {
	ch := make(chan *responses.ResponseChunk, len(a.chunks))
	for _, c := range a.chunks {
		ch <- c
	}
	close(ch)
	return &llm.StreamingResponse{ResponsesStreamData: ch}, nil
}

func lastCompleted(t *testing.T, stream chan *responses.ResponseChunk) responses.ChunkResponseData {
	t.Helper()
	var got *responses.ChunkResponseData
	for c := range stream {
		if c.OfResponseCompleted != nil {
			got = &c.OfResponseCompleted.Response
		}
	}
	require.NotNil(t, got)
	return *got
}

// A gateway that says nothing of who answered answered with the client's route.
func TestClientNamesItsRouteWhenTheGatewayDoesNot(t *testing.T) {
	adapter := &streamAdapter{chunks: []*responses.ResponseChunk{completedChunk("", "")}}
	client := NewLLMClient(adapter, NewInMemoryConfigStore(nil), WithModel(llm.ProviderNameOpenAI, "gpt-5"), WithKey("k"))
	stream, err := client.NewStreamingResponses(t.Context(), &responses.Request{})
	require.NoError(t, err)
	got := lastCompleted(t, stream)
	require.Equal(t, "OpenAI", got.Provider)
	require.Equal(t, "gpt-5", got.Model)
}

// What the gateway says answered wins over the route: after a fallback, the
// reply is the fallback's.
func TestClientKeepsWhoTheGatewaySaysAnswered(t *testing.T) {
	adapter := &streamAdapter{chunks: []*responses.ResponseChunk{completedChunk("Gemini", "gemini-2.5-flash")}}
	client := NewLLMClient(adapter, NewInMemoryConfigStore(nil), WithModel(llm.ProviderNameOpenAI, "gpt-5"), WithKey("k"))
	stream, err := client.NewStreamingResponses(t.Context(), &responses.Request{})
	require.NoError(t, err)
	got := lastCompleted(t, stream)
	require.Equal(t, "Gemini", got.Provider)
	require.Equal(t, "gemini-2.5-flash", got.Model)
}

func TestStampResponseFillsOnlyWhatIsMissing(t *testing.T) {
	resp := &responses.Response{Model: "claude-sonnet-4-5-20250929"}
	stampResponse(resp, "Anthropic", "claude-sonnet-4-5")
	require.Equal(t, "Anthropic", resp.Provider)
	require.Equal(t, "claude-sonnet-4-5-20250929", resp.Model, "the model the provider reported is kept")
}
