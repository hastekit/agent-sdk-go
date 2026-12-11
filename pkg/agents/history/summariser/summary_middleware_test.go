package summariser

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

type modelWrap func(next agents.ModelCallFunc) agents.ModelCallFunc

func (w modelWrap) WrapModelCall(next agents.ModelCallFunc) agents.ModelCallFunc { return w(next) }

type countingProvider struct {
	fakeProvider
	calls int
}

func (p *countingProvider) NewResponses(ctx context.Context, in *responses.Request) (*responses.Response, error) {
	p.calls++
	return p.fakeProvider.NewResponses(ctx, in)
}

func summaryFixture() (*LLMHistorySummarizer, *countingProvider, map[string]string, []messages.Message) {
	provider := &countingProvider{fakeProvider: fakeProvider{resp: &responses.Response{
		Output: []responses.OutputMessageUnion{{OfOutputMessage: &responses.OutputMessage{
			ID: "msg-1", Role: constants.RoleAssistant,
			Content: &responses.OutputContent{{OfOutputText: &responses.OutputTextContent{Text: "a summary"}}},
		}}},
	}}}
	s := NewLLMHistorySummarizer(&LLMHistorySummarizerOptions{
		LLM: provider, Instruction: fakePrompt("summarize this"), TokenThreshold: 1000, KeepRecentCount: 2,
	})
	msgs := []messages.Message{msg("a"), msg("b"), msg("c"), msg("d")}
	return s, provider, map[string]string{"a": "A", "b": "B", "c": "C", "d": "D"}, msgs
}

// The summary call reaches the run's middleware, marked as a summary.
func TestSummaryCallSeesRunMiddleware(t *testing.T) {
	s, provider, runOf, msgs := summaryFixture()
	var purpose, thread string
	wrap := modelWrap(func(next agents.ModelCallFunc) agents.ModelCallFunc {
		return func(ctx context.Context, call *agents.ModelCall, request *responses.Request) (*responses.Response, error) {
			purpose, thread = call.Purpose, call.ThreadID
			return next(ctx, call, request)
		}
	})
	ctx := agents.WithAuxiliaryModelCalls(t.Context(), []agents.ModelCallMiddleware{wrap}, &agents.ModelCall{ThreadID: "thread"})

	result, err := s.Summarize(ctx, runOf, msgs, 50000)
	if err != nil || result == nil {
		t.Fatalf("Summarize = %v, %v; want a summary", result, err)
	}
	if purpose != agents.ModelCallPurposeSummary || thread != "thread" {
		t.Errorf("middleware saw purpose %q thread %q", purpose, thread)
	}
	if provider.calls != 1 {
		t.Errorf("provider called %d times, want 1", provider.calls)
	}
}

// A middleware that declines the summary leaves history as is, without failing.
func TestDeclinedSummaryIsSkipped(t *testing.T) {
	s, provider, runOf, msgs := summaryFixture()
	decline := modelWrap(func(agents.ModelCallFunc) agents.ModelCallFunc {
		return func(context.Context, *agents.ModelCall, *responses.Request) (*responses.Response, error) {
			return nil, agents.ErrModelCallSkipped
		}
	})
	ctx := agents.WithAuxiliaryModelCalls(t.Context(), []agents.ModelCallMiddleware{decline}, &agents.ModelCall{})

	result, err := s.Summarize(ctx, runOf, msgs, 50000)
	if err != nil || result != nil {
		t.Fatalf("Summarize = %v, %v; want nil, nil", result, err)
	}
	if provider.calls != 0 {
		t.Errorf("provider called %d times, want 0", provider.calls)
	}
}
