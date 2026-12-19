package history

import "github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"

// EstimateTokens approximates how much context a bundle occupies once sent.
func EstimateTokens(m Message) int {
	return estimateBundleTokens(m)
}

// TailCut returns where to cut msgs so that msgs[cut:] keeps about keepTokens
// of the most recent history, never earlier than minCut. The cut never parts a
// tool call from its output and always leaves at least one bundle. Zero means
// there is no such cut.
func TailCut(msgs []Message, keepTokens, minCut int) int {
	n := len(msgs)
	if n < 2 {
		return 0
	}
	clean := cleanCuts(msgs)

	// target is the earliest index whose suffix fits the budget; the newest
	// bundle is kept even when it alone does not.
	target, kept := n-1, 0
	for i := n - 1; i >= 0; i-- {
		kept += estimateBundleTokens(msgs[i])
		if kept > keepTokens {
			break
		}
		target = i
	}
	target = max(target, minCut)
	if target == 0 {
		return 0
	}

	// Prefer the earliest clean cut that fits; else keep more than the budget.
	for c := target; c < n; c++ {
		if clean[c] {
			return c
		}
	}
	for c := min(target, n-1); c >= 1; c-- {
		if clean[c] {
			return c
		}
	}
	return 0
}

// cleanCuts marks each index i where msgs[:i] holds every tool call whose
// output it holds and every output of every call it holds.
func cleanCuts(msgs []Message) []bool {
	clean := make([]bool, len(msgs))
	open := map[string]struct{}{}
	for i, m := range msgs {
		for _, item := range m.Messages {
			switch {
			case item.OfFunctionCall != nil:
				open[item.OfFunctionCall.CallID] = struct{}{}
			case item.OfFunctionCallOutput != nil:
				delete(open, item.OfFunctionCallOutput.CallID)
			}
		}
		if i+1 < len(msgs) {
			clean[i+1] = len(open) == 0
		}
	}
	return clean
}

// applyCompaction swaps everything through the compaction's boundary for its
// summary. It reports false when the boundary is not in msgs.
func applyCompaction(msgs []Message, c *agentstate.Compaction) ([]Message, bool) {
	if c == nil {
		return msgs, true
	}
	for i, m := range msgs {
		if m.ID != c.ThroughMessageID {
			continue
		}
		out := make([]Message, 0, len(msgs)-i)
		if c.Summary != nil {
			out = append(out, *c.Summary)
		}
		return append(out, msgs[i+1:]...), true
	}
	return msgs, false
}
