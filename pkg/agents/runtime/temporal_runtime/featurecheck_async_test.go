//go:build featurecheck

package temporal_runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/prompts"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"
)

// fcCaptureTask runs the parent turn with the task's workflow mocked, and
// returns what the task's workflow was started with.
func fcCaptureTask(t *testing.T, env *testsuite.TestWorkflowEnvironment, agent string) **BackgroundTaskInput {
	var started *BackgroundTaskInput
	env.OnWorkflow(agent+backgroundWorkflowSuffix, mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		started, _ = args.Get(1).(*BackgroundTaskInput)
	})
	return &started
}

// fcRunTaskWorkflow runs the task's workflow for real, with the run it wakes
// mocked, and returns the wake run's input (nil when none was started).
func fcRunTaskWorkflow(t *testing.T, env *testsuite.TestWorkflowEnvironment, agent string, in *BackgroundTaskInput) *agents.AgentInput {
	t.Helper()
	var delivered *agents.AgentInput
	env.OnWorkflow(agent+"_AgentWorkflow", mock.Anything, mock.Anything).Return(&agents.AgentOutput{}, nil).Run(func(args mock.Arguments) {
		delivered, _ = args.Get(1).(*agents.AgentInput)
	})
	env.ExecuteWorkflow(agent+backgroundWorkflowSuffix, in)
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	return delivered
}

// 3. Async sub-agent end to end: the call starts a task workflow, the wait
// runs the child (with principal, props, context), the result wakes the
// parent with principal/props/context, and the wake run reads the answer.
func TestFeatureCheck_AsyncSubAgentWakesParent(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	h := fcHistory()
	inspect := fcNewTool("inspect", nil)
	childLLM := fcNewLLM("child", fcStep{Tool: "inspect"}, fcStep{Text: "child says 42"})
	child := agents.NewAgent(&agents.AgentOptions{Name: "Child", LLM: childLLM, Instruction: prompts.New("child"),
		Tools: []agents.Tool{inspect}, History: fcHistory(), StreamBroker: broker})
	parentLLM := fcNewLLM("parent", fcStep{Tool: "research", Args: `{"message":"q1"}`}, fcStep{Text: "started it"}, fcStep{Text: "the answer is 42"})
	parentOpts := &agents.AgentOptions{Name: "Parent", LLM: parentLLM, Instruction: prompts.New("parent"), History: h,
		Tools: []agents.Tool{agents.NewAsyncAgentTool("research", "researches", child, agents.SubAgentContextModeNone)}}
	agents.NewAgent(parentOpts)

	ctxItems := []agents.ContextItem{{Description: "page", Value: "/docs"}}
	env := fcEnv(t, broker, parentOpts)
	started := fcCaptureTask(t, env, "Parent")
	out, err := fcRun(t, env, "Parent", &agents.AgentInput{ThreadID: "th-async", StreamID: "s-async", Principal: fcWho,
		ForwardedProps: map[string]any{"fp": "x"}, Context: ctxItems, Message: fcUser("go")})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	require.NotNil(t, *started, "the task's workflow was started")
	ref := (*started).Ref
	assert.Equal(t, fcWho, ref.Principal)
	assert.Equal(t, "x", ref.ForwardedProps["fp"])
	assert.Equal(t, ctxItems, ref.Context)
	assert.Equal(t, "acme", ref.Namespace)

	state := fcThreadState(t, h, "acme", "th-async")
	assert.NotEmpty(t, state.RunState.ToolState["sub_agent_thread_id/Child"], "parent records the async child's thread")
	assert.Contains(t, state.RunState.BackgroundTasks, ref.TaskID, "the task is recorded as outstanding")

	delivered := fcRunTaskWorkflow(t, fcEnv(t, broker, parentOpts), "Parent", *started)
	require.Len(t, inspect.Calls(), 1, "the wait ran the child")
	call := inspect.Calls()[0]
	assert.Equal(t, fcWho, call.Principal, "the async child acts for the principal")
	assert.Equal(t, ctxItems, call.Context, "the async child gets the turn context")
	for _, s := range childLLM.Seen() {
		assert.Equal(t, fcWho, s.Principal)
	}

	require.NotNil(t, delivered, "the idle parent thread is woken")
	assert.Equal(t, fcWho, delivered.Principal)
	assert.Equal(t, "x", delivered.ForwardedProps["fp"])
	assert.Equal(t, ctxItems, delivered.Context)
	assert.Equal(t, ref.TaskID, delivered.Message.BackgroundTaskID)

	out, err = fcRun(t, fcEnv(t, broker, parentOpts), "Parent", delivered)
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	seen := parentLLM.Seen()
	require.Len(t, seen, 3)
	assert.Contains(t, seen[2].joined(), "child says 42")
	assert.Equal(t, fcWho, seen[2].Principal)
	assert.Equal(t, 1, strings.Count(seen[2].joined(), "<context>"), "the wake notice does not get the context block again")
	state = fcThreadState(t, h, "acme", "th-async")
	assert.NotContains(t, state.RunState.BackgroundTasks, ref.TaskID, "the delivered task is no longer outstanding")
}

