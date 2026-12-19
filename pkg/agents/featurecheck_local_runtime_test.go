//go:build featurecheck

package agents_test

// Feature checks: the agent loop's features exercised under the local
// (in-process) runtime, the runtime an application such as an3 uses.

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hastekit/agent-sdk-go/internal/testutil"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/agents/runtime/local_runtime"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	agenttools "github.com/hastekit/agent-sdk-go/pkg/agents/tools"
	"github.com/hastekit/agent-sdk-go/pkg/gateway"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	gwmiddleware "github.com/hastekit/agent-sdk-go/pkg/gateway/middleware"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
)

const fcWait = 10 * time.Second

// fcWho is shaped as an3 builds it: ID the email, namespace account-email,
// the account as an attribute.
var fcWho = agents.Principal{ID: "ada@acme.io", Namespace: "acme-ada@acme.io", Attributes: map[string]string{"account_id": "acme"}}

var fcProps = map[string]any{"twin_context_json": `{"routine":"r1"}`, "ws_session": "ws-1"}

// fcAgent builds an agent on the local runtime, on broker (a fresh memory
// broker when nil).
func fcAgent(opts *agents.AgentOptions, model agents.LLM) *agents.Agent {
	if opts.StreamBroker == nil {
		opts.StreamBroker = streambroker.NewMemoryStreamBroker()
	}
	opts.Runtime = local_runtime.NewLocalRuntime(opts.StreamBroker)
	agent := agents.NewAgent(opts)
	if model != nil {
		agent = agent.WithLLM(model)
	}
	return agent
}

func fcHistory() *history.CommonConversationManager {
	return history.NewConversationManager(history.NewInMemoryConversationPersistence())
}

// routedLLM answers per thread: route gets the call and how many calls that
// thread made before it. A nil answer fails the call.
type routedLLM struct {
	mu        sync.Mutex
	perThread map[string]int
	calls     []routedCall
	route     func(call agents.ModelCall, in *responses.Request, n int) *responses.Response
}

type routedCall struct {
	call agents.ModelCall
	req  *responses.Request
}

func (r *routedLLM) NewStreamingResponses(_ context.Context, call *agents.ModelCall, in *responses.Request, _ func(*responses.ResponseChunk)) (*responses.Response, error) {
	r.mu.Lock()
	if r.perThread == nil {
		r.perThread = map[string]int{}
	}
	n := r.perThread[call.ThreadID]
	r.perThread[call.ThreadID]++
	r.calls = append(r.calls, routedCall{*call, in})
	r.mu.Unlock()
	if resp := r.route(*call, in, n); resp != nil {
		return resp, nil
	}
	return nil, fmt.Errorf("no scripted reply for thread %s call %d", call.ThreadID, n)
}

func (r *routedLLM) on(match func(thread string) bool) []routedCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []routedCall
	for _, c := range r.calls {
		if match(c.call.ThreadID) {
			out = append(out, c)
		}
	}
	return out
}

func onThread(id string) func(string) bool  { return func(t string) bool { return t == id } }
func offThread(id string) func(string) bool { return func(t string) bool { return t != id } }
func reqJSON(req *responses.Request) string {
	b, _ := json.Marshal(req)
	return string(b)
}

// fcSeen is what one tool call carried.
type fcSeen struct {
	thread    string
	principal agents.Principal
	props     map[string]any
	app       map[string]any
	context   []agents.ContextItem
	state     *agentstate.RunState
}

type fcProbe struct {
	*fakeTool
	mu   sync.Mutex
	seen []fcSeen
}

func newFcProbe(name string, approval bool) *fcProbe {
	p := &fcProbe{fakeTool: newFakeTool(name, approval, name+" done")}
	inner := p.fakeTool.execute
	p.fakeTool.execute = func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		p.mu.Lock()
		p.seen = append(p.seen, fcSeen{thread: call.ThreadID, principal: call.Principal, props: call.ForwardedProps, app: call.AppState, context: call.Context, state: call.RunState})
		p.mu.Unlock()
		return inner(ctx, call)
	}
	return p
}

func (p *fcProbe) sightings() []fcSeen {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.seen)
}

func waitDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(fcWait):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// --- sub-agent propagation --------------------------------------------------

