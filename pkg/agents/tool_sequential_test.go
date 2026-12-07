package agents

import (
	"context"
	"errors"
	"strconv"

	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

type sequentialTool struct {
	*BaseTool
	started chan int
	gates   []chan struct{}
}

func (t *sequentialTool) Execute(ctx context.Context, call *ToolCall) (*ToolCallResponse, error) {
	id := call.RunContext["id"].(int)
	t.started <- id
	select {
	case <-t.gates[id]:
		return ToolCallResult(call, call.CallID), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestExecutorRunsUnannotatedToolsSequentially(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tool := &sequentialTool{BaseTool: &BaseTool{}, started: make(chan int, 6), gates: make([]chan struct{}, 6)}
	calls := make([]ExecutableToolCall, 6)
	for i := range calls {
		tool.gates[i] = make(chan struct{})
		calls[i] = ExecutableToolCall{Tool: tool, ToolName: "test", ToolCall: &ToolCall{
			FunctionCallMessage: &responses.FunctionCallMessage{Name: "test", CallID: string(rune('a' + i))},
			RunContext:          map[string]any{"id": i},
		}}
	}
	done := make(chan []ToolExecutionResult, 1)
	go func() { done <- (&DefaultToolExecutor{}).ExecuteAll(ctx, calls) }()
	next := func() int {
		t.Helper()
		select {
		case id := <-tool.started:
			return id
		case <-ctx.Done():
			t.Fatal("executor did not start expected call")
			return -1
		}
	}
	for id := range calls {
		if got := next(); got != id {
			t.Fatalf("call %d overtaken by %d", id, got)
		}
		select {
		case got := <-tool.started:
			t.Fatalf("call %d overlapped call %d", got, id)
		default:
		}
		close(tool.gates[id])
	}
	select {
	case results := <-done:
		for i, result := range results {
			if result.Err != nil {
				t.Fatal(result.Err)
			}
			if result.Response.CallID != calls[i].ToolCall.CallID {
				t.Fatal("results reordered")
			}
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

type sequentialFailureTool struct {
	*BaseTool
	calls   int
	failure error
}

func (t *sequentialFailureTool) Execute(_ context.Context, call *ToolCall) (*ToolCallResponse, error) {
	t.calls++
	if t.calls == 1 {
		return nil, t.failure
	}
	return ToolCallResult(call, "ok"), nil
}
func TestSequentialExecutorStopsAfterCancellation(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		failure := errors.New("command failed")
		if cancelled {
			failure = ErrToolCancelled
		}
		tool := &sequentialFailureTool{BaseTool: &BaseTool{}, failure: failure}
		calls := make([]ExecutableToolCall, 3)
		for i := range calls {
			calls[i] = ExecutableToolCall{Tool: tool, ToolCall: &ToolCall{FunctionCallMessage: &responses.FunctionCallMessage{Name: "test"}}}
		}
		results := (&DefaultToolExecutor{}).ExecuteAll(context.Background(), calls)
		if !errors.Is(results[0].Err, failure) {
			t.Fatal("first error lost")
		}
		if cancelled {
			if tool.calls != 1 {
				t.Fatal("started another call after cancellation")
			}
			for _, result := range results {
				if !result.Cancelled {
					t.Fatal("remaining call not marked cancelled")
				}
			}
		} else if tool.calls != 3 {
			t.Fatal("ordinary tool error prevented later calls")
		}
	}
}

// Writes are barriers even when declared non-destructive; contradictory hints
// also stay sequential. No read may move ahead of an earlier write.
func TestExecutorSchedulesReadsAroundWriteBarriers(t *testing.T) {
	read := &ToolAnnotations{ReadOnlyHint: utils.Ptr(true)}
	annotations := []*ToolAnnotations{
		read, read,
		{ReadOnlyHint: utils.Ptr(false), DestructiveHint: utils.Ptr(false)},
		read, read,
		{DestructiveHint: utils.Ptr(true)},
		nil,
		{ReadOnlyHint: utils.Ptr(true), DestructiveHint: utils.Ptr(true)},
		read,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := make(chan int, len(annotations))
	gates := make([]chan struct{}, len(annotations))
	calls := make([]ExecutableToolCall, len(annotations))
	for i, annotation := range annotations {
		gates[i] = make(chan struct{})
		tool := &sequentialTool{BaseTool: &BaseTool{Annotations: annotation}, started: started, gates: gates}
		calls[i] = ExecutableToolCall{Tool: tool, ToolCall: &ToolCall{FunctionCallMessage: &responses.FunctionCallMessage{Name: "test", CallID: strconv.Itoa(i)}, RunContext: map[string]any{"id": i}}}
	}
	done := make(chan []ToolExecutionResult, 1)
	go func() { done <- (&DefaultToolExecutor{}).ExecuteAll(ctx, calls) }()
	for _, batch := range [][]int{{0, 1}, {2}, {3, 4}, {5}, {6}, {7}, {8}} {
		wanted := map[int]bool{}
		for _, id := range batch {
			wanted[id] = true
		}
		for range batch {
			select {
			case id := <-started:
				if !wanted[id] {
					t.Fatalf("call %d crossed a write barrier; expected %v", id, batch)
				}
				delete(wanted, id)
			case <-ctx.Done():
				t.Fatalf("calls %v did not start concurrently", batch)
			}
		}
		select {
		case id := <-started:
			t.Fatalf("call %d overlapped batch %v", id, batch)
		default:
		}
		for _, id := range batch {
			close(gates[id])
		}
	}
	for i, result := range <-done {
		if result.Err != nil || result.Response.CallID != strconv.Itoa(i) {
			t.Fatalf("wrong result at %d: %+v", i, result)
		}
	}
}

func TestReadBatchesIsolateSnapshotsAndMergeStateInOrder(t *testing.T) {
	calls := make([]ExecutableToolCall, 5)
	for i, readOnly := range []bool{false, true, true, false, true} {
		calls[i] = ExecutableToolCall{Index: i, Tool: &sequentialTool{BaseTool: &BaseTool{Annotations: &ToolAnnotations{ReadOnlyHint: utils.Ptr(readOnly)}}}, ToolCall: &ToolCall{State: map[string]string{"initial": "kept"}}}
	}
	wantState := []string{"", "0", "0", "2", "3"}
	results := ExecuteToolBatches(calls, func(ex ExecutableToolCall) func() ToolExecutionResult {
		if ex.ToolCall.State["resource"] != wantState[ex.Index] || ex.ToolCall.State["initial"] != "kept" || ex.ToolCall.State["unreturned"] != "" {
			t.Fatalf("call %d received incorrect state: %v", ex.Index, ex.ToolCall.State)
		}
		ex.ToolCall.State["unreturned"] = "ignored"
		return func() ToolExecutionResult {
			return ToolExecutionResult{Response: &ToolCallResponse{StateUpdates: map[string]string{"resource": strconv.Itoa(ex.Index)}}}
		}
	})
	if len(results) != len(calls) {
		t.Fatal("missing results")
	}
	for _, call := range calls {
		if len(call.ToolCall.State) != 1 {
			t.Fatal("caller state mutated")
		}
	}
}

func TestCancelledReadBatchDoesNotStartFollowingWrite(t *testing.T) {
	calls := make([]ExecutableToolCall, 3)
	for i := range calls {
		calls[i] = ExecutableToolCall{Index: i, Tool: &sequentialTool{BaseTool: &BaseTool{Annotations: &ToolAnnotations{ReadOnlyHint: utils.Ptr(i < 2)}}}}
	}
	started, awaited := 0, 0
	results := ExecuteToolBatches(calls, func(ex ExecutableToolCall) func() ToolExecutionResult {
		started++
		return func() ToolExecutionResult {
			awaited++
			if ex.Index == 0 {
				return ToolExecutionResult{Err: ErrToolCancelled, Cancelled: true}
			}
			return ToolExecutionResult{Response: &ToolCallResponse{}}
		}
	})
	if started != 2 || awaited != 2 || !results[0].Cancelled || results[1].Cancelled || !results[2].Cancelled {
		t.Fatalf("incorrect cancellation: started %d, awaited %d, results %+v", started, awaited, results)
	}
}
