package bedrock_responses

import (
	"strings"
	"testing"

	"github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
)

// Bedrock takes tool use ids of [a-zA-Z0-9_-] up to 64 long; a Gemini call id
// (a uuid and the tool's name) can be longer.
func TestToolUseIDsFitBedrock(t *testing.T) {
	id := "0f8c3a52-6c1e-4f43-9b8e-3d4f5a6b7c8d_planner__get_schedule_for_channel_and_day"
	out := NativeRequestToConverseRequest(&responses.Request{Model: "anthropic.claude", Input: responses.InputUnion{OfInputMessageList: responses.InputMessageList{
		responses.UserMessage("schedule?"),
		{OfFunctionCall: &responses.FunctionCallMessage{CallID: id, Name: "planner__get_schedule_for_channel_and_day", Arguments: "{}"}},
		{OfFunctionCallOutput: &responses.FunctionCallOutputMessage{CallID: id, Output: responses.FunctionCallOutputContentUnion{OfString: utils.Ptr("ok")}}},
	}}})
	body, err := sonic.MarshalString(out)
	require.NoError(t, err)
	safe := responses.SafeToolCallID(id, bedrockToolUseIDMax)
	require.LessOrEqual(t, len(safe), 64)
	require.Equal(t, 2, strings.Count(body, `"toolUseId":"`+safe+`"`), "the call and its result carry the same id")
}

// Unsigned reasoning goes in as marked text, not as an unsigned reasoning block.
func TestUnsignedReasoningBecomesText(t *testing.T) {
	msg := convertReasoningToAssistant(&responses.ReasoningMessage{Summary: []responses.SummaryTextContent{{Text: "use the tool"}}})
	require.Nil(t, msg.Content[0].ReasoningContent)
	require.Equal(t, "<thinking>\nuse the tool\n</thinking>", *msg.Content[0].Text)
}
