package openai_responses

import (
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	responses2 "github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInstructionsAreSentAsTheFirstInputMessage(t *testing.T) {
	const user = `{"type":"message","role":"user","content":"hello"}`
	const developer = `{"type":"message","role":"developer","content":"You are a scheduler."}`
	inputMessageList := responses2.InputUnion{OfInputMessageList: responses2.InputMessageList{
		easyMessage(constants.RoleUser, utils.Ptr("hello")),
	}}

	for name, tc := range map[string]struct {
		instructions *string
		input        responses2.InputUnion
		want         string
	}{
		"message list":       {utils.Ptr("You are a scheduler."), inputMessageList, `[` + developer + `,` + user + `]`},
		"string input":       {utils.Ptr("You are a scheduler."), responses2.InputUnion{OfString: utils.Ptr("hello")}, `[` + developer + `,` + user + `]`},
		"no instructions":    {nil, responses2.InputUnion{OfString: utils.Ptr("hello")}, `"hello"`},
		"empty instructions": {utils.Ptr(""), inputMessageList, `[` + user + `]`},
	} {
		t.Run(name, func(t *testing.T) {
			in := &responses2.Request{Model: "test-model", Instructions: tc.instructions, Input: tc.input}
			body, err := utils.MarshalJSON(NativeRequestToRequest(in))
			require.NoError(t, err)
			assert.JSONEq(t, `{"model":"test-model","input":`+tc.want+`}`, string(body))

			// Retries and tracing read the caller's request, so it stays as it was.
			assert.Equal(t, tc.instructions, in.Instructions)
			assert.Equal(t, tc.input, in.Input)
		})
	}
}
