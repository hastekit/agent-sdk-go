package hastekitgateway

import (
	"context"
	"errors"

	"github.com/hastekit/agent-sdk-go/pkg/gateway"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
)

var _ gateway.LLMGatewayAdapter = (*ExternalLLMGateway)(nil)

// HandleRequest sends r to the agent-server's endpoint for its modality. The
// caller is identified by its virtual key; r.Principal stays on this side.
func (p *ExternalLLMGateway) HandleRequest(ctx context.Context, providerName llm.ProviderName, key string, r *llm.Request) (*llm.Response, error) {
	var (
		out = &llm.Response{}
		err error
	)
	switch {
	case r.OfResponsesInput != nil:
		out.OfResponsesOutput, err = p.NewResponses(ctx, providerName, key, r.OfResponsesInput)
	case r.OfEmbeddingsInput != nil:
		out.OfEmbeddingsOutput, err = p.NewEmbedding(ctx, providerName, key, r.OfEmbeddingsInput)
	case r.OfChatCompletionInput != nil:
		out.OfChatCompletionOutput, err = p.NewChatCompletion(ctx, providerName, key, r.OfChatCompletionInput)
	case r.OfSpeech != nil:
		out.OfSpeech, err = p.NewSpeech(ctx, providerName, key, r.OfSpeech)
	case r.OfTranscription != nil:
		out.OfTranscription, err = p.NewTranscription(ctx, providerName, key, r.OfTranscription)
	case r.OfImageGeneration != nil:
		out.OfImageGeneration, err = p.NewImageGeneration(ctx, providerName, key, r.OfImageGeneration)
	case r.OfImageEdit != nil:
		out.OfImageEdit, err = p.NewImageEdit(ctx, providerName, key, r.OfImageEdit)
	case r.OfDecision != nil:
		out.OfDecision, err = p.NewDecision(ctx, providerName, key, r.OfDecision)
	default:
		return nil, errors.New("invalid request")
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// HandleStreamingRequest is HandleRequest for the modalities that stream.
func (p *ExternalLLMGateway) HandleStreamingRequest(ctx context.Context, providerName llm.ProviderName, key string, r *llm.Request) (*llm.StreamingResponse, error) {
	var (
		out = &llm.StreamingResponse{}
		err error
	)
	switch {
	case r.OfResponsesInput != nil:
		out.ResponsesStreamData, err = p.NewStreamingResponses(ctx, providerName, key, r.OfResponsesInput)
	case r.OfChatCompletionInput != nil:
		out.ChatCompletionStreamData, err = p.NewStreamingChatCompletion(ctx, providerName, key, r.OfChatCompletionInput)
	case r.OfSpeech != nil:
		out.SpeechStreamData, err = p.NewStreamingSpeech(ctx, providerName, key, r.OfSpeech)
	default:
		return nil, errors.New("invalid request")
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}