// A waited-on sub-agent (a separate agent, each on the local runtime) acts for
// the caller's principal and gets its forwarded props, app state and turn
// context, on its tool calls and its model calls.
func TestFeatureCheck_SyncSubAgentGetsTheCallersIdentityAndProps(t *testing.T) {
	probe := newFcProbe("probe", false)
	childLLM := &routedLLM{route: func(_ agents.ModelCall, _ *responses.Request, n int) *responses.Response {
		return []*responses.Response{toolCallResponse("call_probe", "probe", "{}"), textResponse("child answer")}[min(n, 1)]
	}}
	child := fcAgent(&agents.AgentOptions{Name: "child", Tools: []agents.Tool{probe}}, childLLM)
	parentLLM := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_delegate", "child_agent", `{"message":"do it"}`),
		textResponse("parent done"),
	}}
	parent := fcAgent(&agents.AgentOptions{Name: "parent", History: fcHistory(), Tools: []agents.Tool{
		agenttools.NewAgentTool("child_agent", "delegate", child, agenttools.SubAgentContextModeIsolated),
	}}, parentLLM)

	out := runAgent(t, parent, &agents.AgentInput{ThreadID: "thread-sync-sub", Message: userMessage("go"),
		Principal: fcWho, ForwardedProps: fcProps, AppState: map[string]any{"channel": "ch-1"}, Context: onScreen})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	require.Contains(t, messagesText(out.Output), "parent done")
	require.Contains(t, reqJSON(parentLLM.request(1)), "child answer")

	seen := probe.sightings()
	require.Len(t, seen, 1)
	assert.Equal(t, fcWho, seen[0].principal)
	assert.Equal(t, fcProps, seen[0].props)
	assert.Equal(t, map[string]any{"channel": "ch-1"}, seen[0].app)
	assert.Equal(t, onScreen, seen[0].context)
	assert.NotEqual(t, "thread-sync-sub", seen[0].thread)
	for _, c := range childLLM.on(func(string) bool { return true }) {
		assert.Equal(t, fcWho, c.call.Principal)
		assert.Equal(t, fcWho.Namespace, c.call.Namespace)
		assert.Equal(t, fcProps, c.call.ForwardedProps)
	}
}

// an3's shape: one agent that spawns copies of itself, waited on (sync) or in
// the background (async). The copy acts for the run's principal and gets its
// forwarded props (MCP per-call meta reads {{ForwardedProps.x}}), app state
// and turn context; its answer reaches the caller.
func TestFeatureCheck_SelfSpawnCopyGetsTheRunsIdentityAndProps(t *testing.T) {
	for _, async := range []bool{false, true} {
		t.Run(map[bool]string{false: "sync", true: "async"}[async], func(t *testing.T) {
			root := "thread-spawn-" + map[bool]string{false: "sync", true: "async"}[async]
			probe := newFcProbe("probe", false)
			model := &routedLLM{route: func(call agents.ModelCall, _ *responses.Request, n int) *responses.Response {
				if call.ThreadID == root {
					if n == 0 {
						return toolCallResponse("call_spawn", agents.DefaultSelfSpawnToolName, `{"message":"child work"}`)
					}
					return textResponse("root done")
				}
				return []*responses.Response{toolCallResponse("call_probe", "probe", "{}"), textResponse("child answer")}[min(n, 1)]
			}}
			agent := fcAgent(&agents.AgentOptions{Name: "an3", History: fcHistory(), Tools: []agents.Tool{probe},
				SelfSpawn: &agents.SelfSpawnOptions{Async: async}}, model)

			out := runAgent(t, agent, &agents.AgentInput{ThreadID: root, Message: userMessage("go"),
				Principal: fcWho, ForwardedProps: fcProps, AppState: map[string]any{"channel": "ch-1"}, Context: onScreen})
			requireStatus(t, out, agentstate.RunStatusCompleted)
			agent.WaitForBackgroundTasks()

			require.Eventually(t, func() bool {
				for _, c := range model.on(onThread(root)) {
					if strings.Contains(reqJSON(c.req), "child answer") {
						return true
					}
				}
				return false
			}, fcWait, 10*time.Millisecond, "the copy's answer reaches the caller's thread")

			seen := probe.sightings()
			require.Len(t, seen, 1)
			assert.NotEqual(t, root, seen[0].thread)
			assert.Equal(t, fcWho, seen[0].principal, "principal")
			assert.Equal(t, onScreen, seen[0].context, "turn context")
			assert.Equal(t, fcProps, seen[0].props, "forwarded props on the copy's tool call")
			assert.Equal(t, map[string]any{"channel": "ch-1"}, seen[0].app, "app state on the copy's tool call")
			for _, c := range model.on(offThread(root)) {
				assert.Equal(t, fcWho, c.call.Principal, "copy's model call principal")
				assert.Equal(t, fcProps, c.call.ForwardedProps, "copy's model call forwarded props")
			}
		})
	}
}

// --- interrupts inside sub-agents -------------------------------------------

