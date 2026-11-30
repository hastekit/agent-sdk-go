package anthropic_responses

import (
	"testing"

	"github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativeRequestToRequest_EffortNoneOnModelsThatAlwaysThink(t *testing.T) {
	// These reject thinking.type "disabled" with a 400; lowest effort is the
	// closest setting.
	for _, model := range []string{"claude-opus-5-5", "claude-fable-5-2", "claude-mythos-5-2"} {
		t.Run(model, func(t *testing.T) {
			in := updatesRequest(model)
			in.Reasoning.Effort = utils.Ptr("none")

			out := NativeRequestToRequest(in)

			require.NotNil(t, out.Thinking)
			assert.Equal(t, ThinkingTypeAdaptive, *out.Thinking.Type)
			assert.Equal(t, ThinkingDisplayUpdates, out.Thinking.Display, "display still applies")
			require.NotNil(t, out.OutputConfig)
			assert.Equal(t, "low", *out.OutputConfig.Effort)
		})
	}
}

// redactedResponseJSON carries a redacted_thinking block, which Claude
// returns when its safety systems flag reasoning. It must go back as is.
const redactedResponseJSON = `{
  "id": "msg_02",
  "type": "message",
  "role": "assistant",
  "model": "claude-opus-4-6",
  "content": [
    {"type": "redacted_thinking", "data": "EmwKAhgBEgy3va3pzix-redacted"},
    {"type": "tool_use", "id": "toolu_02", "name": "lookup", "input": {"q": "x"}}
  ],
  "stop_reason": "tool_use",
  "usage": {"input_tokens": 10, "output_tokens": 5}
}`

func TestRedactedThinking_RoundTrip(t *testing.T) {
	var resp Response
	require.NoError(t, sonic.Unmarshal([]byte(redactedResponseJSON), &resp))
	out := resp.ToNativeResponse(nil)

	require.Len(t, out.Output, 2)
	require.NotNil(t, out.Output[0].OfReasoning)
	assert.True(t, out.Output[0].OfReasoning.IsRedacted())

	in, err := out.Output[0].AsInput()
	require.NoError(t, err)
	msgs := NativeMessagesToMessage(responses.InputUnion{OfInputMessageList: responses.InputMessageList{in}})

	require.Len(t, msgs, 1)
	block := msgs[0].Content.OfList[0]
	require.NotNil(t, block.OfRedactedThinking, "it used to go back as a thinking block with the data as its signature")
	assert.Nil(t, block.OfThinking)
	wire, err := sonic.Marshal(&block)
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"redacted_thinking","data":"EmwKAhgBEgy3va3pzix-redacted"}`, string(wire))
}

func TestRedactedThinking_SurvivesHistoryJSON(t *testing.T) {
	// Stored history is JSON; a nil summary must stay nil, an empty one empty.
	redacted := responses.InputMessageUnion{OfReasoning: &responses.ReasoningMessage{
		ID: "rs_1", EncryptedContent: utils.Ptr("data"),
	}}
	omitted := responses.InputMessageUnion{OfReasoning: &responses.ReasoningMessage{
		ID: "rs_2", Summary: []responses.SummaryTextContent{{Text: ""}}, EncryptedContent: utils.Ptr("sig"),
	}}

	for _, tc := range []struct {
		item     responses.InputMessageUnion
		redacted bool
	}{{redacted, true}, {omitted, false}} {
		buf, err := sonic.Marshal(&tc.item)
		require.NoError(t, err)
		var back responses.InputMessageUnion
		require.NoError(t, sonic.Unmarshal(buf, &back))
		require.NotNil(t, back.OfReasoning)
		assert.Equal(t, tc.redacted, back.OfReasoning.IsRedacted(), string(buf))
	}
}

func TestRedactedThinking_Streaming(t *testing.T) {
	events := []string{
		`{"type":"message_start","message":{"id":"msg_02","type":"message","role":"assistant","model":"claude-opus-4-6","content":[],"usage":{"input_tokens":10,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"EmwKAhgBEgy3va3pzix-redacted"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Done."}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`,
		`{"type":"message_stop"}`,
	}

	converter := newConverter()
	var done []responses.ChunkOutputItemData
	var completed []responses.OutputMessageUnion
	for _, e := range events {
		chunk := &ResponseChunk{}
		require.NoError(t, sonic.Unmarshal([]byte(e), chunk), e)
		for _, native := range converter.ResponseChunkToNativeResponseChunk(chunk) {
			if native.OfOutputItemDone != nil {
				done = append(done, native.OfOutputItemDone.Item)
			}
			if native.OfResponseCompleted != nil {
				completed = native.OfResponseCompleted.Response.Output
			}
		}
	}

	require.Len(t, done, 2, "the redacted block used to be dropped from the stream")
	assert.Equal(t, "reasoning", done[0].Type)
	assert.Nil(t, done[0].Summary)
	assert.Equal(t, "EmwKAhgBEgy3va3pzix-redacted", *done[0].EncryptedContent)

	require.Len(t, completed, 2)
	require.NotNil(t, completed[0].OfReasoning)
	assert.True(t, completed[0].OfReasoning.IsRedacted())
}

func TestRedactedThinking_GatewayOutbound(t *testing.T) {
	native := &responses.Response{Output: []responses.OutputMessageUnion{
		{OfReasoning: &responses.ReasoningMessage{EncryptedContent: utils.Ptr("redacted-data")}},
		{OfReasoning: &responses.ReasoningMessage{
			Summary: []responses.SummaryTextContent{{Text: "thought"}}, EncryptedContent: utils.Ptr("sig"),
		}},
	}}

	out := NativeResponseToResponse(native)

	require.Len(t, out.Content, 2)
	require.NotNil(t, out.Content[0].OfRedactedThinking)
	assert.Equal(t, "redacted-data", out.Content[0].OfRedactedThinking.Data)
	require.NotNil(t, out.Content[1].OfThinking)
	assert.Equal(t, "thought", out.Content[1].OfThinking.Thinking)

	t.Run("streaming", func(t *testing.T) {
		c := &NativeResponseChunkToResponseChunkConverter{}
		chunks := c.NativeResponseChunkToResponseChunk(&responses.ResponseChunk{
			OfOutputItemDone: &responses.ChunkOutputItem[constants.ChunkTypeOutputItemDone]{
				Item: responses.ChunkOutputItemData{Type: "reasoning", Id: "rs_1", EncryptedContent: utils.Ptr("redacted-data")},
			},
		})

		require.Len(t, chunks, 2)
		require.NotNil(t, chunks[0].OfContentBlockStart)
		require.NotNil(t, chunks[0].OfContentBlockStart.ContentBlock.OfRedactedThinking)
		assert.Equal(t, "redacted-data", chunks[0].OfContentBlockStart.ContentBlock.OfRedactedThinking.Data)
		assert.NotNil(t, chunks[1].OfContentBlockStop)
	})
}
