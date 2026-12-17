package gemini_responses

import (
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
)

// completedCalls streams chunks through a converter and returns the completed
// response's function calls and model.
func completedCalls(t *testing.T, chunks ...*Response) ([]*responses.FunctionCallMessage, string) {
	t.Helper()
	c := newGeminiToNativeConverter()
	var out []*responses.ResponseChunk
	for _, chunk := range chunks {
		out = append(out, c.ResponseChunkToNativeResponseChunk(chunk)...)
	}
	out = append(out, c.ResponseChunkToNativeResponseChunk(nil)...)
	for _, chunk := range out {
		if done := chunk.OfResponseCompleted; done != nil {
			var calls []*responses.FunctionCallMessage
			for _, o := range done.Response.Output {
				if o.OfFunctionCall != nil {
					calls = append(calls, o.OfFunctionCall)
				}
			}
			return calls, done.Response.Model
		}
	}
	t.Fatal("no response.completed")
	return nil, ""
}

func callPart(city string, signature *string) Part {
	return Part{FunctionCall: &FunctionCall{Name: "get_weather", Args: map[string]any{"city": city}}, ThoughtSignature: signature}
}

func chunkWith(parts ...Part) *Response {
	return &Response{ResponseID: "resp_1", ModelVersion: "gemini-3.5-flash", Candidates: []Candidate{{Content: Content{Role: RoleModel, Parts: parts}}}}
}

// Gemini 3 needs a call's thought signature back with the call, so the
// completed response keeps it; the model is the model, not the response id.
func TestCompletedCallKeepsItsThoughtSignature(t *testing.T) {
	calls, model := completedCalls(t, chunkWith(callPart("Paris", utils.Ptr("sig-paris"))))
	require.Len(t, calls, 1)
	require.Equal(t, "sig-paris", *calls[0].ThoughtSignature)
	require.Equal(t, "gemini-3.5-flash", model)
}

// Parallel calls arrive as consecutive parts, each whole: they are separate
// calls, not one call's arguments run together.
func TestParallelCallsStaySeparate(t *testing.T) {
	calls, _ := completedCalls(t, chunkWith(callPart("Paris", utils.Ptr("sig")), callPart("Rome", nil)))
	require.Len(t, calls, 2)
	require.JSONEq(t, `{"city":"Paris"}`, calls[0].Arguments)
	require.JSONEq(t, `{"city":"Rome"}`, calls[1].Arguments)
	require.NotEqual(t, calls[0].CallID, calls[1].CallID)
	require.Equal(t, "sig", *calls[0].ThoughtSignature)
	require.Nil(t, calls[1].ThoughtSignature, "Gemini signs only the first of parallel calls")
}

func call(id string, signature *string) responses.InputMessageUnion {
	return responses.InputMessageUnion{OfFunctionCall: &responses.FunctionCallMessage{CallID: id, Name: "get_weather", Arguments: `{"city":"Paris"}`, ThoughtSignature: signature}}
}

func output(id string) responses.InputMessageUnion {
	return responses.InputMessageUnion{OfFunctionCallOutput: &responses.FunctionCallOutputMessage{CallID: id, Output: responses.FunctionCallOutputContentUnion{OfString: utils.Ptr("18C")}}}
}

func signatures(contents []Content) []string {
	var sigs []string
	for _, c := range contents {
		for _, p := range c.Parts {
			if p.FunctionCall != nil {
				s := ""
				if p.ThoughtSignature != nil {
					s = *p.ThoughtSignature
				}
				sigs = append(sigs, s)
			}
		}
	}
	return sigs
}

// A call another model made has no signature of Gemini's. In the current turn
// it gets the documented placeholder; in earlier turns none is needed; a
// signature Gemini gave is kept.
func TestForeignCallsInTheCurrentTurnGetThePlaceholder(t *testing.T) {
	in := &responses.Request{Input: responses.InputUnion{OfInputMessageList: responses.InputMessageList{
		responses.UserMessage("Paris?"),
		call("call_old", nil), output("call_old"),
		responses.UserMessage("And Rome?"),
		call("call_own", utils.Ptr("gemini-sig")), output("call_own"),
		call("toolu_foreign", nil), output("toolu_foreign"),
	}}}
	got := signatures(ResponsesInputToGeminiResponsesInput(in).Contents)
	require.Equal(t, []string{"", "gemini-sig", skipThoughtSignature}, got)
}

// Gemini takes unsigned thought text, so reasoning from any provider goes in
// as a thought part.
func TestReasoningBecomesAThoughtPart(t *testing.T) {
	in := &responses.Request{Input: responses.InputUnion{OfInputMessageList: responses.InputMessageList{
		responses.UserMessage("Paris?"),
		{OfReasoning: &responses.ReasoningMessage{Summary: []responses.SummaryTextContent{{Text: "use the tool"}}}},
		{OfReasoning: &responses.ReasoningMessage{}},
	}}}
	contents := ResponsesInputToGeminiResponsesInput(in).Contents
	require.Len(t, contents, 2, "reasoning with no text is dropped")
	require.Equal(t, RoleModel, contents[1].Role)
	require.Equal(t, "use the tool", *contents[1].Parts[0].Text)
	require.True(t, contents[1].Parts[0].IsThought())
}
