package history

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
)

func toolCall(callID string) Message {
	return messages.New("agent", []responses.InputMessageUnion{{OfFunctionCall: &responses.FunctionCallMessage{
		CallID: callID, Name: "planner__get_schedule", Arguments: "{}",
	}}})
}

func toolOutput(callID, out string) Message {
	return messages.New("agent", []responses.InputMessageUnion{{OfFunctionCallOutput: &responses.FunctionCallOutputMessage{
		CallID: callID, Output: responses.FunctionCallOutputContentUnion{OfString: &out},
	}}})
}

func summaryBundle(text string) *Message {
	return utils.Ptr(messages.New("", []responses.InputMessageUnion{{OfInputMessage: &responses.InputMessage{
		Role:    constants.RoleUser,
		Content: responses.InputContent{{OfInputText: &responses.InputTextContent{Text: SummaryMessagePrefix + text}}},
	}}}))
}

// tailSummarizer summarizes everything but the last keep messages, once.
type tailSummarizer struct {
	keep   int
	forced []float64
	done   bool
}

func (s *tailSummarizer) ShouldSummarize(context.Context, map[string]string, []Message, int) (bool, error) {
	return !s.done, nil
}

func (s *tailSummarizer) Summarize(_ context.Context, _ principal.Principal, _ map[string]string, msgs []Message, _ int) (*SummaryResult, error) {
	s.done = true
	return &SummaryResult{SummaryID: "sum", Summary: summaryBundle("earlier tool calls"), MessagesToKeep: msgs[len(msgs)-s.keep:]}, nil
}

func (s *tailSummarizer) SummarizeForced(_ context.Context, _ principal.Principal, _ map[string]string, msgs []Message, keepFraction float64) (*SummaryResult, error) {
	s.forced = append(s.forced, keepFraction)
	return &SummaryResult{SummaryID: "sum", Summary: summaryBundle("forced"), MessagesToKeep: msgs[len(msgs)-s.keep:]}, nil
}

// TestInRunCompaction is the case the run-based summarizer missed: one run
// whose own tool calls fill the window. The model is sent the summary and the
// tail; history keeps everything; the next turn, reloaded from disk, starts
// from the same compacted view.
func TestInRunCompaction(t *testing.T) {
	ctx := context.Background()
	p, err := NewFileConversationPersistence(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sum := &tailSummarizer{keep: 2}
	cm := NewConversationManager(p, WithSummarizer(sum))

	run, err := NewRun(ctx, cm, principal.Principal{Namespace: "ns"}, "thread-1", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []Message{userTurn("fill the gaps"), toolCall("c1"), toolOutput("c1", "big"), toolCall("c2"), toolOutput("c2", "big")} {
		run.AddMessages(ctx, m)
	}
	run.TrackUsage(&responses.Usage{TotalTokens: 150000})

	out, err := run.GetMessages(ctx, "agent", principal.Principal{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 || out[1].OfFunctionCall == nil || out[1].OfFunctionCall.CallID != "c2" {
		t.Fatalf("sent %d items, want the summary then call c2 and its output", len(out))
	}
	if run.RunState.Compaction == nil {
		t.Fatal("no compaction recorded")
	}
	if run.RunState.ContextTokens != 0 || run.RunState.PendingContextTokens == 0 {
		t.Fatalf("context tokens = %d measured + %d pending, want the stale measurement replaced by an estimate",
			run.RunState.ContextTokens, run.RunState.PendingContextTokens)
	}

	run.RunState.TransitionToComplete()
	if err := run.SaveMessages(ctx); err != nil {
		t.Fatal(err)
	}
	loaded, err := p.LoadMessages(ctx, principal.Principal{Namespace: "ns"}, "thread-1", "")
	if err != nil {
		t.Fatal(err)
	}
	saved := 0
	for _, row := range loaded {
		saved += len(row.Messages)
	}
	if saved != 5 {
		t.Fatalf("persisted %d bundles, want all 5: compaction must not rewrite history", saved)
	}

	// Next turn, from a fresh manager over the same files.
	p2, err := NewFileConversationPersistence(p.dir)
	if err != nil {
		t.Fatal(err)
	}
	next, err := NewRun(ctx, NewConversationManager(p2), principal.Principal{Namespace: "ns"}, "thread-1", "")
	if err != nil {
		t.Fatal(err)
	}
	next.AddMessages(ctx, userTurn("and channel 8?"))
	out, err = next.GetMessages(ctx, "agent", principal.Principal{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 4 || !IsSummaryMessage(Message{Messages: out[:1]}) {
		t.Fatalf("next turn sent %d items, want summary, call c2, its output and the new turn", len(out))
	}
}

// TestCompactUsesForcedSummarizer: the overflow path asks for a smaller tail.
func TestCompactUsesForcedSummarizer(t *testing.T) {
	ctx := context.Background()
	sum := &tailSummarizer{keep: 1, done: true}
	run, err := NewRun(ctx, NewConversationManager(NewInMemoryConversationPersistence(), WithSummarizer(sum)), principal.Principal{Namespace: "ns"}, "thread-1", "")
	if err != nil {
		t.Fatal(err)
	}
	run.AddMessages(ctx, userTurn("one"))
	run.AddMessages(ctx, userTurn("two"))

	compacted, err := run.Compact(ctx, principal.Principal{}, nil, 0.5)
	if err != nil || !compacted {
		t.Fatalf("Compact = %v, %v; want a cut", compacted, err)
	}
	if len(sum.forced) != 1 || sum.forced[0] != 0.5 {
		t.Fatalf("forced calls = %v, want [0.5]", sum.forced)
	}

	// A summarizer that cannot compact on demand leaves the run as it is.
	plain, err := NewRun(ctx, NewConversationManager(NewInMemoryConversationPersistence(), WithSummarizer(&capturingSummarizer{})), principal.Principal{Namespace: "ns"}, "thread-2", "")
	if err != nil {
		t.Fatal(err)
	}
	if compacted, err := plain.Compact(ctx, principal.Principal{}, nil, 0.5); err != nil || compacted {
		t.Fatalf("Compact without a forced summarizer = %v, %v; want no cut", compacted, err)
	}
}

// TestTailCutKeepsCallsWithOutputs: parallel calls in one reply and their
// outputs are never split.
func TestTailCutKeepsCallsWithOutputs(t *testing.T) {
	reply := messages.New("agent", []responses.InputMessageUnion{
		{OfFunctionCall: &responses.FunctionCallMessage{CallID: "a", Name: "t", Arguments: "{}"}},
		{OfFunctionCall: &responses.FunctionCallMessage{CallID: "b", Name: "t", Arguments: "{}"}},
	})
	msgs := []Message{userTurn("go"), reply, toolOutput("a", "x"), toolOutput("b", "y"), assistantTurn("done")}

	if got := TailCut(msgs, 0, 0); got != 4 {
		t.Fatalf("TailCut with no budget = %d, want 4 (only the final answer)", got)
	}
	if got := TailCut(msgs, 0, 2); got != 4 {
		t.Fatalf("TailCut from 2 = %d, want 4 (2 and 3 split calls from outputs)", got)
	}
	if got := TailCut(msgs, 1_000_000, 0); got != 0 {
		t.Fatalf("TailCut with room for everything = %d, want 0", got)
	}
}
