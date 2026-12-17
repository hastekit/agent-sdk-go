package responses

import (
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"

	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
)

func reasoning(id, provider string) InputMessageUnion {
	return InputMessageUnion{OfReasoning: &ReasoningMessage{ID: id, EncryptedContent: utils.Ptr("sig-" + id), Provider: provider}}
}

func historyWithReasoning() *Request {
	return &Request{Input: InputUnion{OfInputMessageList: InputMessageList{
		UserMessage("hi"),
		reasoning("claude", "Anthropic"),
		reasoning("gpt", "OpenAI"),
		reasoning("old", ""),
	}}}
}

func reasoningIDs(t *testing.T, r *Request) []string {
	t.Helper()
	var ids []string
	for _, m := range r.Input.OfInputMessageList {
		if m.OfReasoning != nil {
			require.Empty(t, m.OfReasoning.Provider, "the origin tag never reaches a provider")
			ids = append(ids, m.OfReasoning.ID)
		}
	}
	return ids
}

func TestReasoningForDropsOtherProvidersReasoning(t *testing.T) {
	in := historyWithReasoning()

	require.Equal(t, []string{"claude", "old"}, reasoningIDs(t, ReasoningFor(in, "Anthropic")))
	require.Equal(t, []string{"gpt", "old"}, reasoningIDs(t, ReasoningFor(in, "OpenAI")))
	require.Equal(t, []string{"old"}, reasoningIDs(t, ReasoningFor(in, "Gemini")))
	require.Len(t, ReasoningFor(in, "Gemini").Input.OfInputMessageList, 2, "other items are kept")

	// The caller's request is untouched, so a fallback can send it elsewhere.
	require.Len(t, in.Input.OfInputMessageList, 4)
	require.Equal(t, "Anthropic", in.Input.OfInputMessageList[1].OfReasoning.Provider)
}

func TestWithoutSDKFieldsKeepsEveryReasoningItem(t *testing.T) {
	require.Equal(t, []string{"claude", "gpt", "old"}, reasoningIDs(t, WithoutSDKFields(historyWithReasoning())))
}

func TestUntaggedRequestIsNotCopied(t *testing.T) {
	in := &Request{Input: InputUnion{OfInputMessageList: InputMessageList{reasoning("old", "")}}}
	require.Same(t, in, ReasoningFor(in, "OpenAI"))
}

func thought(text, provider string) InputMessageUnion {
	return InputMessageUnion{OfReasoning: &ReasoningMessage{
		ID: "rs_1", EncryptedContent: utils.Ptr("sig"), Provider: provider,
		Summary: []SummaryTextContent{{Text: text}},
	}}
}

func TestReasoningForKeepsOnlyTheTextOfOtherProvidersReasoning(t *testing.T) {
	in := &Request{Input: InputUnion{OfInputMessageList: InputMessageList{thought("check the weather", "Anthropic")}}}

	r := ReasoningFor(in, "OpenAI").Input.OfInputMessageList[0].OfReasoning
	require.Equal(t, &ReasoningMessage{Summary: []SummaryTextContent{{Text: "check the weather"}}}, r)

	own := ReasoningFor(in, "Anthropic").Input.OfInputMessageList[0].OfReasoning
	require.Equal(t, "sig", *own.EncryptedContent, "a provider's own reasoning keeps its signature")
}

func TestReasoningText(t *testing.T) {
	r := &ReasoningMessage{Summary: []SummaryTextContent{{Text: " one "}, {Text: ""}, {Text: "two"}}}
	require.Equal(t, "<thinking>\none\n\ntwo\n</thinking>", ReasoningText(r))
	require.Empty(t, ReasoningText(&ReasoningMessage{Summary: []SummaryTextContent{{Text: " "}}}))
}

func TestUnsignedReasoningAsText(t *testing.T) {
	unsigned := InputMessageUnion{OfReasoning: &ReasoningMessage{ID: "rs_x", Summary: []SummaryTextContent{{Text: "plan"}}}}
	empty := InputMessageUnion{OfReasoning: &ReasoningMessage{}}
	signed := thought("mine", "")
	in := &Request{Input: InputUnion{OfInputMessageList: InputMessageList{UserMessage("hi"), unsigned, empty, signed}}}

	out := UnsignedReasoningAsText(in).Input.OfInputMessageList
	require.Len(t, out, 3, "reasoning with no text is dropped")
	require.Equal(t, constants.RoleAssistant, out[1].OfEasyInput.Role)
	require.Equal(t, "<thinking>\nplan\n</thinking>", *out[1].OfEasyInput.Content.OfString)
	require.Same(t, signed.OfReasoning, out[2].OfReasoning)
	require.Len(t, in.Input.OfInputMessageList, 4, "the caller's request is untouched")

	stored := &Request{Parameters: Parameters{Store: utils.Ptr(true)}, Input: InputUnion{OfInputMessageList: InputMessageList{unsigned}}}
	require.Same(t, stored, UnsignedReasoningAsText(stored), "a stored request can refer to reasoning by ID")
}
