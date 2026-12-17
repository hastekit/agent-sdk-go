package gateway

import (
	"context"
	"testing"

	"github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/providers/openai/openai_responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
)

// capturingProvider records the request it was handed.
type capturingProvider struct {
	llm.Provider
	got *responses.Request
}

func (p *capturingProvider) NewStreamingResponses(_ context.Context, in *responses.Request) (chan *responses.ResponseChunk, error) {
	p.got = in
	ch := make(chan *responses.ResponseChunk)
	close(ch)
	return ch, nil
}

func claudeThenGPTHistory() *responses.Request {
	return &responses.Request{Input: responses.InputUnion{OfInputMessageList: responses.InputMessageList{
		responses.UserMessage("hi"),
		{OfReasoning: &responses.ReasoningMessage{ID: "rs_claude", EncryptedContent: utils.Ptr("claude-signature"), Provider: "Anthropic"}},
		{OfReasoning: &responses.ReasoningMessage{ID: "rs_gpt", EncryptedContent: utils.Ptr("gpt-blob"), Provider: "OpenAI"}},
		{OfReasoning: &responses.ReasoningMessage{ID: "rs_gpt2", EncryptedContent: utils.Ptr("gpt-blob"), Provider: "OpenAI",
			Summary: []responses.SummaryTextContent{{Text: "call the tool"}}}},
	}}}
}

// The provider actually called gets its own reasoning, and only the text of
// another provider's, all untagged.
func TestGatewaySendsAProviderOnlyItsOwnReasoning(t *testing.T) {
	g := NewLLMGateway(NewInMemoryConfigStore(nil))
	provider := &capturingProvider{}
	in := claudeThenGPTHistory()

	stream, err := g.handleStreamingResponsesRequest(t.Context(), llm.ProviderNameAnthropic, provider, in)
	require.NoError(t, err)
	for range stream {
	}

	var got []*responses.ReasoningMessage
	for _, m := range provider.got.Input.OfInputMessageList {
		if r := m.OfReasoning; r != nil {
			require.Empty(t, r.Provider)
			got = append(got, r)
		}
	}
	require.Len(t, got, 2, "foreign reasoning with no text is dropped")
	require.Equal(t, "rs_claude", got[0].ID)
	require.Equal(t, &responses.ReasoningMessage{Summary: []responses.SummaryTextContent{{Text: "call the tool"}}}, got[1])
	require.Len(t, in.Input.OfInputMessageList, 4, "the caller's request is left for a fallback")
}

// A provider client used without the gateway still never sends the tag.
func TestOpenAIRequestCarriesNoOriginTag(t *testing.T) {
	body, err := sonic.Marshal(openai_responses.NativeRequestToRequest(claudeThenGPTHistory()))
	require.NoError(t, err)
	require.NotContains(t, string(body), `"provider"`)
}
