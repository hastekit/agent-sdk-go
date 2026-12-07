package bedrock_responses

import (
	"testing"

	"github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/providers/anthropic/anthropic_responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const updateText = "Confirmed the retry path never refreshes the expired token. Editing auth.py to add the refresh call."

// converseProgressUpdatesJSON is a Converse response under display "updates":
// Claude's thinking blocks arrive as reasoningContent blocks, the reasoning one
// empty and the progress update with text, each with its own signature.
const converseProgressUpdatesJSON = `{
  "output": {"message": {"role": "assistant", "content": [
    {"reasoningContent": {"reasoningText": {"text": "", "signature": "EqMBCkYICxIM-reasoning"}}},
    {"reasoningContent": {"reasoningText": {"text": "` + updateText + `", "signature": "Es8CCkYICxIM-update"}}},
    {"toolUse": {"toolUseId": "tooluse_01", "name": "edit_file", "input": {"path": "auth.py"}}}
  ]}},
  "stopReason": "tool_use",
  "usage": {"inputTokens": 120, "outputTokens": 80, "totalTokens": 200}
}`

func bedrockRequest(model, effort string, display responses.ReasoningDisplay) *responses.Request {
	r := &responses.Request{
		Model: model,
		Parameters: responses.Parameters{
			Reasoning: &responses.ReasoningParam{Display: display},
		},
	}
	if effort != "" {
		r.Reasoning.Effort = utils.Ptr(effort)
	}
	return r
}

func TestNativeRequestToConverseRequest_DisplayUpdates(t *testing.T) {
	for _, model := range []string{
		"anthropic.claude-opus-5-5",
		"global.anthropic.claude-opus-5-5",
		"us.anthropic.claude-fable-5-2",
	} {
		t.Run(model, func(t *testing.T) {
			out := NativeRequestToConverseRequest(bedrockRequest(model, "high", responses.ReasoningDisplayUpdates))

			body, err := sonic.Marshal(out.AdditionalModelRequestFields)
			require.NoError(t, err)
			assert.JSONEq(t, `{
				"thinking": {"type": "adaptive", "display": "updates"},
				"output_config": {"effort": "high"},
				"anthropic_beta": ["thinking-display-updates-2026-08-18"]
			}`, string(body))
			assert.True(t, ReturnsProgressUpdates(bedrockRequest(model, "high", responses.ReasoningDisplayUpdates)))
		})
	}
}

func TestNativeRequestToConverseRequest_AdaptiveWithoutUpdates(t *testing.T) {
	out := NativeRequestToConverseRequest(bedrockRequest("anthropic.claude-sonnet-4-6", "medium", ""))

	body, err := sonic.Marshal(out.AdditionalModelRequestFields)
	require.NoError(t, err)
	assert.JSONEq(t, `{"thinking": {"type": "adaptive"}, "output_config": {"effort": "medium"}}`, string(body))
}

func TestNativeRequestToConverseRequest_DisplayWithoutEffort(t *testing.T) {
	out := NativeRequestToConverseRequest(bedrockRequest("anthropic.claude-opus-5-5", "", responses.ReasoningDisplayUpdates))

	body, err := sonic.Marshal(out.AdditionalModelRequestFields)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"thinking": {"type": "adaptive", "display": "updates"},
		"anthropic_beta": ["thinking-display-updates-2026-08-18"]
	}`, string(body))
}

func TestNativeRequestToConverseRequest_EffortNone(t *testing.T) {
	t.Run("Claude Sonnet 5.5 uses between_tools", func(t *testing.T) {
		in := bedrockRequest("global.anthropic.claude-sonnet-5-5", "none", responses.ReasoningDisplayUpdates)
		out := NativeRequestToConverseRequest(in)

		body, err := sonic.Marshal(out.AdditionalModelRequestFields)
		require.NoError(t, err)
		assert.JSONEq(t, `{"thinking": {"type": "between_tools"}}`, string(body), "between_tools takes no other field")
		assert.True(t, ReturnsProgressUpdates(in))
	})

	t.Run("models that can't turn thinking off run at low effort", func(t *testing.T) {
		in := bedrockRequest("anthropic.claude-opus-5-5", "none", responses.ReasoningDisplayUpdates)
		out := NativeRequestToConverseRequest(in)

		body, err := sonic.Marshal(out.AdditionalModelRequestFields)
		require.NoError(t, err)
		assert.JSONEq(t, `{
			"thinking": {"type": "adaptive", "display": "updates"},
			"output_config": {"effort": "low"},
			"anthropic_beta": ["thinking-display-updates-2026-08-18"]
		}`, string(body))
		assert.True(t, ReturnsProgressUpdates(in))
	})

	t.Run("other adaptive models disable thinking", func(t *testing.T) {
		// Omitting thinking would leave it on for Claude Opus 5.
		in := bedrockRequest("global.anthropic.claude-opus-5", "none", responses.ReasoningDisplayUpdates)
		out := NativeRequestToConverseRequest(in)

		body, err := sonic.Marshal(out.AdditionalModelRequestFields)
		require.NoError(t, err)
		assert.JSONEq(t, `{"thinking": {"type": "disabled"}}`, string(body), "display is invalid with disabled")
		assert.False(t, ReturnsProgressUpdates(in))
	})

	t.Run("budget models send no thinking config, as before", func(t *testing.T) {
		in := bedrockRequest("anthropic.claude-sonnet-4-5-20250929-v1:0", "none", "")
		assert.Nil(t, NativeRequestToConverseRequest(in).AdditionalModelRequestFields)
	})
}

func TestNativeRequestToConverseRequest_BudgetModelsUnchanged(t *testing.T) {
	in := bedrockRequest("us.anthropic.claude-haiku-4-5-20251001-v1:0", "medium", responses.ReasoningDisplayUpdates)
	out := NativeRequestToConverseRequest(in)

	body, err := sonic.Marshal(out.AdditionalModelRequestFields)
	require.NoError(t, err)
	assert.JSONEq(t, `{"thinking": {"type": "enabled", "budget_tokens": 3000}}`, string(body),
		"display and the beta are only sent to models with adaptive thinking")
	assert.False(t, ReturnsProgressUpdates(in))
}

func TestNativeRequestToConverseRequest_ExtraFieldsOverrideBetas(t *testing.T) {
	in := bedrockRequest("anthropic.claude-opus-5-5", "high", responses.ReasoningDisplayUpdates)
	in.ExtraFields = map[string]any{
		"anthropic_beta": []string{"thinking-display-updates-2026-08-18", "mid-conversation-effort-2026-08-01"},
	}

	out := NativeRequestToConverseRequest(in)

	assert.Equal(t, []string{"thinking-display-updates-2026-08-18", "mid-conversation-effort-2026-08-01"},
		out.AdditionalModelRequestFields["anthropic_beta"])
	assert.IsType(t, &anthropic_responses.ThinkingParam{}, out.AdditionalModelRequestFields["thinking"])
}

func TestConverseToNativeResponse_ProgressUpdateIsCommentaryMessage(t *testing.T) {
	var resp ConverseResponse
	require.NoError(t, sonic.Unmarshal([]byte(converseProgressUpdatesJSON), &resp))

	out := resp.ToNativeResponse(bedrockRequest("anthropic.claude-opus-5-5", "high", responses.ReasoningDisplayUpdates))

	require.Len(t, out.Output, 3)
	require.NotNil(t, out.Output[0].OfReasoning)
	assert.Equal(t, "EqMBCkYICxIM-reasoning", *out.Output[0].OfReasoning.EncryptedContent)

	require.True(t, out.Output[1].IsProgressUpdate())
	update := out.Output[1].OfOutputMessage
	assert.Equal(t, updateText, (*update.Content)[0].OfOutputText.Text)
	require.NotNil(t, update.ThinkingSignature)
	assert.Equal(t, "Es8CCkYICxIM-update", *update.ThinkingSignature)
	require.NotNil(t, out.Output[2].OfFunctionCall)

	// Without "updates" a block with text may be a reasoning summary.
	plain := resp.ToNativeResponse(bedrockRequest("anthropic.claude-opus-5-5", "high", responses.ReasoningDisplaySummarized))
	assert.NotNil(t, plain.Output[1].OfReasoning)
	for _, item := range plain.Output {
		assert.False(t, item.IsProgressUpdate())
	}
}

func TestConverseStream_ProgressUpdateIsCommentaryMessage(t *testing.T) {
	events := []struct{ typ, payload string }{
		{"messageStart", `{"role":"assistant"}`},
		{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"signature":"EqMBCkYICxIM-reasoning"}}}`},
		{"contentBlockStop", `{"contentBlockIndex":0}`},
		{"contentBlockDelta", `{"contentBlockIndex":1,"delta":{"reasoningContent":{"text":"` + updateText + `"}}}`},
		{"contentBlockDelta", `{"contentBlockIndex":1,"delta":{"reasoningContent":{"signature":"Es8CCkYICxIM-update"}}}`},
		{"contentBlockStop", `{"contentBlockIndex":1}`},
		{"contentBlockStart", `{"contentBlockIndex":2,"start":{"toolUse":{"toolUseId":"tooluse_01","name":"edit_file"}}}`},
		{"contentBlockDelta", `{"contentBlockIndex":2,"delta":{"toolUse":{"input":"{\"path\":\"auth.py\"}"}}}`},
		{"contentBlockStop", `{"contentBlockIndex":2}`},
		{"messageStop", `{"stopReason":"tool_use"}`},
		{"metadata", `{"usage":{"inputTokens":120,"outputTokens":80,"totalTokens":200}}`},
	}

	converter := NewConverseStreamToNativeConverter("anthropic.claude-opus-5-5")
	converter.ProgressUpdates = true

	var added, done []responses.ChunkOutputItemData
	var textDeltas []string
	var completed []responses.OutputMessageUnion
	for _, e := range events {
		event, err := UnmarshalEventPayload(e.typ, []byte(e.payload))
		require.NoError(t, err)
		for _, chunk := range converter.ConvertEvent(event) {
			switch {
			case chunk.OfOutputItemAdded != nil:
				added = append(added, chunk.OfOutputItemAdded.Item)
			case chunk.OfOutputItemDone != nil:
				done = append(done, chunk.OfOutputItemDone.Item)
			case chunk.OfOutputTextDelta != nil:
				textDeltas = append(textDeltas, chunk.OfOutputTextDelta.Delta)
			case chunk.OfResponseCompleted != nil:
				completed = chunk.OfResponseCompleted.Response.Output
			}
		}
	}

	require.Len(t, added, 3)
	assert.Equal(t, "reasoning", added[0].Type)
	assert.True(t, added[1].IsProgressUpdate())
	assert.Equal(t, []string{updateText}, textDeltas)

	require.Len(t, done, 3)
	assert.Equal(t, "reasoning", done[0].Type)
	assert.Equal(t, "EqMBCkYICxIM-reasoning", *done[0].EncryptedContent)
	assert.True(t, done[1].IsProgressUpdate())
	assert.Equal(t, "Es8CCkYICxIM-update", *done[1].ThinkingSignature)

	require.Len(t, completed, 3)
	assert.Equal(t, "EqMBCkYICxIM-reasoning", *completed[0].OfReasoning.EncryptedContent)
	assert.True(t, completed[1].IsProgressUpdate())
	assert.Equal(t, "Es8CCkYICxIM-update", *completed[1].OfOutputMessage.ThinkingSignature)
}