// A waited-on sub-agent's approval pauses the root, and the approval resumes
// both, under the local runtime; the child's tool runs for the principal.
func TestFeatureCheck_ApprovalInSyncSubAgentBubblesAndResolves(t *testing.T) {
	danger := newFcProbe("child_danger", true)
	childLLM := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_child_danger", "child_danger", "{}"),
		textResponse("child finished"),
	}}
	child := fcAgent(&agents.AgentOptions{Name: "child", History: fcHistory(), Tools: []agents.Tool{danger}}, childLLM)
	parentLLM := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_delegate", "child_agent", `{"message":"do it"}`),
		textResponse("parent finished"),
	}}
	parent := fcAgent(&agents.AgentOptions{Name: "parent", History: fcHistory(), Tools: []agents.Tool{
		agenttools.NewAgentTool("child_agent", "delegate", child, agenttools.SubAgentContextModeIsolated),
	}}, parentLLM)

	out := runAgent(t, parent, &agents.AgentInput{ThreadID: "thread-sub-approval", Message: userMessage("go"), Principal: fcWho, ForwardedProps: fcProps})
	requireStatus(t, out, agentstate.RunStatusPaused)
	requireSinglePendingApproval(t, out, "child_danger", "call_child_danger")
	require.Equal(t, 0, danger.callCount())

	out = runAgent(t, parent, &agents.AgentInput{ThreadID: "thread-sub-approval", PreviousRunID: out.RunID,
		Message: approvalMessage([]string{"call_child_danger"}, nil), Principal: fcWho, ForwardedProps: fcProps})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	require.Equal(t, 1, danger.callCount())
	text := messagesText(out.Output)
	assert.Contains(t, text, "parent finished")
	assert.Contains(t, reqJSON(parentLLM.request(1)), "child finished")
	seen := danger.sightings()
	assert.Equal(t, fcWho, seen[0].principal)
	assert.Equal(t, fcProps, seen[0].props)
}

// A form elicitation raised inside a waited-on self-spawned copy pauses the
// root with the form, and the submitted form reaches the copy's tool.
func TestFeatureCheck_ElicitationInSelfSpawnedCopyBubblesAndResolves(t *testing.T) {
	const root = "thread-spawn-elicit"
	book := newElicitingTool("book_flight")
	model := &routedLLM{route: func(call agents.ModelCall, _ *responses.Request, n int) *responses.Response {
		if call.ThreadID == root {
			if n == 0 {
				return toolCallResponse("call_spawn", agents.DefaultSelfSpawnToolName, `{"message":"book TP1234"}`)
			}
			return textResponse("root done")
		}
		return []*responses.Response{toolCallResponse("call_book", "book_flight", "{}"), textResponse("child booked")}[min(n, 1)]
	}}
	agent := fcAgent(&agents.AgentOptions{Name: "an3", History: fcHistory(), Tools: []agents.Tool{book},
		SelfSpawn: &agents.SelfSpawnOptions{}}, model)

	out := runAgent(t, agent, &agents.AgentInput{ThreadID: root, Message: userMessage("book it"), Principal: fcWho})
	requireStatus(t, out, agentstate.RunStatusPaused)
	require.Len(t, out.Interrupts, 1)
	assert.Equal(t, responses.InterruptModeForm, out.Interrupts[0].Mode)
	assert.Equal(t, "call_book", out.Interrupts[0].FunctionCallMessage.CallID)

	out = runAgent(t, agent, &agents.AgentInput{ThreadID: root, PreviousRunID: out.RunID,
		Message: elicitationMessage("call_book", `{"passenger_name":"Ada Lovelace"}`), Principal: fcWho})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	calls, resumed, name := book.state()
	assert.Equal(t, 2, calls)
	assert.True(t, resumed)
	assert.Equal(t, "Ada Lovelace", name)
	assert.Contains(t, messagesText(out.Output), "root done")
	rootCalls := model.on(onThread(root))
	require.Len(t, rootCalls, 2)
	assert.Contains(t, reqJSON(rootCalls[1].req), "child booked")
}

