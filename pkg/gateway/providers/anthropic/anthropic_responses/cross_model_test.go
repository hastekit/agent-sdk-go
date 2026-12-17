package anthropic_responses

import (
	"testing"

	"github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
)

// Another provider's tool call ids may hold characters Anthropic refuses in a
// tool_use id; the call and its result are rewritten alike.
func TestForeignToolCallIDsAreMadeSafe(t *testing.T) {
	out := NativeRequestToRequest(&responses.Request{Model: "claude-sonnet-4-6", Input: responses.InputUnion{OfInputMessageList: responses.InputMessageList{
		responses.UserMessage("weather?"),
		{OfFunctionCall: &responses.FunctionCallMessage{CallID: "functions.get_weather:0", Name: "get_weather", Arguments: "{}"}},
		{OfFunctionCallOutput: &responses.FunctionCallOutputMessage{CallID: "functions.get_weather:0", Output: responses.FunctionCallOutputContentUnion{OfString: utils.Ptr("18C")}}},
	}}})
	body, err := sonic.MarshalString(out)
	require.NoError(t, err)
	require.NotContains(t, body, "functions.get_weather:0")
	require.Contains(t, body, `"id":"functions_get_weather_0"`)
	require.Contains(t, body, `"tool_use_id":"functions_get_weather_0"`)
}

// A thinking budget with no effort used to panic.
func TestThinkingBudgetWithoutEffort(t *testing.T) {
	budget := &responses.ReasoningParam{BudgetTokens: utils.Ptr(2048)}
	adaptive := NativeRequestToRequest(&responses.Request{Model: "claude-sonnet-4-6", Parameters: responses.Parameters{Reasoning: budget}})
	require.Equal(t, "adaptive", *adaptive.Thinking.Type)

	manual := NativeRequestToRequest(&responses.Request{Model: "claude-haiku-4-5-20251001", Parameters: responses.Parameters{Reasoning: budget}})
	require.Equal(t, "enabled", *manual.Thinking.Type)
	require.Equal(t, 2048, *manual.Thinking.BudgetTokens, "an explicit budget is used")
}

// Another provider's reasoning has no Anthropic signature, so it goes in as
// marked text rather than as a thinking block.
func TestUnsignedReasoningBecomesMarkedText(t *testing.T) {
	out := NativeRequestToRequest(&responses.Request{Model: "claude-sonnet-4-6", Input: responses.InputUnion{OfInputMessageList: responses.InputMessageList{
		responses.UserMessage("weather?"),
		{OfReasoning: &responses.ReasoningMessage{Summary: []responses.SummaryTextContent{{Text: "use the tool"}}}},
	}}})
	body, err := sonic.MarshalString(out)
	require.NoError(t, err)
	require.NotContains(t, body, `"thinking"`)
	require.Contains(t, body, `"text":"<thinking>\nuse the tool\n</thinking>"`)
}
