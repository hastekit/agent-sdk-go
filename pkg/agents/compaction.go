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
func summarizationObserver(e *Agent, publish func(*responses.ResponseChunk), runID, reason string) history.SummarizationObserver {
	return func(started bool, result *history.SummaryResult, err error) {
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
	observer := summarizationObserver(e, publish, runID, summarizationOverflow)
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
