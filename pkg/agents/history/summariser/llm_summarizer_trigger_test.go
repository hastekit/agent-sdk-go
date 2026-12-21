package summariser

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/agents/prompts"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// makeRunMessages returns one small message per run.
func makeRunMessages(n int) (map[string]string, []messages.Message) {
	ids := map[string]string{}
	msgs := make([]messages.Message, n)
	for i := range msgs {
		msgs[i] = messages.Message{ID: fmt.Sprintf("m%d", i)}
		ids[msgs[i].ID] = string(rune('a' + i))
	}
	return ids, msgs
}

func textBundle(id, text string) messages.Message {
	return messages.Message{ID: id, Messages: []responses.InputMessageUnion{{OfInputMessage: &responses.InputMessage{
		Role:    constants.RoleUser,
		Content: responses.InputContent{{OfInputText: &responses.InputTextContent{Text: text}}},
	}}}}
}

func callBundle(id, callID string) messages.Message {
	return messages.Message{ID: id, Messages: []responses.InputMessageUnion{{OfFunctionCall: &responses.FunctionCallMessage{
		CallID: callID, Name: "planner__get_schedule", Arguments: "{}",
	}}}}
}

func outputBundle(id, callID, out string) messages.Message {
	return messages.Message{ID: id, Messages: []responses.InputMessageUnion{{OfFunctionCallOutput: &responses.FunctionCallOutputMessage{
		CallID: callID, Output: responses.FunctionCallOutputContentUnion{OfString: &out},
	}}}}
}

// longRun is one run: a user turn, then calls whose outputs are each about
// 1000 tokens.
func longRun(runID string, calls int) (map[string]string, []messages.Message) {
	ids := map[string]string{}
	msgs := []messages.Message{textBundle("u", "fill the gaps on channel 7")}
	big := strings.Repeat("x", 4000)
	for i := range calls {
		callID := fmt.Sprintf("c%d", i)
		msgs = append(msgs, callBundle("call-"+callID, callID), outputBundle("out-"+callID, callID, big))
	}
	for _, m := range msgs {
		ids[m.ID] = runID
	}
	return ids, msgs
}

// TestShouldSummarizeUsesCurrentContextSize verifies the trigger keys off the
// token count it is given rather than firing unconditionally.
func TestShouldSummarizeUsesCurrentContextSize(t *testing.T) {
	s := NewLLMHistorySummarizer(&LLMHistorySummarizerOptions{
		TokenThreshold:  1000,
		KeepRecentCount: 5,
		Instruction:     prompts.New("Summarize"),
	})
	ids, msgs := makeRunMessages(10)

	for _, tt := range []struct {
		name          string
		contextTokens int
		want          bool
	}{
		{"no context yet", 0, false},
		{"below threshold", 500, false},
		{"at threshold", 1000, true},
		{"above threshold", 5000, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, _ := s.ShouldSummarize(context.Background(), ids, msgs, tt.contextTokens)
			if got != tt.want {
				t.Fatalf("ShouldSummarize = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestShouldSummarizeNotEnoughRuns: small runs inside the keep window are left
// alone even over the threshold.
func TestShouldSummarizeNotEnoughRuns(t *testing.T) {
	s := NewLLMHistorySummarizer(&LLMHistorySummarizerOptions{
		TokenThreshold:  1000,
		KeepRecentCount: 5,
		Instruction:     prompts.New("Summarize"),
	})
	ids, msgs := makeRunMessages(5)
	if got, _ := s.ShouldSummarize(context.Background(), ids, msgs, 5000); got {
		t.Fatal("summarized with only keepRecentCount small runs")
	}
}

// TestSingleLongRunIsCut is the in-run case: one run, well inside the run
// window, whose tool results outgrow the token tail.
func TestSingleLongRunIsCut(t *testing.T) {
	s := NewLLMHistorySummarizer(&LLMHistorySummarizerOptions{
		TokenThreshold:   20000,
		KeepRecentTokens: 3000,
		Instruction:      prompts.New("Summarize"),
	})
	ids, msgs := longRun("r1", 20)

	ok, _ := s.ShouldSummarize(context.Background(), ids, msgs, 25000)
	if !ok {
		t.Fatal("a single long run over the threshold was not summarized")
	}
	cut := s.cut(ids, msgs, s.keepRecentTokens, true)
	if cut <= 0 || cut >= len(msgs) {
		t.Fatalf("cut = %d, want inside the run", cut)
	}
	if !strings.HasPrefix(msgs[cut].ID, "call-") {
		t.Fatalf("kept tail starts at %s, want a tool call (never its output alone)", msgs[cut].ID)
	}
	kept := 0
	for _, m := range msgs[cut:] {
		kept += history.EstimateTokens(m)
	}
	if kept > 3000 {
		t.Fatalf("kept %d tokens, want at most 3000", kept)
	}
}

// TestForcedCutKeepsLess: an overflow keeps a fraction of the usual tail.
func TestForcedCutKeepsLess(t *testing.T) {
	s := NewLLMHistorySummarizer(&LLMHistorySummarizerOptions{
		TokenThreshold:   20000,
		KeepRecentTokens: 8000,
		Instruction:      prompts.New("Summarize"),
	})
	ids, msgs := longRun("r1", 20)
	usual := s.cut(ids, msgs, s.keepRecentTokens, true)
	forced := s.cut(ids, msgs, int(float64(s.keepRecentTokens)*0.35), false)
	if forced <= usual {
		t.Fatalf("forced cut %d keeps no less than usual cut %d", forced, usual)
	}
}

// TestOnlyPreviousSummaryIsNotCut: a cut that would summarize nothing but the
// previous summary is no cut.
func TestOnlyPreviousSummaryIsNotCut(t *testing.T) {
	s := NewLLMHistorySummarizer(&LLMHistorySummarizerOptions{
		TokenThreshold:   1000,
		KeepRecentTokens: 1000,
		Instruction:      prompts.New("Summarize"),
	})
	prev := textBundle("sum", history.SummaryMessagePrefix+"earlier work"+summaryMessageTrailer)
	ids, msgs := longRun("r2", 1)
	msgs = append([]messages.Message{prev}, msgs...)
	if got := s.cut(ids, msgs, 100000, false); got != 0 {
		t.Fatalf("cut = %d, want 0 when everything fits", got)
	}
}
