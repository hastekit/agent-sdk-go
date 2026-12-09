package sdk

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/embeddings"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func testConfigs() []ProviderConfig {
	return []ProviderConfig{
		{
			ProviderName: ProviderOpenAI,
			ApiKeys:      []*APIKeyConfig{{Name: "default", APIKey: "openai-key"}},
		},
		{
			ProviderName: ProviderAnthropic,
			ApiKeys:      []*APIKeyConfig{{Name: "default", APIKey: "anthropic-key"}},
		},
	}
}

// marker is a custom middleware, standing in for whatever a user writes.
type marker struct{}

func (marker) HandleRequest(next gateway.RequestHandler) gateway.RequestHandler { return next }
func (marker) HandleStreamingRequest(next gateway.StreamingRequestHandler) gateway.StreamingRequestHandler {
	return next
}

// gatewayOf reaches for the adapter a bound model calls through, which is how
// these tests tell an inherited chain from a model's own.
func gatewayOf(t *testing.T, p llm.Provider) gateway.LLMGatewayAdapter {
	t.Helper()
	client, ok := p.(*gateway.LLMClient)
	require.True(t, ok, "Model should bind a *gateway.LLMClient")
	return client.LLMGatewayAdapter
}

// --- client ---------------------------------------------------------------

func TestClientInstallsNothingByDefault(t *testing.T) {
	client := NewLLMClient(testConfigs())

	assert.Empty(t, client.middleware, "middleware must be asked for")
}

func TestClientKeepsTheChainItWasGiven(t *testing.T) {
	retry := middleware.NewRetry(middleware.RetryConfig{})
	fallback := middleware.NewFallbackModels("Anthropic/claude-sonnet-4-5")

	client := NewLLMClient(testConfigs(), WithMiddleware(fallback, retry))

	require.Len(t, client.middleware, 2)
	assert.Same(t, fallback, client.middleware[0], "order is the caller's, outermost first")
	assert.Same(t, retry, client.middleware[1])
}

func TestClientAcceptsCustomMiddleware(t *testing.T) {
	client := NewLLMClient(testConfigs(), WithMiddleware(marker{}))

	require.Len(t, client.middleware, 1)
	assert.IsType(t, marker{}, client.middleware[0])
}

// Tracing is added by the client rather than asked for, so a caller supplying
// their own chain never loses it.
func TestClientAppendsTracingWithoutTouchingTheCallersSlice(t *testing.T) {
	chain := []Middleware{marker{}}

	NewLLMClient(testConfigs(), WithMiddleware(chain...))

	require.Len(t, chain, 1, "appending tracing must not write into the caller's slice")
}

// --- model scope ----------------------------------------------------------

func TestModelWithoutOptionsInheritsTheClientChain(t *testing.T) {
	client := NewLLMClient(testConfigs(), WithMiddleware(middleware.NewRetry(middleware.RetryConfig{})))

	model := client.Model("OpenAI/gpt-4o-mini")

	assert.Same(t, client.llmGateway, gatewayOf(t, model),
		"a model that asks for nothing should reuse the client's chain rather than rebuild it")
}

func TestModelWithMiddlewareGetsItsOwnChain(t *testing.T) {
	client := NewLLMClient(testConfigs())

	model := client.Model("OpenAI/gpt-4o-mini", WithMiddleware(marker{}))

	assert.NotSame(t, client.llmGateway, gatewayOf(t, model))
}

func TestModelWithoutMiddlewareGetsItsOwnChain(t *testing.T) {
	client := NewLLMClient(testConfigs(), WithMiddleware(middleware.NewRetry(middleware.RetryConfig{})))

	model := client.Model("OpenAI/gpt-4o-mini", WithoutMiddleware())

	assert.NotSame(t, client.llmGateway, gatewayOf(t, model),
		"a model dropping the chain must not keep calling through the client's")
}

func TestModelBindsTheProviderAndModel(t *testing.T) {
	client := NewLLMClient(testConfigs())

	bound, ok := client.Model("Anthropic/claude-sonnet-4-5", WithMiddleware(marker{})).(*gateway.LLMClient)

	require.True(t, ok)
	assert.NotNil(t, bound, "options must not cost the model its binding")
}

// --- model ids ------------------------------------------------------------

func TestModelIDParsing(t *testing.T) {
	cases := []struct {
		id       string
		provider ProviderName
		model    string
	}{
		{"OpenAI/gpt-4o-mini", ProviderOpenAI, "gpt-4o-mini"},
		{"Bedrock/us.anthropic.claude-sonnet-4-5-v1:0", ProviderBedrock, "us.anthropic.claude-sonnet-4-5-v1:0"},
		{"OpenRouter", ProviderOpenRouter, ""},
	}

	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			provider, model := llm.ParseModelID(tc.id)
			assert.Equal(t, tc.provider, provider)
			assert.Equal(t, tc.model, model)
		})
	}
}

// --- tracing ---------------------------------------------------------------

var (
	gatewayExporterOnce sync.Once
	gatewayExporter     *tracetest.InMemoryExporter
)

func recordingGatewaySpans(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()
	gatewayExporterOnce.Do(func() {
		gatewayExporter = tracetest.NewInMemoryExporter()
		otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(gatewayExporter)))
	})
	gatewayExporter.Reset()
	return gatewayExporter
}

// unreachableConfigs points OpenAI at a closed local port, so a call fails
// fast without leaving the machine but still passes through the chain.
func unreachableConfigs(t *testing.T) []ProviderConfig {
	t.Helper()
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL
	server.Close()
	return []ProviderConfig{{
		ProviderName: ProviderOpenAI,
		BaseURL:      url,
		ApiKeys:      []*APIKeyConfig{{Name: "default", APIKey: "openai-key"}},
	}}
}

func embedOnce(t *testing.T, model llm.Provider) {
	t.Helper()
	text := "hello"
	_, err := model.NewEmbedding(t.Context(), &embeddings.Request{Input: embeddings.InputUnion{OfString: &text}})
	require.Error(t, err, "the provider is unreachable")
}

func TestModelCallsAreTracedByDefault(t *testing.T) {
	cases := map[string][]LLMOption{
		"no chain":           nil,
		"custom chain":       {WithMiddleware(marker{})},
		"without middleware": {WithoutMiddleware()},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			exporter := recordingGatewaySpans(t)
			client := NewLLMClient(unreachableConfigs(t), opts...)

			embedOnce(t, client.Model("OpenAI/text-embedding-3-small"))

			assert.Len(t, exporter.GetSpans(), 1, "every model call should emit one gateway span")
		})
	}
}

func TestExplicitTracingIsNotInstalledTwice(t *testing.T) {
	exporter := recordingGatewaySpans(t)
	client := NewLLMClient(unreachableConfigs(t), WithMiddleware(middleware.NewTracing(), marker{}))

	embedOnce(t, client.Model("OpenAI/text-embedding-3-small"))

	assert.Len(t, exporter.GetSpans(), 1)
}
