package history

import (
	"context"
	"strings"

	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// SummaryResult contains the result of summarization including metadata needed for saving
type SummaryResult struct {
	Summary             *messages.Message // The summary message
	MessagesToKeep      []messages.Message
	LastSummarizedRunID string // ID of the last run that was summarized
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

// ModelCaller makes a model call for the run in flight, through the run's
// model middleware, so the call carries the run's identity and is seen by
// whatever meters or limits the run's calls. A non-empty modelName routes the
// call to another model ("Provider/model") than the agent's.
type ModelCaller interface {
	CallModel(ctx context.Context, modelName string, request *responses.Request) (*responses.Response, error)
}

type HistorySummarizer interface {
	// ShouldSummarize is a deterministic, side-effect-free decision based on the
	// supplied history, current context size, and summarizer configuration.
	// It runs locally, including during durable workflow replay: no I/O,
	// model calls, wall-clock reads, or mutable external state.
	ShouldSummarize(ctx context.Context, msgIdToRunId map[string]string, messages []messages.Message, contextTokens int) (bool, error)
	// Summarize takes a list of messages and returns a summary result (nil when skipped).
	// A summarizer that needs a model calls it through llm, never a provider
	// of its own. llm is nil outside a run.
	Summarize(ctx context.Context, msgIdToRunId map[string]string, messages []messages.Message, contextTokens int, llm ModelCaller) (*SummaryResult, error)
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
	if bundle.SenderID != "" || bundle.BackgroundTaskID != "" || len(bundle.Messages) != 1 {
		return false
	}
	m := bundle.Messages[0].OfInputMessage
	if m == nil || m.Role != constants.RoleUser || len(m.Content) == 0 || m.Content[0].OfInputText == nil {
		return false
	}
	return strings.HasPrefix(m.Content[0].OfInputText.Text, SummaryMessagePrefix)
}