// 3b (minimal failing). The async child's run should carry the request's
// ForwardedProps, as the sync child's does: BackgroundTaskRef carries them, but
// AsyncAgentTool.AwaitTask does not pass them on.
func TestFeatureCheck_AsyncSubAgentGetsForwardedProps(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	inspect := fcNewTool("inspect", nil)
	child := agents.NewAgent(&agents.AgentOptions{Name: "Child", LLM: fcNewLLM("child", fcStep{Tool: "inspect"}, fcStep{Text: "ok"}),
		Instruction: prompts.New("child"), Tools: []agents.Tool{inspect}, History: fcHistory(), StreamBroker: broker})
	asyncTool := agents.NewAsyncAgentTool("research", "researches", child, agents.SubAgentContextModeIsolated)
	call := &agents.ToolCall{FunctionCallMessage: &responses.FunctionCallMessage{ID: "c1", CallID: "c1", Name: "research", Arguments: `{"message":"q"}`},
		AgentName: "Parent", Namespace: "acme", ThreadID: "th-fp", Principal: fcWho, ForwardedProps: map[string]any{"fp": "x"}}
	resp, err := asyncTool.Execute(context.Background(), call)
	require.NoError(t, err)
	ref := agents.BackgroundTaskRef{TaskID: resp.TaskID, CallID: "c1", ToolName: "research", AgentName: "Parent", Namespace: "acme",
		ThreadID: "th-fp", Principal: fcWho, ForwardedProps: map[string]any{"fp": "x"}, Payload: resp.TaskPayload}
	_, err = NewTemporalBackgroundTask(asyncTool, broker).AwaitTask(context.Background(), ref)
	require.NoError(t, err)
	require.Len(t, inspect.Calls(), 1)
	assert.Equal(t, fcWho, inspect.Calls()[0].Principal)
	assert.Equal(t, "x", inspect.Calls()[0].ForwardedProps["fp"], "the async child gets the request's forwarded props")
}

// fcBgTool starts a task and, when waited on, reports progress and answers.
type fcBgTool struct {
	*fcTool
	mu   sync.Mutex
	refs []agents.BackgroundTaskRef
}

func (b *fcBgTool) AwaitTask(ctx context.Context, ref agents.BackgroundTaskRef, progress agents.ProgressReporter) (agents.BackgroundResult, error) {
	b.mu.Lock()
	b.refs = append(b.refs, ref)
	b.mu.Unlock()
	progress.Report(ctx, agents.ToolProgress{Progress: 1, Total: 2, Message: "halfway"})
	progress.Report(ctx, agents.ToolProgress{Progress: 2, Total: 2, Message: "all done"})
	return agents.BackgroundResult{Output: agents.BackgroundText("indexed 42 docs")}, nil
}

func fcNewBgTool() *fcBgTool {
	return &fcBgTool{fcTool: fcNewTool("index", func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		r := fcText(call, "indexing started")
		r.TaskID = "task-" + call.CallID
		r.TaskPayload = json.RawMessage(`{"what":"docs"}`)
		return r, nil
	})}
}

