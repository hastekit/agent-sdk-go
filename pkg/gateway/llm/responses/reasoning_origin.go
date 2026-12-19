package responses

import (
	"strings"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
)

// ReasoningFor is in as provider may receive it. Reasoning another provider
// produced keeps only its text, since its signature, encrypted content and ID
// are only valid there; with no text it is dropped. Origin tags are removed.
// Untagged reasoning is kept. in itself is left alone, so a fallback can
// still send it elsewhere.
func ReasoningFor(in *Request, provider string) *Request {
	return rewriteReasoning(in, func(r *ReasoningMessage) *ReasoningMessage {
		if r.Provider == provider {
			return r
		}
		if ReasoningText(r) == "" {
			return nil
		}
		return &ReasoningMessage{Type: r.Type, Summary: r.Summary}
	})
}

// ReasoningText is r's text marked as reasoning, for a provider that only
// takes reasoning it signed itself, or "" when r has no text.
func ReasoningText(r *ReasoningMessage) string {
	var parts []string
	for _, s := range r.Summary {
		if t := strings.TrimSpace(s.Text); t != "" {
			parts = append(parts, t)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "<thinking>\n" + strings.Join(parts, "\n\n") + "\n</thinking>"
}

// UnsignedReasoningAsText turns reasoning with no encrypted content into an
// assistant message holding its marked text, for the OpenAI Responses API,
// which ignores such reasoning, or looks it up by ID when the request is
// stored. Reasoning with no text is dropped.
func UnsignedReasoningAsText(in *Request) *Request {
	unsigned := func(r *ReasoningMessage) bool {
		return (r.EncryptedContent == nil || *r.EncryptedContent == "") && !(r.ID != "" && in.Store != nil && *in.Store)
	}
	if in == nil || !hasReasoning(in, unsigned) {
		return in
	}
	items := make(InputMessageList, 0, len(in.Input.OfInputMessageList))
	for _, msg := range in.Input.OfInputMessageList {
		if r := msg.OfReasoning; r != nil && unsigned(r) {
			text := ReasoningText(r)
			if text == "" {
				continue
			}
			msg = InputMessageUnion{OfEasyInput: &EasyMessage{
				Role:    constants.RoleAssistant,
				Content: EasyInputContentUnion{OfString: &text},
			}}
		}
		items = append(items, msg)
	}
	out := *in
	out.Input.OfInputMessageList = items
	return &out
}

// WithoutSDKFields is in without the fields the SDK keeps on items for its
// own use, for a provider client that sends the request as it is: reasoning
// origin tags (every reasoning item is kept) and Gemini's thought signatures
// on function calls, which no other API accepts.
func WithoutSDKFields(in *Request) *Request {
	out := rewriteReasoning(in, func(r *ReasoningMessage) *ReasoningMessage { return r })
	if !hasThoughtSignature(out) {
		return out
	}
	if out == in {
		copied := *in
		out = &copied
	}
	items := make(InputMessageList, len(out.Input.OfInputMessageList))
	for i, msg := range out.Input.OfInputMessageList {
		if fc := msg.OfFunctionCall; fc != nil && fc.ThoughtSignature != nil {
			unsigned := *fc
			unsigned.ThoughtSignature = nil
			msg = InputMessageUnion{OfFunctionCall: &unsigned}
		}
		items[i] = msg
	}
	out.Input.OfInputMessageList = items
	return out
}

func hasThoughtSignature(in *Request) bool {
	if in == nil {
		return false
	}
	for _, msg := range in.Input.OfInputMessageList {
		if msg.OfFunctionCall != nil && msg.OfFunctionCall.ThoughtSignature != nil {
			return true
		}
	}
	return false
}

// rewriteReasoning copies in, putting what keep returns for each tagged
// reasoning item in its place (nil drops it), with the tag removed.
func rewriteReasoning(in *Request, keep func(*ReasoningMessage) *ReasoningMessage) *Request {
	tagged := func(r *ReasoningMessage) bool { return r.Provider != "" }
	if in == nil || !hasReasoning(in, tagged) {
		return in
	}
	kept := make(InputMessageList, 0, len(in.Input.OfInputMessageList))
	for _, msg := range in.Input.OfInputMessageList {
		r := msg.OfReasoning
		if r == nil || r.Provider == "" {
			kept = append(kept, msg)
			continue
		}
		r = keep(r)
		if r == nil {
			continue
		}
		untagged := *r
		untagged.Provider = ""
		kept = append(kept, InputMessageUnion{OfReasoning: &untagged})
	}
	out := *in
	out.Input.OfInputMessageList = kept
	return &out
}

func hasReasoning(in *Request, match func(*ReasoningMessage) bool) bool {
	for _, msg := range in.Input.OfInputMessageList {
		if msg.OfReasoning != nil && match(msg.OfReasoning) {
			return true
		}
	}
	return false
}