// A copy working in the background cannot be asked: its approval is reported
// as its answer, the tool never runs, and nothing hangs.
func TestFeatureCheck_ApprovalInAsyncSelfSpawnedCopyIsReported(t *testing.T) {
	const root = "thread-spawn-async-approval"
	danger := newFcProbe("danger", true)
	model := &routedLLM{route: func(call agents.ModelCall, _ *responses.Request, n int) *responses.Response {
		if call.ThreadID == root {
			if n == 0 {
				return toolCallResponse("call_spawn", agents.DefaultSelfSpawnToolName, `{"message":"do the dangerous thing"}`)
			}
			return textResponse("root done")
		}
		if n == 0 {
			return toolCallResponse("call_danger", "danger", "{}")
		}
		return nil
	}}
	agent := fcAgent(&agents.AgentOptions{Name: "an3", History: fcHistory(), Tools: []agents.Tool{danger},
		SelfSpawn: &agents.SelfSpawnOptions{Async: true}}, model)

	requireStatus(t, runAgent(t, agent, &agents.AgentInput{ThreadID: root, Message: userMessage("go"), Principal: fcWho}), agentstate.RunStatusCompleted)
	agent.WaitForBackgroundTasks()
	require.Eventually(t, func() bool {
		for _, c := range model.on(onThread(root)) {
			if strings.Contains(reqJSON(c.req), "stopped to ask for approval") {
				return true
			}
		}
		return false
	}, fcWait, 10*time.Millisecond)
	assert.Equal(t, 0, danger.callCount())
}

// --- handoffs -----------------------------------------------------------------

// A handoff keeps the run's app state and tool records; the specialist's
// approval pauses the run, and a resume sent to the root agent (as a host
// addressing the thread's agent does) reaches the specialist with
// StickyHandoff on.
func TestFeatureCheck_HandoffWithStateAndApproval(t *testing.T) {
	hist := fcHistory()
	broker := streambroker.NewMemoryStreamBroker()
	bDanger := newFcProbe("b_danger", true)
	bLLM := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_b_danger", "b_danger", "{}"),
		textResponse("agent-b finished"),
	}}
	agentB := fcAgent(&agents.AgentOptions{Name: "agent-b", History: hist, StreamBroker: broker, Tools: []agents.Tool{bDanger}}, bLLM)

	aWrite := newFakeTool("a_write", false, "written")
	aWrite.execute = func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		resp := agents.ToolCallResult(call, "written")
		resp.ToolStateUpdates = map[string]string{"a:record": "kept"}
		resp.AppStateUpdates = map[string]any{"step": "a"}
		return resp, nil
	}
	aLLM := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_a", "a_write", "{}"),
		toolCallResponse("call_transfer", "transfer_to_agent", `{"agent_name":"agent-b"}`),
	}}
	agentA := fcAgent(&agents.AgentOptions{Name: "agent-a", History: hist, StreamBroker: broker, Tools: []agents.Tool{aWrite}, StickyHandoff: true,
		Handoffs: []*agents.Handoff{agents.NewHandoff("agent-b", "handles part b", agentB)}}, aLLM)

	out := runAgent(t, agentA, &agents.AgentInput{ThreadID: "thread-fc-handoff", Message: userMessage("go"),
		Principal: fcWho, ForwardedProps: fcProps, AppState: map[string]any{"channel": "ch-1"}})
	requireStatus(t, out, agentstate.RunStatusPaused)
	requireSinglePendingApproval(t, out, "b_danger", "call_b_danger")

	out = runAgent(t, agentA, &agents.AgentInput{ThreadID: "thread-fc-handoff", PreviousRunID: out.RunID,
		Message: approvalMessage([]string{"call_b_danger"}, nil), Principal: fcWho, ForwardedProps: fcProps})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	require.Equal(t, 1, bDanger.callCount())
	assert.Contains(t, messagesText(out.Output), "agent-b finished")
	seen := bDanger.sightings()[0]
	assert.Equal(t, fcWho, seen.principal)
	assert.Equal(t, fcProps, seen.props)
	assert.Equal(t, map[string]any{"channel": "ch-1", "step": "a"}, seen.app)
	assert.Equal(t, "kept", seen.state.ToolState["a:record"])
	assert.Equal(t, 2, aLLM.callCount(), "agent-a is not called again on resume")
}

// --- background tools -----------------------------------------------------------