// 4. A background tool's progress goes to the task stream, and its completion
// wakes the run, which reads the result.
func TestFeatureCheck_BackgroundToolProgressAndWake(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	bg := fcNewBgTool()
	parentLLM := fcNewLLM("parent", fcStep{Tool: "index"}, fcStep{Text: "indexing"}, fcStep{Text: "42 docs indexed"})
	parentOpts := &agents.AgentOptions{Name: "Parent", LLM: parentLLM, Instruction: prompts.New("parent"), History: fcHistory(),
		Tools: []agents.Tool{bg}}
	agents.NewAgent(parentOpts)

	env := fcEnv(t, broker, parentOpts)
	started := fcCaptureTask(t, env, "Parent")
	out, err := fcRun(t, env, "Parent", &agents.AgentInput{ThreadID: "th-bg", StreamID: "s-bg", Principal: fcWho,
		ForwardedProps: map[string]any{"fp": "x"}, Message: fcUser("index")})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	require.NotNil(t, *started)
	ref := (*started).Ref

	delivered := fcRunTaskWorkflow(t, fcEnv(t, broker, parentOpts), "Parent", *started)
	require.Len(t, bg.refs, 1)
	assert.Equal(t, fcWho, bg.refs[0].Principal, "the wait acts for the principal")
	assert.JSONEq(t, `{"what":"docs"}`, string(bg.refs[0].Payload))

	taskChunks, err := broker.Subscribe(context.Background(), ref.TaskStreamID)
	require.NoError(t, err)
	var progress []string
	for c := range taskChunks {
		if c.OfToolProgress != nil {
			progress = append(progress, c.OfToolProgress.Message)
		}
	}
	assert.Equal(t, []string{"halfway", "all done"}, progress, "progress is published on the task stream, which is closed")

	require.NotNil(t, delivered)
	assert.Equal(t, fcWho, delivered.Principal)
	assert.Equal(t, "x", delivered.ForwardedProps["fp"])
	out, err = fcRun(t, fcEnv(t, broker, parentOpts), "Parent", delivered)
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	assert.Contains(t, parentLLM.Seen()[2].joined(), "indexed 42 docs")
}

