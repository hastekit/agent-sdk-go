package agents

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
)

func readOnlyBase() *BaseTool {
	return &BaseTool{Annotations: &ToolAnnotations{ReadOnlyHint: utils.Ptr(true)}}
}

type batchStubTool struct{ *BaseTool }

func (batchStubTool) Execute(_ context.Context, call *ToolCall) (*ToolCallResponse, error) {
	return ToolCallResult(call, "ok"), nil
}

func stub(base *BaseTool) Tool { return batchStubTool{base} }

type wrapperTool struct {
	*BaseTool
	inner Tool
}

func (w *wrapperTool) Execute(ctx context.Context, call *ToolCall) (*ToolCallResponse, error) {
	return w.inner.Execute(ctx, call)
}
func (w *wrapperTool) Unwrap() Tool { return w.inner }

func TestRunsInParallel(t *testing.T) {
	async := &AsyncAgentTool{AgentTool: &AgentTool{BaseTool: &BaseTool{}}}
	for name, tc := range map[string]struct {
		tool Tool
		want bool
	}{
		"nil":                    {nil, false},
		"unannotated":            {stub(&BaseTool{}), false},
		"read-only":              {stub(readOnlyBase()), true},
		"read-only false":        {stub(&BaseTool{Annotations: &ToolAnnotations{ReadOnlyHint: utils.Ptr(false)}}), false},
		"waited-on sub-agent":    {&AgentTool{BaseTool: &BaseTool{}}, false},
		"async sub-agent":        {async, true},
		"wrapped async":          {&wrapperTool{BaseTool: &BaseTool{}, inner: async}, true},
		"wrapped write":          {&wrapperTool{BaseTool: &BaseTool{}, inner: stub(&BaseTool{})}, false},
		"wrapper read-only desc": {&wrapperTool{BaseTool: readOnlyBase(), inner: stub(&BaseTool{})}, true},
	} {
		if got := RunsInParallel(tc.tool); got != tc.want {
			t.Errorf("%s: RunsInParallel = %v, want %v", name, got, tc.want)
		}
	}
}

func batchCall(tool Tool, i int) ExecutableToolCall {
	return ExecutableToolCall{Index: i, Tool: tool, ToolName: "test", ToolCall: &ToolCall{
		FunctionCallMessage: &responses.FunctionCallMessage{Name: "test", CallID: fmt.Sprint(i)},
		ForwardedProps:      map[string]any{"id": i},
	}}
}

func TestRunToolCallBatchesSplitsAtWrites(t *testing.T) {
	read, write := stub(readOnlyBase()), stub(&BaseTool{})
	calls := []ExecutableToolCall{batchCall(read, 0), batchCall(read, 1), batchCall(write, 2), batchCall(read, 3), batchCall(read, 4), batchCall(write, 5), batchCall(write, 6)}
	var batches [][]int
	var states []map[string]string
	var apps []map[string]any
	results := RunToolCallBatches(calls, func(batch []ExecutableToolCall) []ToolExecutionResult {
		ids := []int{}
		out := make([]ToolExecutionResult, len(batch))
		for i, ex := range batch {
			id := ex.ToolCall.ForwardedProps["id"].(int)
			ids = append(ids, id)
			var toolState map[string]string
			if ex.ToolCall.RunState != nil {
				toolState = ex.ToolCall.RunState.ToolState
			}
			states = append(states, toolState)
			apps = append(apps, ex.ToolCall.AppState)
			resp := ToolCallResult(ex.ToolCall, "ok")
			resp.ToolStateUpdates = map[string]string{"last": fmt.Sprint(id), fmt.Sprint(id): "done"}
			resp.AppStateUpdates = map[string]any{"seen": id}
			out[i] = ToolExecutionResult{Response: resp}
		}
		batches = append(batches, ids)
		return out
	})

	want := [][]int{{0, 1}, {2}, {3, 4}, {5}, {6}}
	if !slices.EqualFunc(batches, want, slices.Equal) {
		t.Fatalf("batches = %v, want %v", batches, want)
	}
	if len(results) != len(calls) {
		t.Fatalf("got %d results for %d calls", len(results), len(calls))
	}
	// Calls in one batch share a snapshot; a later batch sees every earlier update, applied in call order.
	if states[1]["0"] != "" {
		t.Fatal("call 1 saw the update of call 0 from its own batch")
	}
	if states[2]["0"] != "done" || states[2]["1"] != "done" || states[2]["last"] != "1" {
		t.Fatalf("call 2 state = %v", states[2])
	}
	if apps[1]["seen"] != nil || apps[2]["seen"] != 1 {
		t.Fatalf("app state seen by calls 1 and 2 = %v, %v", apps[1], apps[2])
	}
	for _, call := range calls {
		if call.ToolCall.RunState != nil || call.ToolCall.AppState != nil {
			t.Fatal("caller snapshot mutated")
		}
	}
}

