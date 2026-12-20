package providers_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/chat_completion"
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
				"channel": property("c"), "start": property("s"), "end": property("e"),
				"filters": map[string]any{
					"type":       "object",
					"properties": map[string]any{"genre": property("g"), "rating": property("r"), "language": property("l")},
				},
				"items": map[string]any{"type": "array", "items": map[string]any{"$ref": "#/$defs/item"}},
			},
			"$defs": map[string]any{
				"item": map[string]any{
					"type":       "object",
					"properties": map[string]any{"title": property("t"), "duration": property("d"), "slot": property("s")},
				},
				"other": property("o"),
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
			{OfOutputMessage: &responses.OutputMessage{
				ID: "msg_1", Role: constants.RoleAssistant,
				Content: &responses.OutputContent{{OfOutputText: &responses.OutputTextContent{
					Text: "Let me look.",
					Annotations: []responses.Annotation{{
						Type: "url_citation", URL: "https://example.com",
						ExtraParams: map[string]any{"a": 1, "b": 2, "c": 3, "d": 4},
					}},
				}}},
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
			Metadata:    map[string]string{"a": "1", "b": "2", "c": "3", "d": "4"},
			ExtraFields: map[string]any{"e": 1, "f": 2, "g": map[string]any{"h": 1, "i": 2, "j": 3}},
		},
	}
}

type chatCompletionProvider interface {
	NewChatCompletion(ctx context.Context, in *chat_completion.Request) (*chat_completion.Response, error)
	NewStreamingChatCompletion(ctx context.Context, in *chat_completion.Request) (chan *chat_completion.ResponseChunk, error)
}

func chatCompletionHistory() *chat_completion.Request {
	in := toolCallHistory()
	return &chat_completion.Request{
		Model: "test-model",
		Messages: []chat_completion.ChatCompletionMessageUnion{{OfUser: &chat_completion.UserChatCompletionMessageUnion{
			Role:    constants.RoleUser,
			Content: chat_completion.UserMessageContentUnion{OfString: utils.Ptr("What is on?")},
		}}},
		Tools: []any{map[string]any{"type": "function", "function": map[string]any{
			"name": "search", "description": "Search", "parameters": in.Tools[0].OfFunction.Parameters,
		}}},
		ResponseFormat: in.Text.Format,
		Metadata:       in.Metadata,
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

	check := func(name string, send func()) {
		t.Run(name, func(t *testing.T) {
			var first string
			for i := range 50 {
				body = nil
				send()
				require.Contains(t, string(body), "channel")
				if i == 0 {
					first = string(body)
				}
				require.Equal(t, first, string(body), "request %d differs", i)
			}
		})
	}

	ctx := context.Background()
	openaiClient := openai.NewClient(&openai.ClientOptions{BaseURL: server.URL})
	openaicompatClient := openaicompat.NewClient(&openaicompat.ClientOptions{BaseURL: server.URL})

	for name, provider := range map[string]responsesProvider{
		"anthropic":    anthropic.NewClient(&anthropic.ClientOptions{BaseURL: server.URL}),
		"bedrock":      bedrock.NewClient(&bedrock.ClientOptions{BaseURL: server.URL}),
		"gemini":       gemini.NewClient(&gemini.ClientOptions{BaseURL: server.URL}),
		"openai":       openaiClient,
		"openaicompat": openaicompatClient,
		"xai":          xai.NewClient(&xai.ClientOptions{BaseURL: server.URL}),
	} {
		check(name+"/responses", func() { _, _ = provider.NewResponses(ctx, toolCallHistory()) })
		check(name+"/responses-streaming", func() { _, _ = provider.NewStreamingResponses(ctx, toolCallHistory()) })
	}

	for name, provider := range map[string]chatCompletionProvider{
		"openai":       openaiClient,
		"openaicompat": openaicompatClient,
	} {
		check(name+"/chat", func() { _, _ = provider.NewChatCompletion(ctx, chatCompletionHistory()) })
		check(name+"/chat-streaming", func() { _, _ = provider.NewStreamingChatCompletion(ctx, chatCompletionHistory()) })
	}
}
