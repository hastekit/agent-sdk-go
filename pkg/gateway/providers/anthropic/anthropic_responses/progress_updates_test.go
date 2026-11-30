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

func TestToNativeResponse_ProgressUpdateIsCommentaryMessage(t *testing.T) {
	var resp Response
	require.NoError(t, sonic.Unmarshal([]byte(progressUpdatesResponseJSON), &resp))

	req := NativeRequestToRequest(updatesRequest("claude-opus-5-5"))
	out := resp.ToNativeResponse(req)

	require.Len(t, out.Output, 3)

	reasoning := out.Output[0].OfReasoning
	require.NotNil(t, reasoning, "an empty block is reasoning, not an update")
	assert.Equal(t, "EqMBCkYICxIM-reasoning", *reasoning.EncryptedContent)

	// The update is an assistant message with phase "commentary", as OpenAI
	// returns its own, carrying the thinking block's signature.
	update := out.Output[1].OfOutputMessage
	require.NotNil(t, update)
	assert.True(t, out.Output[1].IsProgressUpdate())
	assert.Equal(t, responses.PhaseCommentary, update.Phase)
	assert.Equal(t, constants.RoleAssistant, update.Role)
	assert.Equal(t, progressUpdateText, (*update.Content)[0].OfOutputText.Text)
	require.NotNil(t, update.ThinkingSignature)
	assert.Equal(t, "Es8CCkYICxIM-update", *update.ThinkingSignature)

	require.NotNil(t, out.Output[2].OfFunctionCall)
	assert.Equal(t, "edit_file", out.Output[2].OfFunctionCall.Name)
}

func TestToNativeResponse_NoUpdatesWithoutUpdatesDisplay(t *testing.T) {
	var resp Response
	require.NoError(t, sonic.Unmarshal([]byte(progressUpdatesResponseJSON), &resp))

	// Under "summarized" (or with no request at hand) a block with text can
	// be either kind, so every thinking block stays reasoning.
	summarized := updatesRequest("claude-opus-5-5")
	summarized.Reasoning.Display = responses.ReasoningDisplaySummarized

	for name, req := range map[string]*Request{
		"nil request": nil,
		"summarized":  NativeRequestToRequest(summarized),
	} {
		t.Run(name, func(t *testing.T) {
			out := resp.ToNativeResponse(req)
			require.Len(t, out.Output, 3)
			assert.NotNil(t, out.Output[0].OfReasoning)
			assert.NotNil(t, out.Output[1].OfReasoning)
			assert.False(t, out.Output[1].IsProgressUpdate())
		})
	}
}