// 8c. A run stopped while its background task is still out: the task still
// delivers, and the run it wakes is not cancelled by the earlier stop.
func TestFeatureCheck_StopWhileBackgroundTaskRunning(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	bg := fcNewBgTool()
	slowStarted := make(chan struct{})
	slow := fcNewTool("slow", func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		close(slowStarted)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	parentLLM := fcNewLLM("parent", fcStep{Tool: "index"}, fcStep{Tool: "slow"}, fcStep{Text: "reacting to the result"})
	parentOpts := &agents.AgentOptions{Name: "Parent", LLM: parentLLM, Instruction: prompts.New("parent"), History: fcHistory(),
		Tools: []agents.Tool{bg, slow}}
	agents.NewAgent(parentOpts)

	env := fcEnv(t, broker, parentOpts)
	started := fcCaptureTask(t, env, "Parent")
	go func() {
		<-slowStarted
		_ = broker.Stop(context.Background(), "s-bgstop")
	}()
	out, err := fcRun(t, env, "Parent", &agents.AgentInput{ThreadID: "th-bgstop", StreamID: "s-bgstop", Principal: fcWho, Message: fcUser("go")})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	assert.Contains(t, fcOutputText(out), "Cancelled by user")
	require.NotNil(t, *started, "the task was started before the stop")

	delivered := fcRunTaskWorkflow(t, fcEnv(t, broker, parentOpts), "Parent", *started)
	require.NotNil(t, delivered, "the stopped thread is idle, so the result wakes it")
	out, err = fcRun(t, fcEnv(t, broker, parentOpts), "Parent", delivered)
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	assert.NotContains(t, fcOutputText(out), "Cancelled by user", "the earlier stop does not cancel the wake run")
	require.Len(t, parentLLM.Seen(), 3)
	assert.Contains(t, parentLLM.Seen()[2].joined(), "indexed 42 docs")
}

// 7b. A follow-up to an async sub-agent still working is steered into its run.
func TestFeatureCheck_SteeringAnAsyncSubAgent(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	h := fcHistory()
	childStarted := make(chan struct{})
	release := make(chan struct{})
	wait := fcNewTool("child_wait", func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		close(childStarted)
		<-release
		return fcText(call, "waited"), nil
	})
	childLLM := fcNewLLM("child", fcStep{Tool: "child_wait"}, fcStep{Text: "child final"})
	child := agents.NewAgent(&agents.AgentOptions{Name: "Child", LLM: childLLM, Instruction: prompts.New("child"),
		Tools: []agents.Tool{wait}, History: fcHistory(), StreamBroker: broker})
	asyncTool := agents.NewAsyncAgentTool("research", "researches", child, agents.SubAgentContextModeNone)
	parentLLM := fcNewLLM("parent",
		fcStep{Tool: "research", Args: `{"message":"q1"}`}, fcStep{Text: "started"},
		fcStep{Tool: "research", ArgsFn: func(seen fcSeen) string {
			return fmt.Sprintf(`{"message":"follow-up q2","thread_id":%q}`, fcLastThreadID(seen))
		}}, fcStep{Text: "steered"})
	parentOpts := &agents.AgentOptions{Name: "Parent", LLM: parentLLM, Instruction: prompts.New("parent"), History: h,
		Tools: []agents.Tool{asyncTool}}
	agents.NewAgent(parentOpts)

	env := fcEnv(t, broker, parentOpts)
	started := fcCaptureTask(t, env, "Parent")
	_, err := fcRun(t, env, "Parent", &agents.AgentInput{ThreadID: "th-steer-async", StreamID: "s-steer-async", Principal: fcWho, Message: fcUser("go")})
	require.NoError(t, err)
	require.NotNil(t, *started)

	// The task's wait, as its activity runs it.
	type awaited struct {
		result agents.BackgroundResult
		err    error
	}
	done := make(chan awaited, 1)
	go func() {
		r, err := NewTemporalBackgroundTask(asyncTool, broker).AwaitTask(context.Background(), (*started).Ref)
		done <- awaited{r, err}
	}()
	select {
	case <-childStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("the child never started")
	}

	env = fcEnv(t, broker, parentOpts)
	second := fcCaptureTask(t, env, "Parent")
	out, err := fcRun(t, env, "Parent", &agents.AgentInput{ThreadID: "th-steer-async", StreamID: "s-steer-async", Principal: fcWho, Message: fcUser("ask more")})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	assert.Nil(t, *second, "a follow-up to a busy child starts no second task")
	assert.Contains(t, parentLLM.Seen()[3].joined(), "still working on its current task")

	close(release)
	var res awaited
	select {
	case res = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the wait never finished")
	}
	require.NoError(t, res.err)
	require.Len(t, childLLM.Seen(), 2)
	assert.Contains(t, childLLM.Seen()[1].joined(), "follow-up q2", "the follow-up joined the child's run")
	require.NotNil(t, res.result.Output)
	assert.Contains(t, *res.result.Output.Output.OfString, "child final")
}

// 5b. An async sub-agent that stops for approval reports so as its answer.
func TestFeatureCheck_ApprovalInsideAsyncSubAgent(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	gated := fcNewTool("gated", nil)
	gated.RequiresApproval = true
	childLLM := fcNewLLM("child", fcStep{Tool: "gated"}, fcStep{Text: "never"})
	child := agents.NewAgent(&agents.AgentOptions{Name: "Child", LLM: childLLM, Instruction: prompts.New("child"),
		Tools: []agents.Tool{gated}, History: fcHistory(), StreamBroker: broker})
	parentLLM := fcNewLLM("parent", fcStep{Tool: "research", Args: `{"message":"publish"}`}, fcStep{Text: "started"})
	parentOpts := &agents.AgentOptions{Name: "Parent", LLM: parentLLM, Instruction: prompts.New("parent"), History: fcHistory(),
		Tools: []agents.Tool{agents.NewAsyncAgentTool("research", "researches", child, agents.SubAgentContextModeIsolated)}}
	agents.NewAgent(parentOpts)

	env := fcEnv(t, broker, parentOpts)
	started := fcCaptureTask(t, env, "Parent")
	_, err := fcRun(t, env, "Parent", &agents.AgentInput{ThreadID: "th-async-appr", StreamID: "s-async-appr", Principal: fcWho, Message: fcUser("go")})
	require.NoError(t, err)
	require.NotNil(t, *started)
	delivered := fcRunTaskWorkflow(t, fcEnv(t, broker, parentOpts), "Parent", *started)
	require.NotNil(t, delivered)
	raw, err := json.Marshal(delivered.Message)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "stopped to ask for approval")
	assert.Empty(t, gated.Calls())
}

var _ = responses.InterruptModeApproval
