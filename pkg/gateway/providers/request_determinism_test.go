package providers_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/providers/anthropic"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/providers/bedrock"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/providers/gemini"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/providers/openai"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/providers/openaicompat"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/providers/xai"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
)

type responsesProvider interface {
	NewResponses(ctx context.Context, in *responses.Request) (*responses.Response, error)
	NewStreamingResponses(ctx context.Context, in *responses.Request) (chan *responses.ResponseChunk, error)
}

const toolCallArguments = `{"channel":"news","start":"06:00","end":"09:00","filters":{"genre":"live","rating":"U","language":"en","region":"IN"},"items":[{"id":1,"title":"a","duration":30,"slot":"x"}]}`

// toolCallHistory is built afresh each time, as it is when loaded from storage.
func toolCallHistory() *responses.Request {
	property := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description, "minLength": 1, "maxLength": 9}
	}
	schema := func() map[string]any {
		return map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"channel"},
			"properties": map[string]any{
				"channel": property("c"), "start": property("s"), "end": property("e"), "filters": property("f"),
			},
		}
	}

	return &responses.Request{
		Model:        "test-model",
		Instructions: utils.Ptr("You are a scheduler."),
		Tools: []responses.ToolUnion{{OfFunction: &responses.FunctionTool{
			Name: "search", Description: utils.Ptr("Search"), Parameters: schema(),
		}}},
		Input: responses.InputUnion{OfInputMessageList: responses.InputMessageList{
			{OfEasyInput: &responses.EasyMessage{
				Role:    constants.RoleUser,
				Content: responses.EasyInputContentUnion{OfString: utils.Ptr("What is on?")},
			}},
			{OfFunctionCall: &responses.FunctionCallMessage{
				ID: "fc_1", CallID: "call_1", Name: "search", Arguments: toolCallArguments,
			}},
			{OfFunctionCallOutput: &responses.FunctionCallOutputMessage{
				ID: "fco_1", CallID: "call_1",
				Output: responses.FunctionCallOutputContentUnion{OfString: utils.Ptr("nothing")},
			}},
		}},
		Parameters: responses.Parameters{
			Text: &responses.TextFormat{Format: map[string]any{
				"type": "json_schema", "name": "out", "strict": false, "schema": schema(),
			}},
			Metadata: map[string]string{"a": "1", "b": "2", "c": "3", "d": "4"},
		},
	}
}

// A provider caches by prompt prefix, so one history must always give the same bytes.
func TestRequestBodyIsDeterministic(t *testing.T) {
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"stop"}}`))
	}))
	defer server.Close()

	for name, provider := range map[string]responsesProvider{
		"anthropic":    anthropic.NewClient(&anthropic.ClientOptions{BaseURL: server.URL}),
		"bedrock":      bedrock.NewClient(&bedrock.ClientOptions{BaseURL: server.URL}),
		"gemini":       gemini.NewClient(&gemini.ClientOptions{BaseURL: server.URL}),
		"openai":       openai.NewClient(&openai.ClientOptions{BaseURL: server.URL}),
		"openaicompat": openaicompat.NewClient(&openaicompat.ClientOptions{BaseURL: server.URL}),
		"xai":          xai.NewClient(&xai.ClientOptions{BaseURL: server.URL}),
	} {
		for mode, send := range map[string]func(*responses.Request){
			"non-streaming": func(in *responses.Request) { _, _ = provider.NewResponses(context.Background(), in) },
			"streaming":     func(in *responses.Request) { _, _ = provider.NewStreamingResponses(context.Background(), in) },
		} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				var first string
				for i := range 50 {
					body = nil
					send(toolCallHistory())
					require.Contains(t, string(body), "channel")
					if i == 0 {
						first = string(body)
					}
					require.Equal(t, first, string(body), "request %d differs", i)
				}
			})
		}
	}
}
