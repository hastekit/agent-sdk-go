package gemini

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/transcription"
)

func TestNewTranscriptionCountsThinkingAsOutput(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"hi"}]}}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":5,"thoughtsTokenCount":7,"totalTokenCount":32}}`))
	}))
	defer server.Close()

	client := NewClient(&ClientOptions{BaseURL: server.URL, ApiKey: "test"})
	got, err := client.NewTranscription(context.Background(), &transcription.Request{Audio: []byte("a")})
	if err != nil {
		t.Fatalf("NewTranscription: %v", err)
	}
	want := &transcription.Usage{PromptTokens: 20, CompletionTokens: 12, TotalTokens: 32}
	if got.Text != "hi" || !reflect.DeepEqual(got.Usage, want) {
		t.Errorf("text = %q, usage = %+v, want %+v", got.Text, got.Usage, want)
	}
}
