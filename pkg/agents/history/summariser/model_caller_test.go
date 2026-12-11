package summariser

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

// callerFunc is a history.ModelCaller made of one function.
type callerFunc func(ctx context.Context, modelName string, in *responses.Request) (*responses.Response, error)

func (f callerFunc) CallModel(ctx context.Context, modelName string, in *responses.Request) (*responses.Response, error) {
	return f(ctx, modelName, in)
}

func fourRuns() (map[string]string, []messages.Message) {
	return map[string]string{"a": "A", "b": "B", "c": "C", "d": "D"}, []messages.Message{msg("a"), msg("b"), msg("c"), msg("d")}
}

// The summarizer owns no provider: its call goes to the run's caller, routed
// to the configured model when there is one.
func TestSummaryCallGoesThroughTheRunsCaller(t *testing.T) {
	for _, modelName := range []string{"", "OpenAI/gpt-4o-mini"} {
		s := NewLLMHistorySummarizer(&LLMHistorySummarizerOptions{
			ModelName: modelName, Instruction: fakePrompt("summarize this"), TokenThreshold: 1000, KeepRecentCount: 2,
		})
		llm := &capturingProvider{summary: "a summary"}
		var calledWith string
		calls := 0
		runOf, msgs := fourRuns()

		result, err := s.Summarize(t.Context(), runOf, msgs, 50000, callerFunc(func(ctx context.Context, to string, in *responses.Request) (*responses.Response, error) {
			calls++
			calledWith = to
			return llm.NewResponses(ctx, in)
		}))
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, 1, calls)
		require.Equal(t, modelName, calledWith)
	}
}

// A middleware that declines the summary leaves the history as it is, without
// failing the run.
func TestDeclinedSummaryIsSkipped(t *testing.T) {
	s := NewLLMHistorySummarizer(&LLMHistorySummarizerOptions{
		Instruction: fakePrompt("summarize this"), TokenThreshold: 1000, KeepRecentCount: 2,
	})
	runOf, msgs := fourRuns()

	result, err := s.Summarize(t.Context(), runOf, msgs, 50000, callerFunc(func(context.Context, string, *responses.Request) (*responses.Response, error) {
		return nil, agents.ErrModelCallSkipped
	}))
	require.NoError(t, err)
	require.Nil(t, result)
}

// Outside a run there is no model to call, and the summarizer says so.
func TestSummaryNeedsTheRunsCaller(t *testing.T) {
	s := NewLLMHistorySummarizer(&LLMHistorySummarizerOptions{
		Instruction: fakePrompt("summarize this"), TokenThreshold: 1000, KeepRecentCount: 2,
	})
	runOf, msgs := fourRuns()

	_, err := s.Summarize(t.Context(), runOf, msgs, 50000, nil)
	require.ErrorContains(t, err, "no model caller")
}
