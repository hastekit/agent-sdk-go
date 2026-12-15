package agents

import (
	"context"
	"log/slog"

	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
)

const (
	summarizationAuto     = "auto"
	summarizationOverflow = "overflow"
)

// overflowKeepFractions are the shares of the summarizer's usual recent tail
// kept on each successive context overflow, before the run gives up.
var overflowKeepFractions = []float64{1, 0.5, 0.25, 0}

// summarizationObserver streams the start and end of a summarization.
func summarizationObserver(ctx context.Context, e *Agent, publish func(*responses.ResponseChunk), runID, reason string) history.SummarizationObserver {
	return func(started bool, result *history.SummaryResult, err error) {
		switch {
		case started:
			slog.InfoContext(ctx, "summarizing older history to fit the context window", slog.String("reason", reason))
		case err != nil:
			slog.WarnContext(ctx, "history summary failed", slog.String("reason", reason), slog.Any("error", err))
		default:
			slog.InfoContext(ctx, "history summarized", slog.String("reason", reason), slog.Bool("compacted", result != nil))
		}
		e.durableStep.Do(func() {
			if started {
				publish(&responses.ResponseChunk{OfSummarizationStarted: &responses.ChunkSummarization[constants.ChunkTypeSummarizationStarted]{RunID: runID, AgentName: e.Name, Reason: reason}})
				return
			}
			publish(&responses.ResponseChunk{OfSummarizationCompleted: &responses.ChunkSummarization[constants.ChunkTypeSummarizationCompleted]{RunID: runID, AgentName: e.Name, Compacted: result != nil, Failed: err != nil, Reason: reason}})
		})
	}
}

// compactAfterOverflow compacts the run after the provider refused its prompt
// as too long, keeping less of the recent tail on each attempt. It reports
// whether anything was cut; false leaves the refusal to fail the run.
func (e *Agent) compactAfterOverflow(ctx context.Context, run *history.ConversationRunManager, who principal.Principal, publish func(*responses.ResponseChunk), runID string, attempt *int) (bool, error) {
	observer := summarizationObserver(ctx, e, publish, runID, summarizationOverflow)
	for *attempt < len(overflowKeepFractions) {
		keep := overflowKeepFractions[*attempt]
		*attempt++
		compacted, err := run.Compact(ctx, who, observer, keep)
		if err != nil {
			return false, err
		}
		if compacted {
			slog.InfoContext(ctx, "context overflow: compacted and retrying", "agent", e.Name, "keep_fraction", keep)
			return true, nil
		}
	}
	return false, nil
}
