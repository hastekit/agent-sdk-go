package agents

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/stretchr/testify/require"
)

// streamingProvider answers every call with one text delta and a completed
// response, and records who the call's context says it is for.
type streamingProvider struct {
	llm.Provider
	who   principal.Principal
	named bool
}

func (p *streamingProvider) NewStreamingResponses(ctx context.Context, _ *responses.Request) (chan *responses.ResponseChunk, error) {
	p.who, p.named = principal.FromContext(ctx)
	stream := make(chan *responses.ResponseChunk, 2)
	stream <- &responses.ResponseChunk{OfOutputTextDelta: &responses.ChunkOutputText[constants.ChunkTypeOutputTextDelta]{Delta: "hi"}}
	stream <- completedChunk(responses.OutputMessageUnion{OfOutputMessage: &responses.OutputMessage{
		ID: "msg_1", Role: constants.RoleAssistant,
		Content: &responses.OutputContent{{OfOutputText: &responses.OutputTextContent{Text: "hi"}}},
	}})
	close(stream)
	return stream, nil
}

// The provider call is where the run's principal goes onto the context, for
// the gateway and its config store.
func TestInvokeModelCall_PutsThePrincipalOnTheProvidersContext(t *testing.T) {
	who := Principal{Tenant: "acme", Subject: "ada@acme.io"}
	provider := &streamingProvider{}

	_, err := InvokeModelCall(t.Context(), provider, &ModelCall{Principal: who}, &responses.Request{}, func(*responses.ResponseChunk) {})
	require.NoError(t, err)
	require.True(t, provider.named)
	require.Equal(t, who, provider.who)

	_, err = InvokeModelCall(t.Context(), provider, &ModelCall{}, &responses.Request{}, func(*responses.ResponseChunk) {})
	require.NoError(t, err)
	require.False(t, provider.named, "a run for nobody names nobody")
}

// Only the loop's own calls stream: a call with a purpose is answered in full
// and publishes nothing.
func TestInvokeModelCall_OnlyTheLoopsCallsStream(t *testing.T) {
	for purpose, wantChunks := range map[string]bool{"": true, ModelCallPurposeSummary: false} {
		published := 0
		resp, err := InvokeModelCall(t.Context(), &streamingProvider{}, &ModelCall{Purpose: purpose}, &responses.Request{}, func(*responses.ResponseChunk) { published++ })
		require.NoError(t, err)
		require.Len(t, resp.Output, 1, "the reply is whole either way")
		require.Equal(t, wantChunks, published > 0, "purpose %q", purpose)
	}
}