// A background task under the local runtime: the call answers at once, its
// progress is published on the task's stream, and its result wakes the
// thread for the same principal, props and context.
func TestFeatureCheck_BackgroundToolProgressAndWake(t *testing.T) {
	tool := newBackgroundTool("index", "task-1")
	tool.progress = []agents.ToolProgress{{Progress: 1, Total: 2, Message: "half"}, {Progress: 2, Total: 2, Message: "all"}}
	recorded := &modelCalls{}
	model := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_1", "index", "{}"),
		textResponse("indexing started"),
		textResponse("the index is ready"),
	}}
	agent := fcAgent(&agents.AgentOptions{Name: "main", History: fcHistory(), Tools: []agents.Tool{tool}, Middlewares: []agents.Middleware{recorded}}, model)

	out := runAgent(t, agent, &agents.AgentInput{ThreadID: "thread-fc-bg", Message: userMessage("index"),
		Principal: fcWho, ForwardedProps: fcProps, Context: onScreen})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	require.Equal(t, 2, model.callCount())
	close(tool.release)
	agent.WaitForBackgroundTasks()

	refs := tool.awaited()
	require.Len(t, refs, 1)
	assert.Equal(t, fcWho, refs[0].Principal)
	assert.Equal(t, fcProps, refs[0].ForwardedProps)
	assert.Equal(t, onScreen, refs[0].Context)

	ctx, cancel := context.WithTimeout(context.Background(), fcWait)
	defer cancel()
	chunks, err := agent.StreamBroker().Subscribe(ctx, refs[0].TaskStreamID)
	require.NoError(t, err)
	var progress []string
	for chunk := range chunks {
		if chunk.OfToolProgress != nil {
			progress = append(progress, chunk.OfToolProgress.Message)
		}
	}
	assert.Equal(t, []string{"half", "all"}, progress)

	require.Equal(t, 3, model.callCount())
	assert.Contains(t, reqJSON(model.request(2)), "indexed 4210 documents")
	calls := recorded.calls()
	require.Len(t, calls, 3)
	assert.Equal(t, fcWho, calls[2].Principal, "the woken run")
	assert.NotEqual(t, calls[0].RunID, calls[2].RunID)
}

// --- steering ------------------------------------------------------------------

// A message queued on a running run's stream joins it at its next model call.
func TestFeatureCheck_SteeringJoinsTheRunningRun(t *testing.T) {
	const streamID = "fc-steer-stream"
	broker := streambroker.NewMemoryStreamBroker()
	gather := newFakeTool("gather", false, "gather done")
	inner := gather.execute
	gather.execute = func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		require.NoError(t, broker.EnqueueMessage(ctx, streamID, messages.New("alice", []responses.InputMessageUnion{{
			OfEasyInput: &responses.EasyMessage{Role: constants.RoleUser, Content: responses.EasyInputContentUnion{OfString: utils.Ptr("extra info from alice")}},
		}})))
		return inner(ctx, call)
	}
	model := &scriptedLLM{script: []*responses.Response{toolCallResponse("call_gather", "gather", "{}"), textResponse("done")}}
	agent := fcAgent(&agents.AgentOptions{Name: "main", History: fcHistory(), StreamBroker: broker, Tools: []agents.Tool{gather}}, model)

	out := runAgent(t, agent, &agents.AgentInput{ThreadID: "thread-fc-steer", StreamID: streamID, Message: userMessage("start"), Principal: fcWho})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	require.Equal(t, 2, model.callCount())
	assert.NotContains(t, reqJSON(model.request(0)), "extra info from alice")
	assert.Contains(t, reqJSON(model.request(1)), "extra info from alice")
}

var threadIDPattern = regexp.MustCompile(`Thread ID: ([0-9a-f-]{36})`)

// A follow-up to an async self-spawned copy still at work is steered into its
// current task: no second task, and the copy's next model call reads it.
func TestFeatureCheck_SteeringAnAsyncSelfSpawnedCopy(t *testing.T) {
	const root = "thread-fc-steer-copy"
	slowStarted, release := make(chan struct{}), make(chan struct{})
	var startOnce sync.Once
	slow := newFakeTool("slow", false, "slow done")
	slow.execute = func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		startOnce.Do(func() { close(slowStarted) })
		<-release
		return agents.ToolCallResult(call, "slow done"), nil
	}
	var childThread string
	var mu sync.Mutex
	model := &routedLLM{route: func(call agents.ModelCall, in *responses.Request, n int) *responses.Response {
		if call.ThreadID == root {
			switch n {
			case 0:
				return toolCallResponse("call_spawn", agents.DefaultSelfSpawnToolName, `{"message":"child work"}`)
			case 1:
				return textResponse("started")
			case 2:
				m := threadIDPattern.FindStringSubmatch(reqJSON(in))
				if m == nil {
					return nil
				}
				mu.Lock()
				childThread = m[1]
				mu.Unlock()
				return toolCallResponse("call_follow", agents.DefaultSelfSpawnToolName, `{"message":"also this please","thread_id":"`+m[1]+`"}`)
			}
			return textResponse("root done")
		}
		if n == 0 {
			return toolCallResponse("call_slow", "slow", "{}")
		}
		return textResponse("child answer covering both")
	}}
	agent := fcAgent(&agents.AgentOptions{Name: "an3", History: fcHistory(), Tools: []agents.Tool{slow},
		SelfSpawn: &agents.SelfSpawnOptions{Async: true}}, model)

	requireStatus(t, runAgent(t, agent, &agents.AgentInput{ThreadID: root, Message: userMessage("go"), Principal: fcWho}), agentstate.RunStatusCompleted)
	waitDone(t, slowStarted, "the copy's slow tool")

	out := runAgent(t, agent, &agents.AgentInput{ThreadID: root, Message: userMessage("tell it this too"), Principal: fcWho})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	rootCalls := model.on(onThread(root))
	require.GreaterOrEqual(t, len(rootCalls), 4)
	assert.Contains(t, reqJSON(rootCalls[3].req), "added to it", "the follow-up was steered, not started anew")

	close(release)
	agent.WaitForBackgroundTasks()
	mu.Lock()
	ct := childThread
	mu.Unlock()
	childCalls := model.on(onThread(ct))
	require.Len(t, childCalls, 2, "one task on the copy's thread, one run")
	assert.Contains(t, reqJSON(childCalls[1].req), "also this please")
	require.Eventually(t, func() bool {
		for _, c := range model.on(onThread(root)) {
			if strings.Contains(reqJSON(c.req), "child answer covering both") {
				return true
			}
		}
		return false
	}, fcWait, 10*time.Millisecond)
}