func TestRunToolCallBatchesCancelsLaterBatches(t *testing.T) {
	read := stub(readOnlyBase())
	calls := []ExecutableToolCall{batchCall(read, 0), batchCall(read, 1), batchCall(stub(&BaseTool{}), 2), batchCall(read, 3)}
	ran := 0
	results := RunToolCallBatches(calls, func(batch []ExecutableToolCall) []ToolExecutionResult {
		ran += len(batch)
		out := make([]ToolExecutionResult, len(batch))
		for i, ex := range batch {
			out[i] = ToolExecutionResult{Response: ToolCallResult(ex.ToolCall, "ok")}
		}
		out[0] = ToolExecutionResult{Err: ErrToolCancelled, Cancelled: true}
		return out
	})
	if ran != 2 {
		t.Fatalf("ran %d calls after a cancelled batch, want only the batch's 2", ran)
	}
	if results[1].Cancelled || results[1].Response == nil {
		t.Fatal("a finished call in the cancelled batch lost its result")
	}
	for _, r := range results[2:] {
		if !r.Cancelled {
			t.Fatal("later call not reported cancelled")
		}
	}
}

// overlapLog records when calls start and end. A call with a partner waits
// for the partner to start, so it fails unless both run at once.
type overlapLog struct {
	mu      sync.Mutex
	events  []string
	started map[int]chan struct{}
	partner map[int]int
}

func (l *overlapLog) record(event string, id int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, fmt.Sprintf("%s:%d", event, id))
}

type overlapTool struct {
	*BaseTool
	log *overlapLog
}

func (t *overlapTool) Execute(_ context.Context, call *ToolCall) (*ToolCallResponse, error) {
	id := call.ForwardedProps["id"].(int)
	t.log.record("start", id)
	defer t.log.record("end", id)
	close(t.log.started[id])
	if p, ok := t.log.partner[id]; ok {
		select {
		case <-t.log.started[p]:
		case <-time.After(2 * time.Second):
			return nil, fmt.Errorf("call %d never overlapped call %d", id, p)
		}
	}
	return ToolCallResult(call, "ok"), nil
}

func TestDefaultExecutorRunsReadOnlyBatchesInParallel(t *testing.T) {
	log := &overlapLog{started: map[int]chan struct{}{}, partner: map[int]int{0: 1, 1: 0, 3: 4, 4: 3}}
	read, write := &overlapTool{BaseTool: readOnlyBase(), log: log}, &overlapTool{BaseTool: &BaseTool{}, log: log}
	tools := []Tool{read, read, write, read, read}
	calls := make([]ExecutableToolCall, len(tools))
	for i, tool := range tools {
		log.started[i] = make(chan struct{})
		calls[i] = batchCall(tool, i)
	}

	results := (&DefaultToolExecutor{}).ExecuteAll(context.Background(), calls)
	for i, r := range results {
		if r.Err != nil {
			t.Fatal(r.Err)
		}
		if r.Response.CallID != fmt.Sprint(i) {
			t.Fatal("results reordered")
		}
	}

	// The write runs alone: after both reads before it end, before either read after it starts.
	at := func(event string) int { return slices.Index(log.events, event) }
	if at("start:2") != 4 || at("end:2") != 5 {
		t.Fatalf("write did not run alone between the read batches: %v", log.events)
	}
}

func TestDefaultExecutorRunsUnannotatedToolsOneAtATime(t *testing.T) {
	log := &overlapLog{started: map[int]chan struct{}{}}
	write := &overlapTool{BaseTool: &BaseTool{}, log: log}
	calls := make([]ExecutableToolCall, 3)
	for i := range calls {
		log.started[i] = make(chan struct{})
		calls[i] = batchCall(write, i)
	}
	(&DefaultToolExecutor{}).ExecuteAll(context.Background(), calls)
	want := []string{"start:0", "end:0", "start:1", "end:1", "start:2", "end:2"}
	if !slices.Equal(log.events, want) {
		t.Fatalf("events = %v, want %v", log.events, want)
	}
}
