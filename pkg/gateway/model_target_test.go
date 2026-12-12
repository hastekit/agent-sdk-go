package gateway

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/stretchr/testify/require"
)

// targetAdapter records what the client sent through it.
type targetAdapter struct {
	LLMGatewayAdapter
	provider   llm.ProviderName
	key, model string
	who        principal.Principal
}

func (a *targetAdapter) HandleStreamingRequest(_ context.Context, p llm.ProviderName, key string, r *llm.Request) (*llm.StreamingResponse, error) {
	a.provider, a.key, a.model, a.who = p, key, r.OfResponsesInput.Model, r.Principal
	ch := make(chan *responses.ResponseChunk)
	close(ch)
	return &llm.StreamingResponse{ResponsesStreamData: ch}, nil
}

// principalStore records who each provider config was asked for.
type principalStore struct {
	ConfigStore
	who []principal.Principal
}

func (s *principalStore) GetProviderConfig(ctx context.Context, who principal.Principal, p llm.ProviderName, key string) (*ProviderConfig, error) {
	s.who = append(s.who, who)
	return s.ConfigStore.GetProviderConfig(ctx, who, p, key)
}

func TestExplicitModelTargetDoesNotChangeBoundModelOrReuseItsKey(t *testing.T) {
	adapter := &targetAdapter{}
	store := NewInMemoryConfigStore([]ProviderConfig{{ProviderName: llm.ProviderNameAnthropic, ApiKeys: []*APIKeyConfig{{APIKey: "other-key"}}}})
	client := NewLLMClient(adapter, store, WithModel(llm.ProviderNameOpenAI, "primary"), WithKey("primary-key"))
	request := &responses.Request{Model: "history-model"}
	_, err := client.For(llm.Call{Target: "Anthropic/backup"}).NewStreamingResponses(t.Context(), request)
	require.NoError(t, err)
	require.Equal(t, llm.ProviderNameAnthropic, adapter.provider)
	require.Equal(t, "other-key", adapter.key)
	require.Equal(t, "backup", adapter.model)
	require.Equal(t, "history-model", request.Model)
	_, err = client.NewStreamingResponses(t.Context(), &responses.Request{})
	require.NoError(t, err)
	require.Equal(t, "primary", adapter.model)
	require.Equal(t, "primary-key", adapter.key)

	_, err = client.For(llm.Call{Target: "backup"}).NewStreamingResponses(t.Context(), request)
	require.ErrorContains(t, err, "model target must be Provider/model")
}

// A bound client names its principal on the request it sends and to the
// config store it picks a key from, and leaves the client it came from alone.
func TestBoundClientNamesItsPrincipal(t *testing.T) {
	adapter := &targetAdapter{}
	store := &principalStore{ConfigStore: NewInMemoryConfigStore([]ProviderConfig{{ProviderName: llm.ProviderNameOpenAI, ApiKeys: []*APIKeyConfig{{APIKey: "key"}}}})}
	client := NewLLMClient(adapter, store, WithModel(llm.ProviderNameOpenAI, "primary"))
	who := principal.Principal{ID: "ada@acme.io", Attributes: map[string]string{"tenant": "acme"}}

	_, err := client.For(llm.Call{Principal: who}).NewStreamingResponses(t.Context(), &responses.Request{})
	require.NoError(t, err)
	require.Equal(t, who, adapter.who)
	require.Equal(t, []principal.Principal{who}, store.who)

	_, err = client.NewStreamingResponses(t.Context(), &responses.Request{})
	require.NoError(t, err)
	require.True(t, adapter.who.IsZero(), "binding must not change the client it came from")
}

// The gateway asks its config store for the provider on behalf of whoever the
// request names.
func TestGatewayResolvesTheProviderForTheRequestsPrincipal(t *testing.T) {
	store := &principalStore{ConfigStore: NewInMemoryConfigStore([]ProviderConfig{{ProviderName: llm.ProviderNameOpenAI, ApiKeys: []*APIKeyConfig{{APIKey: "key"}}}})}
	who := principal.Principal{Attributes: map[string]string{"tenant": "acme"}}

	_, err := NewLLMGateway(store).getProvider(t.Context(), llm.ProviderNameOpenAI, &llm.Request{Principal: who}, "key")
	require.NoError(t, err)
	require.Equal(t, []principal.Principal{who}, store.who)
}
