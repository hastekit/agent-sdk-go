package gemini_responses

import (
	"testing"

	"github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	responses2 "github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// geminiSignedResponseJSON is a generateContent reply with a thought summary,
// a signed function call (Gemini 3 signs the first call of each step) and a
// signed final text part.
const geminiSignedResponseJSON = `{
  "candidates": [{"content": {"role": "model", "parts": [
    {"text": "Looking up the order first.", "thought": true},
    {"functionCall": {"name": "get_order", "args": {"id": "42"}}, "thoughtSignature": "sig-call"},
    {"text": "Order 42 shipped yesterday.", "thoughtSignature": "sig-text"}
  ]}, "finishReason": "STOP"}],
  "usageMetadata": {"promptTokenCount": 10, "candidatesTokenCount": 8, "totalTokenCount": 18},
  "responseId": "resp_1",
  "modelVersion": "gemini-3-flash-preview"
}`

func TestToNativeResponse_KeepsThoughtSignatures(t *testing.T) {
	var resp Response
	require.NoError(t, sonic.Unmarshal([]byte(geminiSignedResponseJSON), &resp))

	out := resp.ToNativeResponse()

	require.Len(t, out.Output, 3)

	require.NotNil(t, out.Output[0].OfReasoning, "a thought summary is reasoning, not assistant text")
	assert.Equal(t, "Looking up the order first.", out.Output[0].OfReasoning.Summary[0].Text)

	require.NotNil(t, out.Output[1].OfFunctionCall)
	require.NotNil(t, out.Output[1].OfFunctionCall.ThoughtSignature, "Gemini 3 rejects the next turn without it")
	assert.Equal(t, "sig-call", *out.Output[1].OfFunctionCall.ThoughtSignature)

	require.NotNil(t, out.Output[2].OfOutputMessage)
	require.NotNil(t, out.Output[2].OfOutputMessage.ThoughtSignature)
	assert.Equal(t, "sig-text", *out.Output[2].OfOutputMessage.ThoughtSignature)
}

func TestStreaming_KeepsTextThoughtSignature(t *testing.T) {
	// Streamed, the signature can arrive on a final part with empty text.
	chunks := []string{
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"Order 42 "}]}}],"responseId":"resp_1","modelVersion":"gemini-3-flash-preview"}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"shipped yesterday."}]}}],"responseId":"resp_1"}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"","thoughtSignature":"sig-text"}]},"finishReason":"STOP"}],"responseId":"resp_1"}`,
	}

	c := &ResponseChunkToNativeResponseChunkConverter{}
	var done []responses2.ChunkOutputItemData
	var completed []responses2.OutputMessageUnion
	collect := func(out []*responses2.ResponseChunk) {
		for _, chunk := range out {
			if chunk.OfOutputItemDone != nil {
				done = append(done, chunk.OfOutputItemDone.Item)
			}
			if chunk.OfResponseCompleted != nil {
				completed = chunk.OfResponseCompleted.Response.Output
			}
		}
	}
	for _, raw := range chunks {
		var resp Response
		require.NoError(t, sonic.Unmarshal([]byte(raw), &resp))
		collect(c.ResponseChunkToNativeResponseChunk(&resp))
	}
	collect(c.ResponseChunkToNativeResponseChunk(nil))

	require.Len(t, done, 1)
	require.NotNil(t, done[0].ThoughtSignature)
	assert.Equal(t, "sig-text", *done[0].ThoughtSignature)

	require.Len(t, completed, 1)
	msg := completed[0].OfOutputMessage
	require.NotNil(t, msg)
	assert.Equal(t, "Order 42 shipped yesterday.", (*msg.Content)[0].OfOutputText.Text)
	require.NotNil(t, msg.ThoughtSignature)
	assert.Equal(t, "sig-text", *msg.ThoughtSignature)
}

func TestNativeToGemini_SendsAssistantTextWithSignature(t *testing.T) {
	var resp Response
	require.NoError(t, sonic.Unmarshal([]byte(geminiSignedResponseJSON), &resp))

	history := responses2.InputMessageList{{OfEasyInput: &responses2.EasyMessage{
		Role: constants.RoleUser, Content: responses2.EasyInputContentUnion{OfString: utils.Ptr("Where is order 42?")},
	}}}
	for _, item := range resp.ToNativeResponse().Output {
		in, err := item.AsInput()
		require.NoError(t, err)
		history = append(history, in)
	}

	t.Run("in memory", func(t *testing.T) {
		contents := NativeMessagesToMessages(responses2.InputUnion{OfInputMessageList: history})
		assertSignedTurn(t, contents)
	})

	t.Run("after a JSON round trip", func(t *testing.T) {
		// Stored history reloads assistant messages as EasyMessage.
		buf, err := sonic.Marshal(history)
		require.NoError(t, err)
		var reloaded responses2.InputMessageList
		require.NoError(t, sonic.Unmarshal(buf, &reloaded))

		contents := NativeMessagesToMessages(responses2.InputUnion{OfInputMessageList: reloaded})
		assertSignedTurn(t, contents)
	})
}

// assertSignedTurn checks the model's turn went back with each signature on
// the part it came on. Assistant text used to be dropped entirely while the
// agent loop held it in memory.
func assertSignedTurn(t *testing.T, contents []Content) {
	t.Helper()

	var call, text *Part
	for i := range contents {
		if contents[i].Role != RoleModel {
			continue
		}
		for j := range contents[i].Parts {
			p := &contents[i].Parts[j]
			if p.FunctionCall != nil {
				call = p
			}
			if p.Text != nil && *p.Text == "Order 42 shipped yesterday." {
				text = p
			}
		}
	}

	require.NotNil(t, call)
	require.NotNil(t, call.ThoughtSignature)
	assert.Equal(t, "sig-call", *call.ThoughtSignature)
	require.NotNil(t, text, "the assistant's reply is part of the history")
	require.NotNil(t, text.ThoughtSignature)
	assert.Equal(t, "sig-text", *text.ThoughtSignature)
}