// progressUpdatesEvents is the documented "updates" event sequence: an empty
// reasoning block, a progress-update block, then the tool_use it introduces.
var progressUpdatesEvents = []string{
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

func streamProgressUpdates(t *testing.T, progressUpdates bool) []*responses.ResponseChunk {
	t.Helper()
	converter := &ResponseChunkToNativeResponseChunkConverter{ProgressUpdates: progressUpdates}
	var out []*responses.ResponseChunk
	for _, e := range progressUpdatesEvents {
		chunk := &ResponseChunk{}
		require.NoError(t, sonic.Unmarshal([]byte(e), chunk), e)
		out = append(out, converter.ResponseChunkToNativeResponseChunk(chunk)...)
	}
	return out
}

func TestStreaming_ProgressUpdateIsCommentaryMessage(t *testing.T) {
	chunks := streamProgressUpdates(t, true)

	var added, done []responses.ChunkOutputItemData
	var textDeltas []string
	var completed *responses.ChunkResponseData
	for _, c := range chunks {
		switch {
		case c.OfOutputItemAdded != nil:
			added = append(added, c.OfOutputItemAdded.Item)
		case c.OfOutputItemDone != nil:
			done = append(done, c.OfOutputItemDone.Item)
		case c.OfOutputTextDelta != nil:
			textDeltas = append(textDeltas, c.OfOutputTextDelta.Delta)
		case c.OfReasoningSummaryTextDelta != nil && c.OfReasoningSummaryTextDelta.Delta != "":
			t.Errorf("the update streamed as reasoning: %q", c.OfReasoningSummaryTextDelta.Delta)
		case c.OfResponseCompleted != nil:
			completed = &c.OfResponseCompleted.Response
		}
	}

	// The update is announced as a commentary message once its text arrives,
	// and streams as ordinary output text.
	require.Len(t, added, 3)
	assert.Equal(t, "reasoning", added[0].Type)
	assert.Equal(t, "message", added[1].Type)
	assert.True(t, added[1].IsProgressUpdate())
	assert.Equal(t, []string{progressUpdateText}, textDeltas)

	require.Len(t, done, 3)
	assert.Equal(t, "reasoning", done[0].Type)
	assert.Equal(t, "EqMBCkYICxIM-reasoning", *done[0].EncryptedContent)
	assert.True(t, done[1].IsProgressUpdate())
	assert.Equal(t, progressUpdateText, (*done[1].Content)[0].OfOutputText.Text)
	require.NotNil(t, done[1].ThinkingSignature)
	assert.Equal(t, "Es8CCkYICxIM-update", *done[1].ThinkingSignature)
	assert.Equal(t, "function_call", done[2].Type)

	require.NotNil(t, completed)
	require.Len(t, completed.Output, 3)
	assert.NotNil(t, completed.Output[0].OfReasoning)
	assert.True(t, completed.Output[1].IsProgressUpdate())
	assert.Equal(t, "Es8CCkYICxIM-update", *completed.Output[1].OfOutputMessage.ThinkingSignature)
}

func TestStreaming_NoUpdatesWhenNotRequested(t *testing.T) {
	var done []responses.ChunkOutputItemData
	for _, c := range streamProgressUpdates(t, false) {
		if c.OfOutputItemDone != nil {
			done = append(done, c.OfOutputItemDone.Item)
		}
	}

	require.Len(t, done, 3)
	assert.Equal(t, "reasoning", done[0].Type)
	assert.Equal(t, "reasoning", done[1].Type, "without updates requested a block with text is reasoning")
	assert.Equal(t, progressUpdateText, (*done[1].Summary)[0].Text)
}

func TestProgressUpdates_RoundTripUnchanged(t *testing.T) {
	var resp Response
	require.NoError(t, sonic.Unmarshal([]byte(progressUpdatesResponseJSON), &resp))
	out := resp.ToNativeResponse(NativeRequestToRequest(updatesRequest("claude-opus-5-5")))

	// The agent loop feeds the output back as input on the next step.
	var history responses.InputMessageList
	for _, item := range out.Output {
		in, err := item.AsInput()
		require.NoError(t, err)
		history = append(history, in)
	}

	check := func(t *testing.T, history responses.InputMessageList) {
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

		// The commentary message goes back as the thinking block it came from.
		require.NotNil(t, blocks[1].OfThinking)
		wire, err := sonic.Marshal(&blocks[1])
		require.NoError(t, err)
		assert.JSONEq(t, `{"type":"thinking","thinking":"`+progressUpdateText+`","signature":"Es8CCkYICxIM-update"}`, string(wire))

		require.NotNil(t, blocks[2].OfToolUse)
		assert.Equal(t, "toolu_01D7FLrfh4GYq7yT1ULFeyMV", blocks[2].OfToolUse.ID)
	}

	t.Run("in memory", func(t *testing.T) { check(t, history) })

	t.Run("after a JSON round trip", func(t *testing.T) {
		// Stored history reloads assistant messages as EasyMessage.
		buf, err := sonic.Marshal(history)
		require.NoError(t, err)
		var reloaded responses.InputMessageList
		require.NoError(t, sonic.Unmarshal(buf, &reloaded))
		require.NotNil(t, reloaded[1].OfEasyInput)
		check(t, reloaded)
	})
}

func TestOpenAICommentaryGoesToClaudeAsText(t *testing.T) {
	// OpenAI's own commentary has no Claude signature, so Claude gets text.
	history := responses.InputMessageList{{OfOutputMessage: &responses.OutputMessage{
		ID: "msg_1", Role: constants.RoleAssistant, Phase: responses.PhaseCommentary,
		Content: &responses.OutputContent{{OfOutputText: &responses.OutputTextContent{Text: "Checking auth.py."}}},
	}}}

	msgs := NativeMessagesToMessage(responses.InputUnion{OfInputMessageList: history})

	require.Len(t, msgs, 1)
	require.Len(t, msgs[0].Content.OfList, 1)
	require.NotNil(t, msgs[0].Content.OfList[0].OfText)
	assert.Equal(t, "Checking auth.py.", msgs[0].Content.OfList[0].OfText.Text)
}

func TestAssistantTextFromEarlierStepIsSent(t *testing.T) {
	// Within a run the agent loop keeps the model's replies as OutputMessage
	// items; these used to be dropped from the next request.
	history := responses.InputMessageList{
		{OfEasyInput: &responses.EasyMessage{Role: constants.RoleUser, Content: responses.EasyInputContentUnion{OfString: utils.Ptr("Fix the test.")}}},
		{OfOutputMessage: &responses.OutputMessage{
			ID: "msg_1", Role: constants.RoleAssistant,
			Content: &responses.OutputContent{{OfOutputText: &responses.OutputTextContent{Text: "Looking at auth.py first."}}},
		}},
	}

	msgs := NativeMessagesToMessage(responses.InputUnion{OfInputMessageList: history})

	require.Len(t, msgs, 2)
	assert.Equal(t, RoleAssistant, msgs[1].Role)
	assert.Equal(t, "Looking at auth.py first.", msgs[1].Content.OfList[0].OfText.Text)
}

func TestGatewayOutbound_ProgressUpdateIsThinking(t *testing.T) {
	var resp Response
	require.NoError(t, sonic.Unmarshal([]byte(progressUpdatesResponseJSON), &resp))
	native := resp.ToNativeResponse(NativeRequestToRequest(updatesRequest("claude-opus-5-5")))

	t.Run("non-streaming", func(t *testing.T) {
		out := NativeResponseToResponse(native)
		require.Len(t, out.Content, 3)
		require.NotNil(t, out.Content[1].OfThinking)
		assert.Equal(t, progressUpdateText, out.Content[1].OfThinking.Thinking)
		assert.Equal(t, "Es8CCkYICxIM-update", out.Content[1].OfThinking.Signature)
	})

	t.Run("streaming", func(t *testing.T) {
		// Native chunks back out to an Anthropic-format client: the update is
		// a thinking block again, OpenAI-style commentary would be text.
		outbound := &NativeResponseChunkToResponseChunkConverter{}
		var blocks []*ContentUnion
		var thinking, signatures []string
		for _, native := range streamProgressUpdates(t, true) {
			for _, c := range outbound.NativeResponseChunkToResponseChunk(native) {
				if c.OfContentBlockStart != nil {
					blocks = append(blocks, c.OfContentBlockStart.ContentBlock)
				}
				if c.OfContentBlockDelta != nil && c.OfContentBlockDelta.Delta.OfThinking != nil && c.OfContentBlockDelta.Delta.OfThinking.Thinking != "" {
					thinking = append(thinking, c.OfContentBlockDelta.Delta.OfThinking.Thinking)
				}
				if c.OfContentBlockDelta != nil && c.OfContentBlockDelta.Delta.OfThinkingSignature != nil {
					signatures = append(signatures, c.OfContentBlockDelta.Delta.OfThinkingSignature.Signature)
				}
			}
		}

		require.Len(t, blocks, 3)
		assert.NotNil(t, blocks[0].OfThinking)
		assert.NotNil(t, blocks[1].OfThinking, "the update goes out as a thinking block, not text")
		assert.NotNil(t, blocks[2].OfToolUse)
		assert.Equal(t, []string{progressUpdateText}, thinking)
		assert.Equal(t, []string{"EqMBCkYICxIM-reasoning", "Es8CCkYICxIM-update"}, signatures)
	})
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
