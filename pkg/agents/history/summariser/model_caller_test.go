package summariser

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/stretchr/testify/require"
)

// boundProvider is a CallProvider that records the calls it is bound for.
type boundProvider struct {
	*capturingProvider
	calls *[]llm.Call
	err   error
}

func (b boundProvider) For(call llm.Call) llm.Provider {
	*b.calls = append(*b.calls, call)
	return b
}

func (b boundProvider) NewResponses(ctx context.Context, in *responses.Request) (*responses.Response, error) {
	if b.err != nil {
		return nil, b.err
	}
	return b.capturingProvider.NewResponses(ctx, in)
}

func fourRuns() (map[string]string, []messages.Message) {
	return map[string]string{"a": "A", "b": "B", "c": "C", "d": "D"}, []messages.Message{msg("a"), msg("b"), msg("c"), msg("d")}
}

// The summary is the summarizer's own LLM's call, made for whom the run acts
// and routed to the configured model when there is one.
func TestSummaryCallIsMadeForTheRunsPrincipal(t *testing.T) {
	who := principal.Principal{ID: "ada@acme.io", Attributes: map[string]string{"account_id": "amg1"}}
	for _, modelName := range []string{"", "OpenAI/gpt-4o-mini"} {
		var calls []llm.Call
		s := NewLLMHistorySummarizer(&LLMHistorySummarizerOptions{
			LLM: boundProvider{capturingProvider: &capturingProvider{summary: "a summary"}, calls: &calls}, ModelName: modelName,
			Instruction: fakePrompt("summarize this"), TokenThreshold: 1000, KeepRecentCount: 2,
		})
		runOf, msgs := fourRuns()

		result, err := s.Summarize(t.Context(), who, runOf, msgs, 50000)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, []llm.Call{{Principal: who, Target: modelName}}, calls)
	}
}

// A summary the gateway declines leaves the history as it is, without failing
// the run.
func TestDeclinedSummaryIsSkipped(t *testing.T) {
	var calls []llm.Call
	s := NewLLMHistorySummarizer(&LLMHistorySummarizerOptions{
		LLM:         boundProvider{capturingProvider: &capturingProvider{}, calls: &calls, err: &llm.DeclinedError{Reply: "out of credits"}},
		Instruction: fakePrompt("summarize this"), TokenThreshold: 1000, KeepRecentCount: 2,
	})
	runOf, msgs := fourRuns()

	result, err := s.Summarize(t.Context(), principal.Principal{ID: "ada"}, runOf, msgs, 50000)
	require.NoError(t, err)
	require.Nil(t, result)
}

// A summarizer with no LLM says so.
func TestSummaryNeedsAnLLM(t *testing.T) {
	s := NewLLMHistorySummarizer(&LLMHistorySummarizerOptions{
		Instruction: fakePrompt("summarize this"), TokenThreshold: 1000, KeepRecentCount: 2,
	})
	runOf, msgs := fourRuns()

	_, err := s.Summarize(t.Context(), principal.Principal{}, runOf, msgs, 50000)
	require.ErrorContains(t, err, "no LLM")
}
