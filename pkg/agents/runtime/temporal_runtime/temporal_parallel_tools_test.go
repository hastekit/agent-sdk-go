package temporal_runtime_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/runtime/temporal_runtime"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

type parallelTestTool struct{ *agents.BaseTool }

func (parallelTestTool) Execute(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
	return agents.ToolCallResult(call, "ok"), nil
}

// activityLog records when tool activities start and end. With partners set,
// a call waits for its partner to start, so it fails unless both overlap.
type activityLog struct {
	mu      sync.Mutex
	events  []string
	started map[string]chan struct{}
	partner map[string]string
}

func (l *activityLog) record(event, id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event+":"+id)
}

func (l *activityLog) activity(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
	l.record("start", call.CallID)
	defer l.record("end", call.CallID)
	close(l.started[call.CallID])
	if p, ok := l.partner[call.CallID]; ok {
		select {
		case <-l.started[p]:
		case <-time.After(2 * time.Second):
			return nil, fmt.Errorf("call %s never overlapped call %s", call.CallID, p)
		}
	}
	return agents.ToolCallResult(call, "ok"), nil
}

func parallelToolsWorkflow(ctx workflow.Context) ([]string, error) {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: testActivityTimeout})
	readOnly := &agents.ToolAnnotations{ReadOnlyHint: utils.Ptr(true)}
	kinds := []*agents.ToolAnnotations{readOnly, readOnly, nil, readOnly, readOnly}
	calls := make([]agents.ExecutableToolCall, len(kinds))
	for i, annotations := range kinds {
		tool := parallelTestTool{&agents.BaseTool{Annotations: annotations}}
		calls[i] = agents.ExecutableToolCall{
			Index: i, ToolName: "test",
			Tool: temporal_runtime.NewTemporalToolProxy(ctx, "parallel", tool),
			ToolCall: &agents.ToolCall{FunctionCallMessage: &responses.FunctionCallMessage{
				ID: fmt.Sprint("fc_", i), CallID: fmt.Sprint(i), Name: "test",
			}},
		}
	}
	var ids []string
	for _, result := range temporal_runtime.NewTemporalToolExecutor(ctx).ExecuteAll(context.Background(), calls) {
		if result.Err != nil {
			return nil, result.Err
		}
		ids = append(ids, result.Response.CallID)
	}
	return ids, nil
}

func newActivityLog(partner map[string]string) *activityLog {
	log := &activityLog{started: map[string]chan struct{}{}, partner: partner}
	for i := range 5 {
		log.started[fmt.Sprint(i)] = make(chan struct{})
	}
	return log
}

func runParallelToolsWorkflow(t *testing.T, log *activityLog, version workflow.Version) []string {
	t.Helper()
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(parallelToolsWorkflow)
	env.RegisterActivityWithOptions(log.activity, activityNamed("parallel_ExecuteToolActivity"))
	if version != 0 {
		env.OnGetVersion(temporal_runtime.ParallelToolCallsChange, workflow.DefaultVersion, 1).Return(version)
	}
	env.ExecuteWorkflow(parallelToolsWorkflow)
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var ids []string
	require.NoError(t, env.GetWorkflowResult(&ids))
	return ids
}

func TestTemporalExecutorStartsReadOnlyBatchesTogether(t *testing.T) {
	log := newActivityLog(map[string]string{"0": "1", "1": "0", "3": "4", "4": "3"})
	ids := runParallelToolsWorkflow(t, log, 0)
	require.Equal(t, []string{"0", "1", "2", "3", "4"}, ids)

	at := func(event string) int { return slices.Index(log.events, event) }
	require.Equal(t, 4, at("start:2"), "the write starts after both reads before it end: %v", log.events)
	require.Equal(t, 5, at("end:2"), "the write ends before the reads after it start: %v", log.events)
}

func TestTemporalExecutorReplaysOldRunsOneAtATime(t *testing.T) {
	log := newActivityLog(nil)
	runParallelToolsWorkflow(t, log, workflow.DefaultVersion)
	var want []string
	for i := range 5 {
		want = append(want, fmt.Sprint("start:", i), fmt.Sprint("end:", i))
	}
	require.Equal(t, want, log.events)
}
