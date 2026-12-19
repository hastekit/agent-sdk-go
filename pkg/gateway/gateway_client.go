package gateway

import (
	"context"
	"errors"
	"strings"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/chat_completion"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/decisions"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/embeddings"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/image_edit"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/image_generation"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/speech"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/transcription"
	utils2 "github.com/hastekit/agent-sdk-go/pkg/utils"
)

// LLMGatewayAdapter is what an LLMClient sends its requests through. The
// request names who it is for (llm.Request.Principal), so an adapter needs
// nothing from the context to tell. *LLMGateway is the in-process one.
type LLMGatewayAdapter interface {
	HandleRequest(ctx context.Context, providerName llm.ProviderName, key string, r *llm.Request) (*llm.Response, error)
	HandleStreamingRequest(ctx context.Context, providerName llm.ProviderName, key string, r *llm.Request) (*llm.StreamingResponse, error)
}

// LLMClient wraps an LLMGatewayAdapter and provides a high-level interface
type LLMClient struct {
	LLMGatewayAdapter
	configStore ConfigStore

	provider llm.ProviderName
	key      string
	model    string

	// call is what For bound this client to.
	call llm.Call
}

var _ llm.CallProvider = (*LLMClient)(nil)

type LLMClientOption func(*LLMClient)

func WithKey(key string) LLMClientOption {
	return func(c *LLMClient) {
		c.key = key
	}
}

func WithModel(providerName llm.ProviderName, model string) LLMClientOption {
	return func(c *LLMClient) {
		c.provider = providerName
		c.model = model
	}
}

// NewLLMClient creates a new LLM client with the given provider.
func NewLLMClient(p LLMGatewayAdapter, configStore ConfigStore, opts ...LLMClientOption) *LLMClient {
	cli := &LLMClient{
		LLMGatewayAdapter: p,
		configStore:       configStore,
	}

	for _, opt := range opts {
		opt(cli)
	}

	return cli
}

// For returns a client making its requests for call: the same adapter and
// config store, for call's principal, sent to call's target when it names one.
// A key bound to a different provider is never reused for a target.
func (c *LLMClient) For(call llm.Call) llm.Provider {
	bound := *c
	bound.call = call
	return &bound
}

func (c *LLMClient) NewResponses(ctx context.Context, in *responses.Request) (*responses.Response, error) {
	providerName, key, model, err := c.route(ctx, in.Model)
	if err != nil {
		return nil, err
	}
	in = c.ownRequest(in)
	in.Model = model
	in.Stream = utils2.Ptr(false)
	in.Store = utils2.Ptr(false)

	resp, err := c.HandleRequest(ctx, providerName, key, c.request(&llm.Request{OfResponsesInput: in}))
	if err != nil {
		return nil, err
	}
	// A gateway that did not say who answered (a remote one, say) answered
	// with the route taken here.
	if resp.OfResponsesOutput != nil {
		stampResponse(resp.OfResponsesOutput, string(providerName), model)
	}
	return resp.OfResponsesOutput, nil
}

// NewStreamingResponses invokes the LLM and streams responses via callback
func (c *LLMClient) NewStreamingResponses(ctx context.Context, in *responses.Request) (chan *responses.ResponseChunk, error) {
	providerName, key, model, err := c.route(ctx, in.Model)
	if err != nil {
		return nil, err
	}
	in = c.ownRequest(in)
	in.Model = model
	in.Stream = utils2.Ptr(true)
	in.Store = utils2.Ptr(false)

	resp, err := c.HandleStreamingRequest(ctx, providerName, key, c.request(&llm.Request{OfResponsesInput: in}))
	if err != nil {
		return nil, err
	}
	if resp.ResponsesStreamData == nil {
		return nil, nil
	}
	return stampStream(resp.ResponsesStreamData, string(providerName), model), nil
}

func (c *LLMClient) NewEmbedding(ctx context.Context, in *embeddings.Request) (*embeddings.Response, error) {
	providerName, key, model, err := c.route(ctx, in.Model)
	if err != nil {
		return nil, err
	}
	in.Model = model

	resp, err := c.HandleRequest(ctx, providerName, key, c.request(&llm.Request{OfEmbeddingsInput: in}))
	if err != nil {
		return nil, err
	}
	return resp.OfEmbeddingsOutput, nil
}

func (c *LLMClient) NewChatCompletion(ctx context.Context, in *chat_completion.Request) (*chat_completion.Response, error) {
	providerName, key, model, err := c.route(ctx, in.Model)
	if err != nil {
		return nil, err
	}
	in.Model = model

	resp, err := c.HandleRequest(ctx, providerName, key, c.request(&llm.Request{OfChatCompletionInput: in}))
	if err != nil {
		return nil, err
	}
	return resp.OfChatCompletionOutput, nil
}

func (c *LLMClient) NewStreamingChatCompletion(ctx context.Context, in *chat_completion.Request) (chan *chat_completion.ResponseChunk, error) {
	providerName, key, model, err := c.route(ctx, in.Model)
	if err != nil {
		return nil, err
	}
	in.Model = model

	resp, err := c.HandleStreamingRequest(ctx, providerName, key, c.request(&llm.Request{OfChatCompletionInput: in}))
	if err != nil {
		return nil, err
	}
	return resp.ChatCompletionStreamData, nil
}

