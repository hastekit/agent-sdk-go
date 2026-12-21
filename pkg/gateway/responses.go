package gateway

import (
	"context"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// Tracing for these requests is handled by middleware.Tracing, not inline.

func (g *LLMGateway) handleResponsesRequest(ctx context.Context, providerName llm.ProviderName, p llm.Provider, in *responses.Request) (*responses.Response, error) {
	resp, err := p.NewResponses(ctx, responses.ReasoningFor(in, string(providerName)))
	if resp != nil {
		stampResponse(resp, string(providerName), in.Model)
	}
	return resp, err
}

func (g *LLMGateway) handleStreamingResponsesRequest(ctx context.Context, providerName llm.ProviderName, p llm.Provider, in *responses.Request) (chan *responses.ResponseChunk, error) {
	stream, err := p.NewStreamingResponses(ctx, responses.ReasoningFor(in, string(providerName)))
	if err != nil || stream == nil {
		return stream, err
	}
	return stampStream(stream, string(providerName), in.Model), nil
}

// stampResponse names the provider and model that answered, where the
// response does not already.
func stampResponse(resp *responses.Response, provider, model string) {
	if resp.Provider == "" {
		resp.Provider = provider
	}
	if resp.Model == "" {
		resp.Model = model
	}
}

// stampStream names the provider and model that answered on the stream's
// response events, where they do not already.
func stampStream(in chan *responses.ResponseChunk, provider, model string) chan *responses.ResponseChunk {
	out := make(chan *responses.ResponseChunk)
	go func() {
		defer close(out)
		for chunk := range in {
			if data := responseData(chunk); data != nil {
				if data.Provider == "" {
					data.Provider = provider
				}
				if data.Model == "" {
					data.Model = model
				}
			}
			out <- chunk
		}
	}()
	return out
}

// responseData is the response a lifecycle chunk carries, or nil.
func responseData(chunk *responses.ResponseChunk) *responses.ChunkResponseData {
	switch {
	case chunk == nil:
		return nil
	case chunk.OfResponseCreated != nil:
		return &chunk.OfResponseCreated.Response
	case chunk.OfResponseInProgress != nil:
		return &chunk.OfResponseInProgress.Response
	case chunk.OfResponseCompleted != nil:
		return &chunk.OfResponseCompleted.Response
	}
	return nil
}
