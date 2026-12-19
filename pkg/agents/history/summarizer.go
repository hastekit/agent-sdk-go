package history

import (
	"context"
	"strings"

	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
)

// SummaryResult contains the result of summarization including metadata needed for saving
type SummaryResult struct {
	Summary *messages.Message // The summary message
	// MessagesToKeep is the suffix of the messages handed in that stays as is.
	// Everything before it is replaced by Summary in what the model is sent.
	MessagesToKeep []messages.Message
	// LastSummarizedRunID is the last run wholly covered by Summary, for
	// persistence to trim on load. Empty when no whole run is covered.
	LastSummarizedRunID string
	SummaryID           string // Unique ID for the summary (generated if empty)

	// Usage reports what producing this summary cost, for summarizers that
	// call a model to do it. The run manager bills it to the run without
	// letting it disturb the context-occupancy signal — see
	// ConversationRunManager.TrackAuxiliaryUsage. Nil for summarizers that
	// need no model call, such as the sliding window.
	//
	// It rides back on the result rather than being reported by the summarizer
	// directly because that is the value the durable runtimes already serialize
	// across the activity boundary; a summarizer running as a Temporal or
	// Restate activity has no handle on the run manager to report to.
	Usage *responses.Usage
}

type HistorySummarizer interface {
	// ShouldSummarize is a deterministic, side-effect-free decision based on the
	// supplied history, current context size, and summarizer configuration.
	// It runs locally, including during durable workflow replay: no I/O,
	// model calls, wall-clock reads, or mutable external state.
	ShouldSummarize(ctx context.Context, msgIdToRunId map[string]string, messages []messages.Message, contextTokens int) (bool, error)
	// Summarize takes a list of messages and returns a summary result (nil when
	// skipped). who is whom the run acts for: a summarizer that calls a model
	// makes the call for them, so it is billed and traced to them.
	Summarize(ctx context.Context, who principal.Principal, msgIdToRunId map[string]string, messages []messages.Message, contextTokens int) (*SummaryResult, error)
}

// ForcedSummarizer is a HistorySummarizer that can also compact on demand,
// past its own trigger: after the provider refused a request as too long.
type ForcedSummarizer interface {
	// SummarizeForced compacts messages keeping keepFraction of the recent
	// tail the summarizer would normally keep. Nil means nothing more can be
	// cut.
	SummarizeForced(ctx context.Context, who principal.Principal, msgIdToRunId map[string]string, messages []messages.Message, keepFraction float64) (*SummaryResult, error)
}

// SummarizationObserver receives start and end notifications around a summarizer
// execution after its decision to compact. End includes the result or error. Observers
// run in the caller, outside any durable summarizer activity.
type SummarizationObserver func(started bool, result *SummaryResult, err error)

// SummaryMessagePrefix opens the text of the message an LLM summarizer puts
// in place of the turns it compacted. The message is a user-role turn — a
// summary distilled from tool output must not carry system authority — so
// this prefix is what tells it apart from something a person wrote.
const SummaryMessagePrefix = "<conversation_summary>\n"

// IsSummaryMessage reports whether a bundle is a summarizer's replacement for
// earlier turns rather than a message anyone sent. Views of a thread skip it.
func IsSummaryMessage(bundle messages.Message) bool {
	_, ok := SummaryText(bundle)
	return ok
}

// SummaryText is the text of a summary bundle, frame included. A summary read
// back from JSON decodes as an easy input rather than an input message, so
// both shapes are read.
func SummaryText(bundle messages.Message) (string, bool) {
	if bundle.SenderID != "" || bundle.BackgroundTaskID != "" || len(bundle.Messages) != 1 {
		return "", false
	}
	var text string
	switch msg := bundle.Messages[0]; {
	case msg.OfInputMessage != nil:
		m := msg.OfInputMessage
		if m.Role != constants.RoleUser || len(m.Content) == 0 || m.Content[0].OfInputText == nil {
			return "", false
		}
		text = m.Content[0].OfInputText.Text
	case msg.OfEasyInput != nil:
		m := msg.OfEasyInput
		if m.Role != constants.RoleUser {
			return "", false
		}
		switch {
		case m.Content.OfString != nil:
			text = *m.Content.OfString
		case len(m.Content.OfInputMessageList) > 0 && m.Content.OfInputMessageList[0].OfInputText != nil:
			text = m.Content.OfInputMessageList[0].OfInputText.Text
		default:
			return "", false
		}
	default:
		return "", false
	}
	if !strings.HasPrefix(text, SummaryMessagePrefix) {
		return "", false
	}
	return text, true
}
