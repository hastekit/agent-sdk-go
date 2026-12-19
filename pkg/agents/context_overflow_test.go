package agents_test

import (
	"context"
	"sync"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/stretchr/testify/require"
)

// overflowingLLM refuses its first refusals calls as too long, then answers.
type overflowingLLM struct {
	mu        sync.Mutex
	refusals  int
	calls     int
	lastInput int
}

func (l *overflowingLLM) NewStreamingResponses(_ context.Context, _ *agents.ModelCall, in *responses.Request, _ func(*responses.ResponseChunk)) (*responses.Response, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	l.lastInput = len(in.Input.OfInputMessageList)
	if l.calls <= l.refusals {
		return nil, &llm.APIError{StatusCode: 400, Message: "prompt is too long: 210000 tokens > 200000 maximum"}
	}
	return textResponse("done"), nil
}

// forcedOnly compacts only when forced, keeping the newest message.
type forcedOnly struct{ fractions []float64 }

func (f *forcedOnly) ShouldSummarize(context.Context, map[string]string, []history.Message, int) (bool, error) {
	return false, nil
}

func (f *forcedOnly) Summarize(context.Context, principal.Principal, map[string]string, []history.Message, int) (*history.SummaryResult, error) {
	return nil, nil
}

func (f *forcedOnly) SummarizeForced(_ context.Context, _ principal.Principal, _ map[string]string, msgs []history.Message, keep float64) (*history.SummaryResult, error) {
	f.fractions = append(f.fractions, keep)
	if len(msgs) < 2 {
		return nil, nil
	}
	return &history.SummaryResult{MessagesToKeep: msgs[len(msgs)-1:]}, nil
}

func TestContextOverflowCompactsAndRetries(t *testing.T) {
	ctx := t.Context()
	broker := streambroker.NewMemoryStreamBroker()
	summarizer := &forcedOnly{}
	manager := history.NewConversationManager(history.NewInMemoryConversationPersistence())

	// An earlier turn, so the overflowing one has history to cut.
	first := newScriptedAgent("test", &scriptedLLM{script: []*responses.Response{textResponse("hi")}}, manager, broker, nil, nil)
	_, err := first.ExecuteLocal(ctx, &agents.AgentInput{ThreadID: "thread", StreamID: "s1", Message: userMessage("hello")})
	require.NoError(t, err)

	manager.Summarizer = summarizer
	model := &overflowingLLM{refusals: 1}
	a := newScriptedAgent("test", model, manager, broker, nil, nil)
	out, err := a.ExecuteLocal(ctx, &agents.AgentInput{ThreadID: "thread", StreamID: "s2", Message: userMessage("again")})
	require.NoError(t, err)
	require.Equal(t, "completed", string(out.Status))
	require.Equal(t, 2, model.calls, "the refused call is retried once after compacting")
	require.Equal(t, []float64{1}, summarizer.fractions)
	require.Equal(t, 1, model.lastInput, "the retry sends only the kept tail")

	chunks, err := broker.Replay(ctx, "s2")
	require.NoError(t, err)
	var reasons []string
	for _, c := range chunks {
		if c.OfSummarizationCompleted != nil {
			reasons = append(reasons, c.OfSummarizationCompleted.Reason)
		}
	}
	require.Equal(t, []string{"overflow"}, reasons)
}

func TestContextOverflowWithoutForcedSummarizerFails(t *testing.T) {
	ctx := t.Context()
	manager := history.NewConversationManager(history.NewInMemoryConversationPersistence())
	model := &overflowingLLM{refusals: 1}
	a := newScriptedAgent("test", model, manager, streambroker.NewMemoryStreamBroker(), nil, nil)
	_, err := a.ExecuteLocal(ctx, &agents.AgentInput{ThreadID: "thread", StreamID: "s", Message: userMessage("hello")})
	require.True(t, llm.IsContextOverflow(err), "the refusal is returned when nothing can be cut: %v", err)
	require.Equal(t, 1, model.calls)
}
