package bedrock_responses

import (
	"testing"

	"github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const converseRedactedJSON = `{
  "output": {"message": {"role": "assistant", "content": [
    {"reasoningContent": {"redactedContent": "EmwKAhgBEgy3va3pzix-redacted"}},
    {"text": "Done."}
  ]}},
  "stopReason": "end_turn",
  "usage": {"inputTokens": 10, "outputTokens": 5, "totalTokens": 15}
}`

func TestRedactedReasoning_RoundTripToConverse(t *testing.T) {
	var resp ConverseResponse
	require.NoError(t, sonic.Unmarshal([]byte(converseRedactedJSON), &resp))
	out := resp.ToNativeResponse(&responses.Request{Model: "anthropic.claude-opus-4-6-v1"})

	require.NotNil(t, out.Output[0].OfReasoning)
	assert.True(t, out.Output[0].OfReasoning.IsRedacted())

	in, err := out.Output[0].AsInput()
	require.NoError(t, err)
	msgs := nativeInputToConverseMessages(responses.InputUnion{OfInputMessageList: responses.InputMessageList{in}})

	require.Len(t, msgs, 1)
	rc := msgs[0].Content[0].ReasoningContent
	require.NotNil(t, rc)
	assert.Nil(t, rc.ReasoningText, "it used to go back as reasoningText with the data as its signature")
	require.NotNil(t, rc.RedactedContent)
	assert.Equal(t, "EmwKAhgBEgy3va3pzix-redacted", *rc.RedactedContent)
}

func TestRedactedReasoning_Streaming(t *testing.T) {
	events := []struct{ typ, payload string }{
		{"messageStart", `{"role":"assistant"}`},
		{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"redactedContent":"EmwKAhgBEgy3va3pzix-redacted"}}}`},
		{"contentBlockStop", `{"contentBlockIndex":0}`},
		{"contentBlockDelta", `{"contentBlockIndex":1,"delta":{"text":"Done."}}`},
		{"contentBlockStop", `{"contentBlockIndex":1}`},
		{"messageStop", `{"stopReason":"end_turn"}`},
		{"metadata", `{"usage":{"inputTokens":10,"outputTokens":5,"totalTokens":15}}`},
	}

	converter := NewConverseStreamToNativeConverter("anthropic.claude-opus-4-6-v1")
	var done []responses.ChunkOutputItemData
	var completed []responses.OutputMessageUnion
	for _, e := range events {
		event, err := UnmarshalEventPayload(e.typ, []byte(e.payload))
		require.NoError(t, err)
		for _, chunk := range converter.ConvertEvent(event) {
			if chunk.OfOutputItemDone != nil {
				done = append(done, chunk.OfOutputItemDone.Item)
			}
			if chunk.OfResponseCompleted != nil {
				completed = chunk.OfResponseCompleted.Response.Output
			}
		}
	}

	require.Len(t, done, 2)
	assert.Equal(t, "reasoning", done[0].Type)
	assert.Nil(t, done[0].Summary)
	assert.Equal(t, "EmwKAhgBEgy3va3pzix-redacted", *done[0].EncryptedContent)

	require.Len(t, completed, 2)
	assert.True(t, completed[0].OfReasoning.IsRedacted())
	require.NotNil(t, completed[1].OfOutputMessage)
}
