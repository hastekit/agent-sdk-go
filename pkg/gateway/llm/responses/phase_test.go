package responses

import (
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestForOpenAI(t *testing.T) {
	user := InputMessageUnion{OfEasyInput: &EasyMessage{Role: "user", Content: EasyInputContentUnion{OfString: utils.Ptr("hi")}}}
	text := InputMessageUnion{OfOutputMessage: &OutputMessage{ID: "msg_1", ThoughtSignature: utils.Ptr("sig-text")}}
	call := InputMessageUnion{OfFunctionCall: &FunctionCallMessage{CallID: "c1", ThoughtSignature: utils.Ptr("sig-call")}}
	easy := InputMessageUnion{OfEasyInput: &EasyMessage{Role: "assistant", Phase: PhaseCommentary, ThinkingSignature: utils.Ptr("sig-easy")}}
	update := InputMessageUnion{OfOutputMessage: &OutputMessage{ID: "msg_2", Phase: PhaseCommentary, ThinkingSignature: utils.Ptr("sig-claude")}}
	in := InputMessageList{user, text, call, easy, update}

	out := in.ForOpenAI()

	require.Len(t, out, 5)
	assert.Same(t, user.OfEasyInput, out[0].OfEasyInput, "items with nothing to drop are shared")
	assert.Nil(t, out[1].OfOutputMessage.ThoughtSignature)
	assert.Equal(t, "msg_1", out[1].OfOutputMessage.ID)
	assert.Nil(t, out[2].OfFunctionCall.ThoughtSignature)
	assert.Nil(t, out[3].OfEasyInput.ThinkingSignature)
	assert.Equal(t, PhaseCommentary, out[3].OfEasyInput.Phase, "OpenAI defines phase on messages")
	// A Claude progress update goes to OpenAI as the commentary message it is.
	assert.Nil(t, out[4].OfOutputMessage.ThinkingSignature)
	assert.Equal(t, PhaseCommentary, out[4].OfOutputMessage.Phase)

	// The caller's history keeps everything for the next call to the
	// provider that wrote it.
	assert.Equal(t, "sig-text", *text.OfOutputMessage.ThoughtSignature)
	assert.Equal(t, "sig-call", *call.OfFunctionCall.ThoughtSignature)
	assert.Equal(t, "sig-easy", *easy.OfEasyInput.ThinkingSignature)
	assert.Equal(t, "sig-claude", *update.OfOutputMessage.ThinkingSignature)

	t.Run("nothing to drop returns the same list", func(t *testing.T) {
		plain := InputMessageList{user, {OfOutputMessage: &OutputMessage{ID: "msg_3", Phase: PhaseFinalAnswer}}}
		assert.Same(t, &plain[0], &plain.ForOpenAI()[0])
	})
}

func TestReasoningMessage_IsRedacted(t *testing.T) {
	assert.True(t, (&ReasoningMessage{EncryptedContent: utils.Ptr("data")}).IsRedacted())
	assert.False(t, (&ReasoningMessage{Summary: []SummaryTextContent{}, EncryptedContent: utils.Ptr("sig")}).IsRedacted())
	assert.False(t, (&ReasoningMessage{}).IsRedacted())
	assert.False(t, (&ReasoningMessage{EncryptedContent: utils.Ptr("")}).IsRedacted())
}
