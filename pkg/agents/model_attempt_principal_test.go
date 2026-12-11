package agents

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

// streamingProvider answers every call with one text delta and a completed
// response.
type streamingProvider struct {
	llm.Provider
	calls int
}

func (p *streamingProvider) NewStreamingResponses(context.Context, *responses.Request) (chan *responses.ResponseChunk, error) {
	p.calls++
	stream := make(chan *responses.ResponseChunk, 2)
	stream <- &responses.ResponseChunk{OfOutputTextDelta: &responses.ChunkOutputText[constants.ChunkTypeOutputTextDelta]{Delta: "hi"}}
	stream <- completedChunk(responses.OutputMessageUnion{OfOutputMessage: &responses.OutputMessage{
		ID: "msg_1", Role: constants.RoleAssistant,
		Content: &responses.OutputContent{{OfOutputText: &responses.OutputTextContent{Text: "hi"}}},
	}})
	close(stream)
	return stream, nil
}

// bindableProvider is a streamingProvider that can be bound to a call, and
// records each one it was bound to.
type bindableProvider struct {
	*streamingProvider
	bound *[]llm.Call
}

func (p bindableProvider) For(call llm.Call) llm.Provider {
	*p.bound = append(*p.bound, call)
	return p
}

// The provider call is where the run's principal is handed to the provider, as
// a value: nothing about who the call is for travels on the context.
func TestInvokeModelCall_BindsTheProviderToThePrincipal(t *testing.T) {
	who := Principal{ID: "ada@acme.io", Attributes: map[string]string{"tenant": "acme"}}
	var bound []llm.Call
	fakeLLM := bindableProvider{streamingProvider: &streamingProvider{}, bound: &bound}

	_, err := InvokeModelCall(t.Context(), fakeLLM, &ModelCall{Principal: who, Target: "Anthropic/backup"}, &responses.Request{}, func(*responses.ResponseChunk) {})
	require.NoError(t, err)
	require.Equal(t, []llm.Call{{Principal: who, Target: "Anthropic/backup"}}, bound)

	_, err = InvokeModelCall(t.Context(), fakeLLM, &ModelCall{}, &responses.Request{}, func(*responses.ResponseChunk) {})
	require.NoError(t, err)
	require.Len(t, bound, 1, "a run for nobody binds nothing")
	require.Equal(t, 2, fakeLLM.calls)
}

// A provider that cannot be bound is called as it is; only a target, which it
// could not honour, is refused.
func TestInvokeModelCall_APlainProviderIsCalledAsItIs(t *testing.T) {
	plain := &streamingProvider{}

	_, err := InvokeModelCall(t.Context(), plain, &ModelCall{Principal: Principal{Attributes: map[string]string{"tenant": "acme"}}}, &responses.Request{}, func(*responses.ResponseChunk) {})
	require.NoError(t, err)
	require.Equal(t, 1, plain.calls)

	_, err = InvokeModelCall(t.Context(), plain, &ModelCall{Target: "Anthropic/backup"}, &responses.Request{}, func(*responses.ResponseChunk) {})
	require.ErrorContains(t, err, "does not support explicit target")
	require.Equal(t, 1, plain.calls)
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