func TestProgressUpdates_RoundTripToConverse(t *testing.T) {
	var resp ConverseResponse
	require.NoError(t, sonic.Unmarshal([]byte(converseProgressUpdatesJSON), &resp))
	out := resp.ToNativeResponse(bedrockRequest("anthropic.claude-opus-5-5", "high", responses.ReasoningDisplayUpdates))

	var history responses.InputMessageList
	for _, item := range out.Output {
		in, err := item.AsInput()
		require.NoError(t, err)
		history = append(history, in)
	}

	check := func(t *testing.T, history responses.InputMessageList) {
		msgs := nativeInputToConverseMessages(responses.InputUnion{OfInputMessageList: history})

		// Merged into one assistant turn, each block in order with its
		// signature; the commentary message is a reasoning block again.
		require.Len(t, msgs, 1)
		assert.Equal(t, "assistant", msgs[0].Role)
		require.Len(t, msgs[0].Content, 3)
		assert.Equal(t, &ReasoningText{Text: "", Signature: "EqMBCkYICxIM-reasoning"}, msgs[0].Content[0].ReasoningContent.ReasoningText)
		require.NotNil(t, msgs[0].Content[1].ReasoningContent)
		assert.Equal(t, &ReasoningText{Text: updateText, Signature: "Es8CCkYICxIM-update"}, msgs[0].Content[1].ReasoningContent.ReasoningText)
		require.NotNil(t, msgs[0].Content[2].ToolUse)
		assert.Equal(t, "tooluse_01", msgs[0].Content[2].ToolUse.ToolUseId)
	}

	t.Run("in memory", func(t *testing.T) { check(t, history) })

	t.Run("after a JSON round trip", func(t *testing.T) {
		buf, err := sonic.Marshal(history)
		require.NoError(t, err)
		var reloaded responses.InputMessageList
		require.NoError(t, sonic.Unmarshal(buf, &reloaded))
		check(t, reloaded)
	})

	t.Run("OpenAI commentary stays text", func(t *testing.T) {
		msgs := nativeInputToConverseMessages(responses.InputUnion{OfInputMessageList: responses.InputMessageList{
			{OfOutputMessage: &responses.OutputMessage{
				Role: "assistant", Phase: responses.PhaseCommentary,
				Content: &responses.OutputContent{{OfOutputText: &responses.OutputTextContent{Text: "Checking auth.py."}}},
			}},
		}})
		require.Len(t, msgs, 1)
		require.NotNil(t, msgs[0].Content[0].Text)
		assert.Equal(t, "Checking auth.py.", *msgs[0].Content[0].Text)
	})
}
