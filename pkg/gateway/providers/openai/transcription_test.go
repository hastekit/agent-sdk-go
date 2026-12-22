package openai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/transcription"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
)

func TestNewTranscriptionKeepsUsage(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       transcription.Response
	}{
		{
			name: "billed by duration",
			body: `{"text":"hi","usage":{"type":"duration","seconds":12}}`,
			want: transcription.Response{Text: "hi", Duration: utils.Ptr(12.0)},
		},
		{
			name: "billed by tokens",
			body: `{"text":"hi","usage":{"type":"tokens","input_tokens":14,"input_token_details":{"text_tokens":0,"audio_tokens":14},"output_tokens":45,"total_tokens":59}}`,
			want: transcription.Response{Text: "hi", Usage: &transcription.Usage{PromptTokens: 14, CompletionTokens: 45, TotalTokens: 59}},
		},
		{
			name: "verbose_json has the exact duration",
			body: `{"text":"hi","language":"english","duration":11.93,"usage":{"type":"duration","seconds":12}}`,
			want: transcription.Response{Text: "hi", Language: utils.Ptr("english"), Duration: utils.Ptr(11.93)},
		},
		{
			name: "no usage",
			body: `{"text":"hi"}`,
			want: transcription.Response{Text: "hi"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			client := NewClient(&ClientOptions{BaseURL: server.URL, ApiKey: "test"})
			got, err := client.NewTranscription(context.Background(), &transcription.Request{Audio: []byte("a"), Model: "m"})
			if err != nil {
				t.Fatalf("NewTranscription: %v", err)
			}
			if !reflect.DeepEqual(*got, tc.want) {
				t.Errorf("response = %+v, want %+v", *got, tc.want)
			}
		})
	}
}
