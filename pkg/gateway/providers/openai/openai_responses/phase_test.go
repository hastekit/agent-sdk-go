package openai_responses

import (
	"testing"

	"github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// commentaryResponseJSON is a Responses API reply in which the model writes a
// preamble (phase "commentary") before a tool call. The reasoning item has no
// phase: OpenAI labels only assistant messages.
const commentaryResponseJSON = `{
  "id": "resp_01",
  "object": "response",
  "model": "gpt-5.5",
  "output": [
    {"id": "rs_01", "type": "reasoning", "summary": [], "encrypted_content": "gAAAA-reasoning"},
    {"id": "msg_01", "type": "message", "role": "assistant", "status": "completed", "phase": "commentary",
     "content": [{"type": "output_text", "text": "Checking the auth module for the token refresh path.", "annotations": []}]},
    {"id": "fc_01", "type": "function_call", "call_id": "call_01", "name": "read_file", "arguments": "{\"path\":\"auth.py\"}"}
  ],
  "usage": {"input_tokens": 50, "output_tokens": 30, "total_tokens": 80}
}`

func TestResponse_PhaseIsParsed(t *testing.T) {
	var resp Response
	require.NoError(t, sonic.Unmarshal([]byte(commentaryResponseJSON), &resp))
	out := resp.ToNativeResponse()

	require.Len(t, out.Output, 3)
	assert.False(t, out.Output[0].IsProgressUpdate(), "OpenAI reasoning items carry no phase")
	require.NotNil(t, out.Output[1].OfOutputMessage)
	assert.Equal(t, responses.PhaseCommentary, out.Output[1].OfOutputMessage.Phase)
	assert.True(t, out.Output[1].IsProgressUpdate())
	assert.False(t, out.Output[2].IsProgressUpdate())
}

func TestStreamChunk_PhaseIsParsed(t *testing.T) {
	done := `{"type":"response.output_item.done","sequence_number":7,"output_index":1,"item":{
		"id":"msg_02","type":"message","role":"assistant","status":"completed","phase":"final_answer",
		"content":[{"type":"output_text","text":"Fixed: the retry path now refreshes the token.","annotations":[]}]}}`

	var chunk responses.ResponseChunk
	require.NoError(t, sonic.Unmarshal([]byte(done), &chunk))

	require.NotNil(t, chunk.OfOutputItemDone)
	assert.Equal(t, responses.PhaseFinalAnswer, chunk.OfOutputItemDone.Item.Phase)
	assert.False(t, chunk.OfOutputItemDone.Item.IsProgressUpdate())
}

func TestPhase_SentBackOnLaterTurns(t *testing.T) {
	var resp Response
	require.NoError(t, sonic.Unmarshal([]byte(commentaryResponseJSON), &resp))

	// OpenAI asks for phase to be resent on assistant messages.
	in, err := resp.ToNativeResponse().Output[1].AsInput()
	require.NoError(t, err)
	body, err := sonic.Marshal(&in)
	require.NoError(t, err)
	assert.Contains(t, string(body), `"phase":"commentary"`)

	// An input message from a gateway client keeps it as well.
	var easy responses.InputMessageUnion
	require.NoError(t, sonic.Unmarshal([]byte(`{"type":"message","role":"assistant","phase":"commentary","content":"Checking auth.py."}`), &easy))
	require.NotNil(t, easy.OfEasyInput)
	assert.Equal(t, responses.PhaseCommentary, easy.OfEasyInput.Phase)
}

func TestNativeRequestToRequest_DropsDisplay(t *testing.T) {
	in := &responses.Request{
		Model: "gpt-5.5",
		Parameters: responses.Parameters{
			Reasoning: &responses.ReasoningParam{
				Effort:  utils.Ptr("high"),
				Summary: utils.Ptr("auto"),
				Display: responses.ReasoningDisplayUpdates,
			},
		},
	}

	out := NativeRequestToRequest(in)

	body, err := sonic.Marshal(out)
	require.NoError(t, err)
	assert.NotContains(t, string(body), `"display"`, "OpenAI rejects unknown reasoning fields")
	assert.Contains(t, string(body), `"effort":"high"`)
	assert.Contains(t, string(body), `"summary":"auto"`)
	assert.Equal(t, responses.ReasoningDisplayUpdates, in.Reasoning.Display, "the caller's request is not modified")
}

func TestNativeRequestToRequest_DropsGeminiThoughtSignatures(t *testing.T) {
	// A conversation that moves from Gemini to OpenAI carries Gemini's
	// signatures, which OpenAI would reject as unknown parameters.
	in := &responses.Request{
		Model: "gpt-5.5",
		Input: responses.InputUnion{OfInputMessageList: responses.InputMessageList{
			{OfOutputMessage: &responses.OutputMessage{
				ID: "msg_1", Role: "assistant", ThoughtSignature: utils.Ptr("sig-text"),
				Content: &responses.OutputContent{{OfOutputText: &responses.OutputTextContent{Text: "Hi."}}},
			}},
			{OfFunctionCall: &responses.FunctionCallMessage{
				CallID: "c1", Name: "get_order", Arguments: "{}", ThoughtSignature: utils.Ptr("sig-call"),
			}},
		}},
	}

	body, err := sonic.Marshal(NativeRequestToRequest(in))
	require.NoError(t, err)
	assert.NotContains(t, string(body), "thought_signature")
	assert.Equal(t, "sig-text", *in.Input.OfInputMessageList[0].OfOutputMessage.ThoughtSignature,
		"the caller's history is not modified")
}

func TestNativeRequestToRequest_DropsPhaseFromReasoningOnly(t *testing.T) {
	// A Claude progress update is a reasoning item with phase "commentary";
	// OpenAI defines phase only on messages.
	in := &responses.Request{
		Model: "gpt-5.5",
		Input: responses.InputUnion{OfInputMessageList: responses.InputMessageList{
			{OfReasoning: &responses.ReasoningMessage{
				ID: "rs_1", Phase: responses.PhaseCommentary, EncryptedContent: utils.Ptr("sig"),
				Summary: []responses.SummaryTextContent{{Text: "Editing auth.py."}},
			}},
			{OfOutputMessage: &responses.OutputMessage{
				ID: "msg_1", Role: "assistant", Phase: responses.PhaseCommentary,
				Content: &responses.OutputContent{{OfOutputText: &responses.OutputTextContent{Text: "Checking auth.py."}}},
			}},
		}},
	}

	out := NativeRequestToRequest(in)

	list := out.Input.OfInputMessageList
	require.Len(t, list, 2)
	reasoning, err := sonic.Marshal(&list[0])
	require.NoError(t, err)
	assert.NotContains(t, string(reasoning), `"phase"`)
	message, err := sonic.Marshal(&list[1])
	require.NoError(t, err)
	assert.Contains(t, string(message), `"phase":"commentary"`)
	assert.Equal(t, responses.PhaseCommentary, in.Input.OfInputMessageList[0].OfReasoning.Phase,
		"the caller's history is not modified")
}

// The gateway's OpenAI endpoint serves native output to OpenAI clients; the
// phase on Claude progress updates (reasoning items) is not part of OpenAI's
// schema, so it is dropped there. Messages keep theirs.
func TestNativeResponseToResponse_DropsPhaseFromReasoningOnly(t *testing.T) {
	in := &responses.Response{
		ID: "resp_1",
		Output: []responses.OutputMessageUnion{
			{OfReasoning: &responses.ReasoningMessage{
				ID: "rs_1", Phase: responses.PhaseCommentary, EncryptedContent: utils.Ptr("sig"),
				Summary: []responses.SummaryTextContent{{Text: "Editing auth.py."}},
			}},
			{OfOutputMessage: &responses.OutputMessage{
				ID: "msg_1", Role: "assistant", Phase: responses.PhaseFinalAnswer,
				Content: &responses.OutputContent{{OfOutputText: &responses.OutputTextContent{Text: "Fixed."}}},
			}},
		},
	}

	out := NativeResponseToResponse(in)

	body, err := sonic.Marshal(out)
	require.NoError(t, err)
	assert.NotContains(t, string(body), `"phase":"commentary"`)
	assert.Contains(t, string(body), `"phase":"final_answer"`)
	assert.Contains(t, string(body), `"text":"Editing auth.py."`, "the update's text is still served")
	assert.Equal(t, responses.PhaseCommentary, in.Output[0].OfReasoning.Phase, "the native response is not modified")
}

func TestNativeResponseChunkToResponseChunk_DropsPhaseFromReasoningOnly(t *testing.T) {
	update := &responses.ReasoningMessage{
		ID: "rs_1", Phase: responses.PhaseCommentary, EncryptedContent: utils.Ptr("sig"),
		Summary: []responses.SummaryTextContent{{Text: "Editing auth.py."}},
	}
	chunks := []*responses.ResponseChunk{
		{OfOutputItemDone: &responses.ChunkOutputItem[constants.ChunkTypeOutputItemDone]{
			Item: responses.ChunkOutputItemData{
				Type: "reasoning", Id: "rs_1", Phase: responses.PhaseCommentary,
				Summary: &update.Summary, EncryptedContent: update.EncryptedContent,
			},
		}},
		{OfOutputItemDone: &responses.ChunkOutputItem[constants.ChunkTypeOutputItemDone]{
			Item: responses.ChunkOutputItemData{
				Type: "message", Id: "msg_1", Role: "assistant", Phase: responses.PhaseCommentary,
				Content: &responses.ChunkOutputItemContent{{OfOutputText: &responses.OutputTextContent{Text: "Checking auth.py."}}},
			},
		}},
		{OfResponseCompleted: &responses.ChunkResponse[constants.ChunkTypeResponseCompleted]{
			Response: responses.ChunkResponseData{Id: "resp_1", Output: []responses.OutputMessageUnion{{OfReasoning: update}}},
		}},
		{OfOutputTextDelta: &responses.ChunkOutputText[constants.ChunkTypeOutputTextDelta]{ItemId: "msg_2", Delta: "Fixed."}},
	}

	var bodies []string
	for _, in := range chunks {
		out := NativeResponseChunkToResponseChunk(in)
		assert.Equal(t, in.ChunkType(), out.ChunkType())
		body, err := sonic.Marshal(out)
		require.NoError(t, err)
		bodies = append(bodies, string(body))
	}

	assert.NotContains(t, bodies[0], `"phase"`, "reasoning item done")
	assert.Contains(t, bodies[1], `"phase":"commentary"`, "messages keep their phase")
	assert.NotContains(t, bodies[2], `"phase"`, "reasoning item in response.completed")
	assert.Contains(t, bodies[3], `"delta":"Fixed."`, "other chunks pass through")

	assert.Equal(t, responses.PhaseCommentary, chunks[0].OfOutputItemDone.Item.Phase, "native chunks are not modified")
	assert.Equal(t, responses.PhaseCommentary, update.Phase)
}