// --- cancellation ----------------------------------------------------------------

// Stopping the root while a waited-on sub-agent is at work ends the root run
// with the cancellation notice and no further model call, and stops the
// sub-agent's run too.
func TestFeatureCheck_StopRootWhileSubAgentWorks(t *testing.T) {
	const streamID = "fc-stop-root"
	broker := streambroker.NewMemoryStreamBroker()
	started := make(chan struct{})
	childCancelled := make(chan struct{})
	slow := newFakeTool("slow", false, "slow done")
	slow.execute = func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		close(started)
		select {
		case <-ctx.Done():
			close(childCancelled)
			return nil, ctx.Err()
		case <-time.After(fcWait):
			return agents.ToolCallResult(call, "slow done"), nil
		}
	}
	childLLM := &scriptedLLM{script: []*responses.Response{toolCallResponse("call_slow", "slow", "{}"), textResponse("child done")}}
	child := fcAgent(&agents.AgentOptions{Name: "child", Tools: []agents.Tool{slow}}, childLLM)
	parentLLM := &scriptedLLM{script: []*responses.Response{toolCallResponse("call_delegate", "child_agent", `{"message":"go slow"}`)}}
	parent := fcAgent(&agents.AgentOptions{Name: "parent", History: fcHistory(), StreamBroker: broker, Tools: []agents.Tool{
		agenttools.NewAgentTool("child_agent", "delegate", child, agenttools.SubAgentContextModeIsolated),
	}}, parentLLM)

	go func() {
		<-started
		_ = broker.Stop(context.Background(), streamID)
	}()
	begin := time.Now()
	out := runAgent(t, parent, &agents.AgentInput{ThreadID: "thread-fc-stop", StreamID: streamID, Message: userMessage("go"), Principal: fcWho})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	assert.Less(t, time.Since(begin), fcWait, "the root did not wait out the sub-agent")
	assert.Equal(t, 1, parentLLM.callCount())
	assert.Contains(t, messagesText(out.Output), "Cancelled by user")

	select {
	case <-childCancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("the sub-agent's in-flight tool was not cancelled within 2s of the root's stop")
	}
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, 1, childLLM.callCount(), "the stopped sub-agent made no further model call")
}

// --- tracing ---------------------------------------------------------------------

// answeringGateway is a gateway middleware that answers in the provider's
// place, so a real gateway (with its tracing) serves the agents.
type answeringGateway struct{ p *testutil.ScriptedProvider }

func (a answeringGateway) HandleRequest(gateway.RequestHandler) gateway.RequestHandler {
	return func(context.Context, llm.ProviderName, string, *llm.Request) (*llm.Response, error) {
		return nil, fmt.Errorf("not streamed")
	}
}

func (a answeringGateway) HandleStreamingRequest(gateway.StreamingRequestHandler) gateway.StreamingRequestHandler {
	return func(ctx context.Context, _ llm.ProviderName, _ string, r *llm.Request) (*llm.StreamingResponse, error) {
		stream, err := a.p.NewStreamingResponses(ctx, r.OfResponsesInput)
		if err != nil {
			return nil, err
		}
		return &llm.StreamingResponse{ResponsesStreamData: stream}, nil
	}
}

