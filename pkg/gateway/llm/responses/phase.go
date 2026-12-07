package responses

// ReasoningDisplay selects which reasoning text the model returns. It is the
// provider-neutral form of Anthropic's `thinking.display`.
//
// Providers without a matching control ignore it: OpenAI and Gemini keep using
// ReasoningParam.Summary and their own include-thoughts settings.
type ReasoningDisplay string

const (
	// ReasoningDisplaySummarized returns a readable summary of the reasoning.
	ReasoningDisplaySummarized ReasoningDisplay = "summarized"
	// ReasoningDisplayOmitted returns reasoning items with no text; their
	// encrypted content still carries the reasoning for later turns.
	ReasoningDisplayOmitted ReasoningDisplay = "omitted"
	// ReasoningDisplayUpdates hides the reasoning, as Omitted does, but returns
	// the short progress updates the model writes between tool calls. Each one
	// comes back as an assistant message with Phase PhaseCommentary, the way
	// OpenAI returns its own, carrying Claude's signature in ThinkingSignature.
	ReasoningDisplayUpdates ReasoningDisplay = "updates"
)

// WithoutDisplay returns a copy of p with Display cleared, for providers whose
// wire format has no `display` field and would reject it. It returns nil for a
// nil p.
func (p *ReasoningParam) WithoutDisplay() *ReasoningParam {
	if p == nil {
		return nil
	}
	c := *p
	c.Display = ""
	return &c
}

// ForOpenAI returns the list with the provider signatures OpenAI's Responses
// API doesn't define removed from assistant messages and function calls, for
// providers that use that wire format and reject unknown fields (OpenAI, xAI):
// Gemini's thought signatures and Claude's thinking signatures. Messages keep
// their phase, which OpenAI defines.
//
// Items that carry neither are shared, not copied, and l itself is never
// modified.
func (l InputMessageList) ForOpenAI() InputMessageList {
	var out InputMessageList
	for i, item := range l {
		switch {
		case item.OfOutputMessage != nil &&
			(item.OfOutputMessage.ThoughtSignature != nil || item.OfOutputMessage.ThinkingSignature != nil):
			m := *item.OfOutputMessage
			m.ThoughtSignature, m.ThinkingSignature = nil, nil
			item.OfOutputMessage = &m
		case item.OfEasyInput != nil &&
			(item.OfEasyInput.ThoughtSignature != nil || item.OfEasyInput.ThinkingSignature != nil):
			m := *item.OfEasyInput
			m.ThoughtSignature, m.ThinkingSignature = nil, nil
			item.OfEasyInput = &m
		case item.OfFunctionCall != nil && item.OfFunctionCall.ThoughtSignature != nil:
			m := *item.OfFunctionCall
			m.ThoughtSignature = nil
			item.OfFunctionCall = &m
		default:
			if out != nil {
				out = append(out, item)
			}
			continue
		}
		if out == nil {
			out = append(make(InputMessageList, 0, len(l)), l[:i]...)
		}
		out = append(out, item)
	}
	if out == nil {
		return l
	}
	return out
}

// Phase labels the part an assistant message plays in a turn, as the `phase`
// field of OpenAI's Responses API does, with the same values.
//
// OpenAI sets it on its own messages. The SDK also sets it on Claude progress
// updates (see ReasoningDisplayUpdates), which it turns into commentary
// messages. Keep it when a message is sent back on later turns. An empty Phase
// means the provider gave no label.
type Phase string

const (
	// PhaseCommentary marks a short note written for the person watching the
	// agent between tool calls (what the model found, what it does next),
	// rather than the final answer.
	PhaseCommentary Phase = "commentary"
	// PhaseFinalAnswer marks the turn's final answer.
	PhaseFinalAnswer Phase = "final_answer"
)

// IsProgressUpdate reports whether the item is a progress update the model
// wrote between tool calls: an assistant message with Phase PhaseCommentary,
// from OpenAI or from Claude.
func (u *OutputMessageUnion) IsProgressUpdate() bool {
	return u.OfOutputMessage != nil && u.OfOutputMessage.Phase == PhaseCommentary
}

// IsProgressUpdate reports whether the streamed item is a progress update; see
// OutputMessageUnion.IsProgressUpdate.
func (d *ChunkOutputItemData) IsProgressUpdate() bool {
	return d.Type == "message" && d.Phase == PhaseCommentary
}
