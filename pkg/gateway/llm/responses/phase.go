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
	// the short progress updates the model writes between tool calls as text.
	// Those items come back with Phase set to PhaseCommentary.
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

// ForOpenAI returns the list with the fields OpenAI's Responses API doesn't
// define removed, for providers that use that wire format and reject unknown
// fields (OpenAI, xAI):
//   - Gemini's thought signatures on assistant messages and function calls;
//   - Phase on reasoning items. OpenAI defines phase only on messages, so a
//     message keeps its phase.
//
// Items that carry none of these are shared, not copied, and l itself is never
// modified.
func (l InputMessageList) ForOpenAI() InputMessageList {
	var out InputMessageList
	for i, item := range l {
		switch {
		case item.OfReasoning != nil && item.OfReasoning.Phase != "":
			m := *item.OfReasoning
			m.Phase = ""
			item.OfReasoning = &m
		case item.OfOutputMessage != nil && item.OfOutputMessage.ThoughtSignature != nil:
			m := *item.OfOutputMessage
			m.ThoughtSignature = nil
			item.OfOutputMessage = &m
		case item.OfEasyInput != nil && item.OfEasyInput.ThoughtSignature != nil:
			m := *item.OfEasyInput
			m.ThoughtSignature = nil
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

// Phase labels the part an assistant output item plays in a turn. The values
// are the ones OpenAI's Responses API uses for the `phase` field of assistant
// messages.
//
// Two item types carry it:
//   - OutputMessage: set by OpenAI, and sent back unchanged on later turns.
//   - ReasoningMessage: set by the SDK on a Claude progress update, which
//     Claude returns as a thinking block (see ReasoningDisplayUpdates). The
//     field is not sent back to Anthropic; the thinking block is.
//
// An empty Phase means the provider gave no label.
type Phase string

const (
	// PhaseCommentary marks a short note written for the person watching the
	// agent between tool calls (what the model found, what it does next),
	// rather than private reasoning or the final answer.
	PhaseCommentary Phase = "commentary"
	// PhaseFinalAnswer marks the turn's final answer.
	PhaseFinalAnswer Phase = "final_answer"
)

// IsProgressUpdate reports whether the item is a progress update the model
// wrote between tool calls: a commentary-phase assistant message (OpenAI) or a
// commentary-phase reasoning item (Claude).
func (u *OutputMessageUnion) IsProgressUpdate() bool {
	switch {
	case u.OfOutputMessage != nil:
		return u.OfOutputMessage.Phase == PhaseCommentary
	case u.OfReasoning != nil:
		return u.OfReasoning.Phase == PhaseCommentary
	}
	return false
}

// IsProgressUpdate reports whether the streamed item is a progress update; see
// OutputMessageUnion.IsProgressUpdate. Claude progress updates are known only
// once the item is done, so this is reliable on response.output_item.done.
func (d *ChunkOutputItemData) IsProgressUpdate() bool {
	return (d.Type == "message" || d.Type == "reasoning") && d.Phase == PhaseCommentary
}