// Through a gateway client with tracing, every model call of the root and of
// its sub-agent is a span stamped with the run's principal, in the root's
// trace beside the agents' invoke_agent and execute_tool spans.
func TestFeatureCheck_TracingCarriesThePrincipalForRootAndChild(t *testing.T) {
	exporter := recordingSpans(t)
	provider := testutil.NewScriptedProvider(
		testutil.Step{Tool: "child_agent", Arguments: `{"message":"do it"}`},
		testutil.Step{Text: "child done"},
		testutil.Step{Text: "root done"},
	)
	store := gateway.NewInMemoryConfigStore([]gateway.ProviderConfig{{ProviderName: llm.ProviderNameOpenAI,
		ApiKeys: []*gateway.APIKeyConfig{{ProviderName: llm.ProviderNameOpenAI, APIKey: "k", Enabled: true, IsDefault: true, Weight: 1}}}})
	gw := gateway.NewLLMGateway(store)
	gw.UseMiddleware(gwmiddleware.NewTracing(), answeringGateway{provider})
	client := gateway.NewLLMClient(gateway.NewInternalLLMGateway(gw), store, gateway.WithModel(llm.ProviderNameOpenAI, "gpt-test"))

	child := fcAgent(&agents.AgentOptions{Name: "child", LLM: client}, nil)
	parent := fcAgent(&agents.AgentOptions{Name: "parent", LLM: client, History: fcHistory(), Tools: []agents.Tool{
		agenttools.NewAgentTool("child_agent", "delegate", child, agenttools.SubAgentContextModeIsolated),
	}}, nil)

	out := runAgent(t, parent, &agents.AgentInput{ThreadID: "thread-fc-trace", Message: userMessage("go"), Principal: fcWho})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	require.Contains(t, messagesText(out.Output), "root done")

	var llmSpans, rootSpans, childSpans, toolSpans int
	traces := map[string]bool{}
	require.Eventually(t, func() bool {
		llmSpans, rootSpans, childSpans, toolSpans = 0, 0, 0, 0
		for _, s := range exporter.GetSpans() {
			switch {
			case strings.HasSuffix(s.Name, "gpt-test"):
				llmSpans++
				traces[s.SpanContext.TraceID().String()] = true
				assert.Equal(t, fcWho.ID, spanAttr(s, "principal.id"), s.Name)
				assert.Equal(t, fcWho.Namespace, spanAttr(s, "principal.namespace"), s.Name)
				assert.Equal(t, "acme", spanAttr(s, "principal.account_id"), s.Name)
			case s.Name == "invoke_agent parent":
				rootSpans++
				traces[s.SpanContext.TraceID().String()] = true
			case s.Name == "invoke_agent child":
				childSpans++
				traces[s.SpanContext.TraceID().String()] = true
			case s.Name == "execute_tool child_agent":
				toolSpans++
			}
		}
		return llmSpans == 3 && rootSpans == 1 && childSpans == 1 && toolSpans == 1
	}, fcWait, 20*time.Millisecond, "spans: llm=%d root=%d child=%d tool=%d", llmSpans, rootSpans, childSpans, toolSpans)
	assert.Len(t, traces, 1, "one trace for the root, its sub-agent and their model calls")
}

// --- deferred tools and state across turns -----------------------------------------