func (c *LLMClient) NewSpeech(ctx context.Context, in *speech.Request) (*speech.Response, error) {
	providerName, key, model, err := c.route(ctx, in.Model)
	if err != nil {
		return nil, err
	}
	in.Model = model

	resp, err := c.HandleRequest(ctx, providerName, key, c.request(&llm.Request{OfSpeech: in}))
	if err != nil {
		return nil, err
	}
	return resp.OfSpeech, nil
}

func (c *LLMClient) NewStreamingSpeech(ctx context.Context, in *speech.Request) (chan *speech.ResponseChunk, error) {
	providerName, key, model, err := c.route(ctx, in.Model)
	if err != nil {
		return nil, err
	}
	in.Model = model

	resp, err := c.HandleStreamingRequest(ctx, providerName, key, c.request(&llm.Request{OfSpeech: in}))
	if err != nil {
		return nil, err
	}
	return resp.SpeechStreamData, nil
}

func (c *LLMClient) NewTranscription(ctx context.Context, in *transcription.Request) (*transcription.Response, error) {
	providerName, key, model, err := c.route(ctx, in.Model)
	if err != nil {
		return nil, err
	}
	in.Model = model

	resp, err := c.HandleRequest(ctx, providerName, key, c.request(&llm.Request{OfTranscription: in}))
	if err != nil {
		return nil, err
	}
	return resp.OfTranscription, nil
}

func (c *LLMClient) NewImageGeneration(ctx context.Context, in *image_generation.Request) (*image_generation.Response, error) {
	providerName, key, model, err := c.route(ctx, in.Model)
	if err != nil {
		return nil, err
	}
	in.Model = model

	resp, err := c.HandleRequest(ctx, providerName, key, c.request(&llm.Request{OfImageGeneration: in}))
	if err != nil {
		return nil, err
	}
	return resp.OfImageGeneration, nil
}

func (c *LLMClient) NewImageEdit(ctx context.Context, in *image_edit.Request) (*image_edit.Response, error) {
	providerName, key, model, err := c.route(ctx, in.Model)
	if err != nil {
		return nil, err
	}
	in.Model = model

	resp, err := c.HandleRequest(ctx, providerName, key, c.request(&llm.Request{OfImageEdit: in}))
	if err != nil {
		return nil, err
	}
	return resp.OfImageEdit, nil
}

// NewDecision asks a decision model typed questions about an input.
func (c *LLMClient) NewDecision(ctx context.Context, in *decisions.Request) (*decisions.Response, error) {
	providerName, key, model, err := c.route(ctx, in.Model)
	if err != nil {
		return nil, err
	}
	copied := *in
	copied.Model = model

	resp, err := c.HandleRequest(ctx, providerName, key, c.request(&llm.Request{OfDecision: &copied}))
	if err != nil {
		return nil, err
	}
	return resp.OfDecision, nil
}

// request names who r is for.
func (c *LLMClient) request(r *llm.Request) *llm.Request {
	r.Principal = c.call.Principal
	return r
}

// ownRequest copies in when the call names a target, so sending it elsewhere
// leaves the caller's request as it was.
func (c *LLMClient) ownRequest(in *responses.Request) *responses.Request {
	if c.call.Target == "" {
		return in
	}
	out := *in
	return &out
}

// route picks the provider, API key and model for a request naming requested.
func (c *LLMClient) route(ctx context.Context, requested string) (llm.ProviderName, string, string, error) {
	providerName, model, err := c.getProviderAndModelName(requested)
	if err != nil {
		return "", "", "", err
	}
	return providerName, c.getKey(ctx, providerName), model, nil
}

func (c *LLMClient) getKey(ctx context.Context, providerName llm.ProviderName) string {
	// The client's own key is for the provider it was bound to.
	if c.key != "" && (c.call.Target == "" || providerName == c.provider) {
		return c.key
	}

	if c.configStore == nil {
		return ""
	}

	providerConfig, err := c.configStore.GetProviderConfig(ctx, c.call.Principal, providerName, "")
	if err != nil {
		return ""
	}

	return SelectAPIKey(providerConfig)
}

// SelectAPIKey picks one of a provider's configured keys, weighted by
// APIKeyConfig.Weight. It is exported for middleware.Fallback, which has to
// resolve a key for a provider the caller never named.
func SelectAPIKey(cfg *ProviderConfig) string {
	if cfg == nil || len(cfg.ApiKeys) == 0 {
		return ""
	}

	if len(cfg.ApiKeys) == 1 {
		return cfg.ApiKeys[0].APIKey
	}

	// Weight random selection
	weights := make([]int, len(cfg.ApiKeys))
	for idx, key := range cfg.ApiKeys {
		weights[idx] = key.Weight
	}

	return cfg.ApiKeys[utils2.WeightedRandomIndex(weights)].APIKey
}

func (c *LLMClient) getProviderAndModelName(input string) (llm.ProviderName, string, error) {
	if target := c.call.Target; target != "" {
		parts := strings.SplitN(target, "/", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return "", "", errors.New("model target must be Provider/model")
		}
		return llm.ProviderName(parts[0]), parts[1], nil
	}

	if c.provider != "" {
		return c.provider, c.model, nil
	}

	frag := strings.SplitN(input, "/", 2)
	if len(frag) != 2 {
		return "", "", errors.New("invalid input")
	}

	return llm.ProviderName(frag[0]), frag[1], nil
}
