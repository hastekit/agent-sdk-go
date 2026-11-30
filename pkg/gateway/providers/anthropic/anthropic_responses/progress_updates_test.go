package anthropic_responses

import (
	"testing"

	"github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// progressUpdatesResponseJSON is the documented shape of a response under
// thinking.display "updates" that follows a tool_result: an empty reasoning
// block, then a progress update with text, each with its own signature, then
// the tool call the update introduces.
const progressUpdatesResponseJSON = `{
  "id": "msg_01",
  "type": "message",
  "role": "assistant",
  "model": "claude-opus-5-5",
  "content": [
    {"type": "thinking", "thinking": "", "signature": "EqMBCkYICxIM-reasoning"},
    {"type": "thinking", "thinking": "Confirmed the retry path never refreshes the expired token. Editing auth.py to add the refresh call.", "signature": "Es8CCkYICxIM-update"},
    {"type": "tool_use", "id": "toolu_01D7FLrfh4GYq7yT1ULFeyMV", "name": "edit_file", "input": {"path": "auth.py", "content": "..."}}
  ],
  "stop_reason": "tool_use",
  "usage": {"input_tokens": 120, "output_tokens": 80}
}`

const progressUpdateText = "Confirmed the retry path never refreshes the expired token. Editing auth.py to add the refresh call."

func updatesRequest(model string) *responses.Request {
	return &responses.Request{
		Model: model,
		Parameters: responses.Parameters{
			MaxOutputTokens: utils.Ptr(16000),
			Reasoning: &responses.ReasoningParam{
				Effort:  utils.Ptr("medium"),
				Display: responses.ReasoningDisplayUpdates,
			},
		},
	}
}

func TestNativeRequestToRequest_DisplayUpdates(t *testing.T) {
	out := NativeRequestToRequest(updatesRequest("claude-opus-5-5"))

	require.NotNil(t, out.Thinking)
	assert.Equal(t, ThinkingTypeAdaptive, *out.Thinking.Type)
	assert.Equal(t, ThinkingDisplayUpdates, out.Thinking.Display)
	require.NotNil(t, out.OutputConfig)
	assert.Equal(t, "medium", *out.OutputConfig.Effort)
	assert.True(t, out.ReturnsProgressUpdates())
	assert.Contains(t, out.BetaHeaders(), BetaThinkingDisplayUpdates)

	body, err := sonic.Marshal(out)
	require.NoError(t, err)
	assert.Contains(t, string(body), `"thinking":{"type":"adaptive","display":"updates"}`)
	assert.Contains(t, string(body), `"output_config":{"effort":"medium"}`)
}

func TestNativeRequestToRequest_DisplayWithoutEffort(t *testing.T) {
	// Only Display set: this used to dereference a nil Effort.
	in := &responses.Request{
		Model: "claude-fable-5-2",
		Parameters: responses.Parameters{
			Reasoning: &responses.ReasoningParam{Display: responses.ReasoningDisplayUpdates},
		},
	}

	out := NativeRequestToRequest(in)

	require.NotNil(t, out.Thinking)
	assert.Equal(t, ThinkingTypeAdaptive, *out.Thinking.Type)
	assert.Equal(t, ThinkingDisplayUpdates, out.Thinking.Display)
	assert.Nil(t, out.OutputConfig, "no effort asked for, so the model default stands")
}

func TestNativeRequestToRequest_NoDisplayNoBeta(t *testing.T) {
	in := updatesRequest("claude-opus-5-5")
	in.Reasoning.Display = ""

	out := NativeRequestToRequest(in)

	assert.Empty(t, out.Thinking.Display)
	assert.False(t, out.ReturnsProgressUpdates())
	assert.NotContains(t, out.BetaHeaders(), BetaThinkingDisplayUpdates)

	body, err := sonic.Marshal(out)
	require.NoError(t, err)
	assert.NotContains(t, string(body), `"display"`)
}

func TestNativeRequestToRequest_EffortNone(t *testing.T) {
	t.Run("Claude Sonnet 5.5 uses between_tools and sends no display", func(t *testing.T) {
		in := updatesRequest("claude-sonnet-5-5")
		in.Reasoning.Effort = utils.Ptr("none")

		out := NativeRequestToRequest(in)

		assert.Equal(t, ThinkingTypeBetweenTools, *out.Thinking.Type)
		assert.Empty(t, out.Thinking.Display, "between_tools takes no other field")
		assert.Nil(t, out.OutputConfig)
		assert.True(t, out.ReturnsProgressUpdates(), "between_tools returns progress updates with text")
		assert.NotContains(t, out.BetaHeaders(), BetaThinkingDisplayUpdates)
	})

	t.Run("other models disable thinking and send no display", func(t *testing.T) {
		in := updatesRequest("claude-opus-4-7")
		in.Reasoning.Effort = utils.Ptr("none")

		out := NativeRequestToRequest(in)

		assert.Equal(t, ThinkingTypeDisabled, *out.Thinking.Type)
		assert.Empty(t, out.Thinking.Display, "display is invalid with disabled")
		assert.False(t, out.ReturnsProgressUpdates())
	})
}

func TestNativeRequestToRequest_BudgetModelKeepsBudget(t *testing.T) {
	in := updatesRequest("claude-haiku-4-5")
	in.Reasoning.Display = responses.ReasoningDisplaySummarized

	out := NativeRequestToRequest(in)

	assert.Equal(t, ThinkingTypeEnabled, *out.Thinking.Type)
	assert.Equal(t, 3000, *out.Thinking.BudgetTokens)
	assert.Equal(t, ThinkingDisplaySummarized, out.Thinking.Display)
}

func TestToNativeResponse_MarksProgressUpdates(t *testing.T) {
	var resp Response
	require.NoError(t, sonic.Unmarshal([]byte(progressUpdatesResponseJSON), &resp))

	req := NativeRequestToRequest(updatesRequest("claude-opus-5-5"))
	out := resp.ToNativeResponse(req)

	require.Len(t, out.Output, 3)

	reasoning := out.Output[0].OfReasoning
	require.NotNil(t, reasoning)
	assert.Equal(t, responses.Phase(""), reasoning.Phase, "an empty block is reasoning, not an update")
	assert.Equal(t, "EqMBCkYICxIM-reasoning", *reasoning.EncryptedContent)
	assert.False(t, out.Output[0].IsProgressUpdate())

	update := out.Output[1].OfReasoning
	require.NotNil(t, update)
	assert.Equal(t, responses.PhaseCommentary, update.Phase)
	assert.Equal(t, progressUpdateText, update.Summary[0].Text)
	assert.Equal(t, "Es8CCkYICxIM-update", *update.EncryptedContent)
	assert.True(t, out.Output[1].IsProgressUpdate())

	require.NotNil(t, out.Output[2].OfFunctionCall)
	assert.Equal(t, "edit_file", out.Output[2].OfFunctionCall.Name)
}

func TestToNativeResponse_NoPhaseWithoutUpdatesDisplay(t *testing.T) {
	var resp Response
	require.NoError(t, sonic.Unmarshal([]byte(progressUpdatesResponseJSON), &resp))

	// Under "summarized" (or with no request at hand) a block with text can
	// be either kind, so nothing is marked.
	summarized := updatesRequest("claude-opus-5-5")
	summarized.Reasoning.Display = responses.ReasoningDisplaySummarized

	for name, req := range map[string]*Request{
		"nil request": nil,
		"summarized":  NativeRequestToRequest(summarized),
	} {
		t.Run(name, func(t *testing.T) {
			out := resp.ToNativeResponse(req)
			for _, item := range out.Output {
				assert.False(t, item.IsProgressUpdate())
			}
		})
	}
}

func TestStreaming_MarksProgressUpdates(t *testing.T) {
	// Documented "updates" event sequence: an empty reasoning block, a
	// progress-update block, then the tool_use it introduces.
	events := []string{
		`{"type":"message_start","message":{"id":"msg_01","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":120,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"EqMBCkYICxIM-reasoning"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"` + progressUpdateText + `"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"signature_delta","signature":"Es8CCkYICxIM-update"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_01D7FLrfh4GYq7yT1ULFeyMV","name":"edit_file","input":{}}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"auth.py\"}"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":80}}`,
		`{"type":"message_stop"}`,
	}

	converter := &ResponseChunkToNativeResponseChunkConverter{ProgressUpdates: true}
	var done []responses.ChunkOutputItemData
	var completed *responses.ChunkResponseData
	for _, e := range events {
		chunk := &ResponseChunk{}
		require.NoError(t, sonic.Unmarshal([]byte(e), chunk), e)
		for _, native := range converter.ResponseChunkToNativeResponseChunk(chunk) {
			if native.OfOutputItemDone != nil {
				done = append(done, native.OfOutputItemDone.Item)
			}
			if native.OfResponseCompleted != nil {
				completed = &native.OfResponseCompleted.Response
			}
		}
	}

	require.Len(t, done, 3)
	assert.False(t, done[0].IsProgressUpdate())
	assert.Equal(t, "EqMBCkYICxIM-reasoning", *done[0].EncryptedContent)
	assert.True(t, done[1].IsProgressUpdate())
	assert.Equal(t, progressUpdateText, (*done[1].Summary)[0].Text)
	assert.Equal(t, "Es8CCkYICxIM-update", *done[1].EncryptedContent)
	assert.Equal(t, "function_call", done[2].Type)

	require.NotNil(t, completed)
	require.Len(t, completed.Output, 3)
	assert.False(t, completed.Output[0].IsProgressUpdate())
	assert.True(t, completed.Output[1].IsProgressUpdate())
	assert.NotEqual(t, completed.Output[0].OfReasoning.ID, completed.Output[1].OfReasoning.ID,
		"each thinking block stays its own reasoning item")
}

func TestStreaming_NoPhaseWhenNotRequested(t *testing.T) {
	converter := &ResponseChunkToNativeResponseChunkConverter{}
	converter.ResponseChunkToNativeResponseChunk(createMessageStartChunk("msg_01", "claude-opus-4-6"))
	converter.ResponseChunkToNativeResponseChunk(createThinkingBlockStartChunk(0, ""))
	converter.ResponseChunkToNativeResponseChunk(createThinkingDeltaChunk(0, "summarized reasoning"))
	result := converter.ResponseChunkToNativeResponseChunk(createBlockStopChunk(0))

	var item *responses.ChunkOutputItemData
	for _, c := range result {
		if c.OfOutputItemDone != nil {
			item = &c.OfOutputItemDone.Item
		}
	}
	require.NotNil(t, item)
	assert.Equal(t, responses.Phase(""), item.Phase)
}

func TestProgressUpdates_RoundTripUnchanged(t *testing.T) {
	var resp Response
	require.NoError(t, sonic.Unmarshal([]byte(progressUpdatesResponseJSON), &resp))
	out := resp.ToNativeResponse(NativeRequestToRequest(updatesRequest("claude-opus-5-5")))

	// The agent loop feeds the output back as input on the next turn.
	var history responses.InputMessageList
	for _, item := range out.Output {
		in, err := item.AsInput()
		require.NoError(t, err)
		history = append(history, in)
	}
	msgs := NativeMessagesToMessage(responses.InputUnion{OfInputMessageList: history})

	var blocks []ContentUnion
	for _, m := range msgs {
		assert.Equal(t, RoleAssistant, m.Role)
		blocks = append(blocks, m.Content.OfList...)
	}
	require.Len(t, blocks, 3)

	require.NotNil(t, blocks[0].OfThinking)
	assert.Equal(t, "", blocks[0].OfThinking.Thinking)
	assert.Equal(t, "EqMBCkYICxIM-reasoning", blocks[0].OfThinking.Signature)

	require.NotNil(t, blocks[1].OfThinking)
	assert.Equal(t, progressUpdateText, blocks[1].OfThinking.Thinking)
	assert.Equal(t, "Es8CCkYICxIM-update", blocks[1].OfThinking.Signature)

	require.NotNil(t, blocks[2].OfToolUse)
	assert.Equal(t, "toolu_01D7FLrfh4GYq7yT1ULFeyMV", blocks[2].OfToolUse.ID)

	// The SDK's phase label stays on the SDK side; the wire block is the one
	// Claude returned.
	wire, err := sonic.Marshal(&blocks[1])
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"thinking","thinking":"`+progressUpdateText+`","signature":"Es8CCkYICxIM-update"}`, string(wire))
}

func TestToNativeRequest_CarriesDisplay(t *testing.T) {
	t.Run("adaptive with updates", func(t *testing.T) {
		var in Request
		require.NoError(t, sonic.Unmarshal([]byte(`{
			"model": "claude-opus-5-5", "max_tokens": 16000,
			"thinking": {"type": "adaptive", "display": "updates"},
			"output_config": {"effort": "high"},
			"messages": [{"role": "user", "content": "Fix the login test."}]
		}`), &in))

		native := in.ToNativeRequest()
		require.NotNil(t, native.Reasoning)
		assert.Equal(t, responses.ReasoningDisplayUpdates, native.Reasoning.Display)
		assert.Equal(t, "high", *native.Reasoning.Effort)

		// And back out to Claude unchanged.
		out := NativeRequestToRequest(native)
		assert.Equal(t, ThinkingDisplayUpdates, out.Thinking.Display)
		assert.Contains(t, out.BetaHeaders(), BetaThinkingDisplayUpdates)
	})

	t.Run("between_tools", func(t *testing.T) {
		var in Request
		require.NoError(t, sonic.Unmarshal([]byte(`{
			"model": "claude-sonnet-5-5", "max_tokens": 16000,
			"thinking": {"type": "between_tools"},
			"messages": [{"role": "user", "content": "Fix the login test."}]
		}`), &in))

		native := in.ToNativeRequest()
		require.NotNil(t, native.Reasoning)
		assert.Equal(t, "none", *native.Reasoning.Effort)

		out := NativeRequestToRequest(native)
		assert.Equal(t, ThinkingTypeBetweenTools, *out.Thinking.Type)
		assert.True(t, out.ReturnsProgressUpdates())
	})
}
