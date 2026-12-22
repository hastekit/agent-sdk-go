package elevenlabs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/transcription"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
)

func TestNewTranscriptionKeepsDuration(t *testing.T) {
	for body, want := range map[string]transcription.Response{
		`{"language_code":"en","text":"hi","audio_duration_secs":11.93}`: {Text: "hi", Language: utils.Ptr("en"), Duration: utils.Ptr(11.93)},
		`{"text":"hi","audio_duration_secs":null}`:                       {Text: "hi"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(body))
		}))
		client := NewClient(&ClientOptions{BaseURL: server.URL, ApiKey: "test"})
		got, err := client.NewTranscription(context.Background(), &transcription.Request{Audio: []byte("a")})
		if err != nil {
			t.Fatalf("NewTranscription: %v", err)
		}
		server.Close()
		if !reflect.DeepEqual(*got, want) {
			t.Errorf("response = %+v, want %+v", *got, want)
		}
	}
}
