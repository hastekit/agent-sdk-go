package responses

import (
	"strings"
	"testing"

	"github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
)

func TestSafeToolCallID(t *testing.T) {
	require.Equal(t, "toolu_01ABC", SafeToolCallID("toolu_01ABC", 0), "a valid id is unchanged")
	require.Equal(t, "functions_get_weather_0", SafeToolCallID("functions.get_weather:0", 0))
	require.Equal(t, "call", SafeToolCallID("", 0))

	long := "call_" + strings.Repeat("a", 115)
	cut := SafeToolCallID(long, 64)
	require.Len(t, cut, 64)
	require.Equal(t, cut, SafeToolCallID(long, 64), "a call and its result map the same way")
	require.NotEqual(t, cut, SafeToolCallID(long+"b", 64), "ids sharing a prefix stay distinct")
	require.Equal(t, long, SafeToolCallID(long, 0))
}

// A Gemini call's thought signature is the SDK's to keep, not part of
// OpenAI's API, which refuses it as an unknown parameter.
func TestWithoutSDKFieldsDropsThoughtSignatures(t *testing.T) {
	in := &Request{Input: InputUnion{OfInputMessageList: InputMessageList{
		{OfFunctionCall: &FunctionCallMessage{CallID: "c1", Name: "get_weather", Arguments: "{}", ThoughtSignature: utils.Ptr("gemini-sig")}},
	}}}
	body, err := sonic.Marshal(WithoutSDKFields(in))
	require.NoError(t, err)
	require.NotContains(t, string(body), "thought_signature")
	require.Equal(t, "gemini-sig", *in.Input.OfInputMessageList[0].OfFunctionCall.ThoughtSignature, "the caller's request is untouched")
}