// A deferred tool activated with ToolSearch stays offered across an approval
// pause and resume, into the next turn, and to an agent handed the run.
func TestFeatureCheck_DeferredActivationAcrossPauseTurnsAndHandoff(t *testing.T) {
	sendEmail := deferredTool("send_email", "Send an email").(*fakeTool)
	sendEmail.RequiresApproval = true
	sendEmail.execute = func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		return agents.ToolCallResult(call, "sent"), nil
	}
	model := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_search", "ToolSearch", `{"query":"select:send_email"}`),
		toolCallResponse("call_send", "send_email", "{}"),
		textResponse("sent it"),
		textResponse("again"),
	}}
	tools := []agents.Tool{deferredTool("get_user_name_by_id", "Look up a user's name"), sendEmail}
	agent := fcAgent(&agents.AgentOptions{Name: "main", History: fcHistory(), Tools: tools}, model)

	out := runAgent(t, agent, &agents.AgentInput{ThreadID: "thread-fc-deferred", Message: userMessage("email them"), Principal: fcWho})
	requireStatus(t, out, agentstate.RunStatusPaused)
	requireSinglePendingApproval(t, out, "send_email", "call_send")
	out = runAgent(t, agent, &agents.AgentInput{ThreadID: "thread-fc-deferred", PreviousRunID: out.RunID,
		Message: approvalMessage([]string{"call_send"}, nil), Principal: fcWho})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	require.Equal(t, 1, sendEmail.callCount())
	assert.Equal(t, []string{"send_email"}, deferredToolNames(model.request(2).Tools), "offered after the resume")

	requireStatus(t, runAgent(t, agent, &agents.AgentInput{ThreadID: "thread-fc-deferred", Message: userMessage("and again"), Principal: fcWho}), agentstate.RunStatusCompleted)
	assert.Equal(t, []string{"send_email"}, deferredToolNames(model.request(3).Tools), "offered on the next turn")

	// Handoff: B, with the same deferred tool, is offered it in the run A activated it in.
	hist, broker := fcHistory(), streambroker.NewMemoryStreamBroker()
	bLLM := &scriptedLLM{script: []*responses.Response{textResponse("b here")}}
	agentB := fcAgent(&agents.AgentOptions{Name: "agent-b", History: hist, StreamBroker: broker,
		Tools: []agents.Tool{deferredTool("send_email", "Send an email")}}, bLLM)
	aLLM := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_search", "ToolSearch", `{"query":"select:send_email"}`),
		toolCallResponse("call_transfer", "transfer_to_agent", `{"agent_name":"agent-b"}`),
	}}
	agentA := fcAgent(&agents.AgentOptions{Name: "agent-a", History: hist, StreamBroker: broker,
		Tools:    []agents.Tool{deferredTool("send_email", "Send an email")},
		Handoffs: []*agents.Handoff{agents.NewHandoff("agent-b", "b", agentB)}}, aLLM)
	requireStatus(t, runAgent(t, agentA, &agents.AgentInput{ThreadID: "thread-fc-deferred-handoff", Message: userMessage("go"), Principal: fcWho}), agentstate.RunStatusCompleted)
	assert.Equal(t, []string{"send_email"}, deferredToolNames(bLLM.request(0).Tools), "the handed-to agent is offered the activation")
}

// App state and tool records last for the thread across turns, and across an
// approval pause in between; forwarded props stay with their request.
func TestFeatureCheck_AppStateAndToolStateAcrossTurnsAndPause(t *testing.T) {
	var mu sync.Mutex
	var seen []fcSeen
	note := newFakeTool("note", true, "noted")
	note.execute = func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		mu.Lock()
		seen = append(seen, fcSeen{props: call.ForwardedProps, app: call.AppState, state: call.RunState})
		n := len(seen)
		mu.Unlock()
		resp := agents.ToolCallResult(call, "noted")
		resp.ToolStateUpdates = map[string]string{"sandbox:ref": fmt.Sprintf("sbx-%d", n)}
		resp.AppStateUpdates = map[string]any{"notes": float64(n)}
		return resp, nil
	}
	model := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_1", "note", "{}"), textResponse("one"),
		toolCallResponse("call_2", "note", "{}"), textResponse("two"),
	}}
	agent := fcAgent(&agents.AgentOptions{Name: "main", History: fcHistory(), Tools: []agents.Tool{note}}, model)
	const thread = "thread-fc-state"

	out := runAgent(t, agent, &agents.AgentInput{ThreadID: thread, Message: userMessage("first"), Principal: fcWho,
		ForwardedProps: map[string]any{"request": "first"}, AppState: map[string]any{"channel": "ch-1"}})
	requireStatus(t, out, agentstate.RunStatusPaused)
	out = runAgent(t, agent, &agents.AgentInput{ThreadID: thread, PreviousRunID: out.RunID, Message: approvalMessage([]string{"call_1"}, nil),
		Principal: fcWho, ForwardedProps: map[string]any{"request": "approve-1"}})
	requireStatus(t, out, agentstate.RunStatusCompleted)

	out = runAgent(t, agent, &agents.AgentInput{ThreadID: thread, Message: userMessage("second"), Principal: fcWho,
		AppState: map[string]any{"page": "/schedule"}})
	requireStatus(t, out, agentstate.RunStatusPaused)
	out = runAgent(t, agent, &agents.AgentInput{ThreadID: thread, PreviousRunID: out.RunID, Message: approvalMessage([]string{"call_2"}, nil), Principal: fcWho})
	requireStatus(t, out, agentstate.RunStatusCompleted)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, seen, 2)
	assert.Equal(t, map[string]any{"request": "approve-1"}, seen[0].props, "the resuming request's props")
	assert.Equal(t, map[string]any{"channel": "ch-1"}, seen[0].app, "app state seeded before the pause survives it")
	assert.Empty(t, seen[1].props)
	assert.Equal(t, map[string]any{"channel": "ch-1", "page": "/schedule", "notes": float64(1)}, seen[1].app)
	assert.Equal(t, "sbx-1", seen[1].state.ToolState["sandbox:ref"], "a tool's record lasts for the thread")
}
