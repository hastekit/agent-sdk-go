package sdk

// Feature checks for the Restate runtime against a real Restate server in
// Docker. Set RESTATE_IT=1 to run them.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/internal/testutil"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/mcpclient"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	agenttools "github.com/hastekit/agent-sdk-go/pkg/agents/tools"
	"github.com/hastekit/agent-sdk-go/pkg/gateway"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	gwmiddleware "github.com/hastekit/agent-sdk-go/pkg/gateway/middleware"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

const zzNS = "zz-tenant"

var (
	zzAda     = agents.Principal{ID: "ada@acme.io", Attributes: map[string]string{"tenant": "acme", "plan": "pro"}}
	zzProps   = map[string]any{"request": "r1"}
	zzContext = []agents.ContextItem{{Description: "page", Value: "/schedule"}}
)

// ---- harness ----

type zzEnv struct {
	t       *testing.T
	ctx     context.Context
	rt      *RestateRuntime
	broker  *streambroker.MemoryStreamBroker
	hist    *history.CommonConversationManager
	admin   string
	ingress string
	served  bool
}

func zzNewEnv(t *testing.T) *zzEnv {
	t.Helper()
	if os.Getenv("RESTATE_IT") != "1" {
		t.Skip("set RESTATE_IT=1 to run against a Restate server in Docker")
	}
	image := os.Getenv("RESTATE_IMAGE")
	if image == "" {
		image = "docker.restate.dev/restatedev/restate:latest"
	}
	ingressPort, adminPort := freePort(t), freePort(t)
	out, err := exec.Command("docker", "run", "-d", "--rm",
		"-p", fmt.Sprintf("%d:8080", ingressPort), "-p", fmt.Sprintf("%d:9070", adminPort),
		"--add-host=host.docker.internal:host-gateway", image).CombinedOutput()
	require.NoError(t, err, string(out))
	container := strings.TrimSpace(string(out))
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", container).Run() })
	admin := fmt.Sprintf("http://127.0.0.1:%d", adminPort)
	eventually(t, 90*time.Second, func() error {
		resp, err := http.Get(admin + "/health")
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("admin health %d", resp.StatusCode)
		}
		return nil
	})
	broker := streambroker.NewMemoryStreamBroker()
	ingress := fmt.Sprintf("http://127.0.0.1:%d", ingressPort)
	rt, err := NewRestateRuntime(ingress, broker)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &zzEnv{t: t, ctx: ctx, rt: rt, broker: broker, admin: admin, ingress: ingress,
		hist: history.NewConversationManager(history.NewInMemoryConversationPersistence())}
}

func (e *zzEnv) agent(cfg *AgentConfig) *Agent {
	e.t.Helper()
	if cfg.History == nil {
		cfg.History = e.hist
	}
	// A nil Instruction panics in the Restate GetPrompt step (see
	// TestZZRestate_NilInstructionPanics), so every other check sets one.
	if cfg.Instruction == nil {
		cfg.Instruction = NewPrompt("You are " + cfg.Name + ".")
	}
	agent, err := NewAgent(cfg, WithRuntime(e.rt))
	require.NoError(e.t, err)
	return agent
}

func (e *zzEnv) serve() {
	t := e.t
	t.Helper()
	servicePort := freePort(t)
	ctx, cancel := context.WithCancel(e.ctx)
	served := make(chan error, 1)
	go func() { served <- e.rt.Serve(ctx, fmt.Sprintf("0.0.0.0:%d", servicePort)) }()
	t.Cleanup(func() { cancel(); <-served; _ = e.rt.Close() })
	eventually(t, 60*time.Second, func() error {
		body := fmt.Sprintf(`{"uri":"http://host.docker.internal:%d","force":true}`, servicePort)
		resp, err := http.Post(e.admin+"/deployments", "application/json", bytes.NewBufferString(body))
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			return fmt.Errorf("register deployment: %d", resp.StatusCode)
		}
		return nil
	})
}

func (e *zzEnv) runCtx(d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(e.ctx, d)
	e.t.Cleanup(cancel)
	return ctx
}

// ---- recorders ----

type zzSeen struct {
	CallID    string
	ThreadID  string
	Namespace string
	Principal agents.Principal
	Props     map[string]any
	App       map[string]any
	Context   []agents.ContextItem
	ToolState map[string]string
	Activated []string
	TraceID   string
	Cancelled bool
}

type zzLog struct {
	mu   sync.Mutex
	seen map[string][]zzSeen
}

func (l *zzLog) add(ctx context.Context, name string, call *agents.ToolCall) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen == nil {
		l.seen = map[string][]zzSeen{}
	}
	s := zzSeen{CallID: call.CallID, ThreadID: call.ThreadID, Namespace: call.Namespace, Principal: call.Principal,
		Props: maps.Clone(call.ForwardedProps), App: maps.Clone(call.AppState), Context: slices.Clone(call.Context)}
	if call.RunState != nil {
		s.ToolState = maps.Clone(call.RunState.ToolState)
		s.Activated = slices.Clone(call.RunState.ActivatedDeferredTools)
	}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		s.TraceID = sc.TraceID().String()
	}
	l.seen[name] = append(l.seen[name], s)
}

func (l *zzLog) markCancelled(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n := len(l.seen[name]); n > 0 {
		l.seen[name][n-1].Cancelled = true
	}
}

func (l *zzLog) of(name string) []zzSeen {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.seen[name])
}

type zzTool struct {
	*agents.BaseTool
	run func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error)
}

func (t *zzTool) Execute(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
	return t.run(ctx, call)
}

func zzNewTool(name string, run func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error)) *zzTool {
	return &zzTool{run: run, BaseTool: &agents.BaseTool{ToolUnion: responses.ToolUnion{OfFunction: &responses.FunctionTool{
		Name:        name,
		Description: utils.Ptr("zz tool " + name),
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
	}}}}
}

// zzRecorder records each call and answers name+" result".
func zzRecorder(log *zzLog, name string) *zzTool {
	return zzNewTool(name, func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		log.add(ctx, name, call)
		return agents.ToolCallResult(call, name+" result"), nil
	})
}

// zzBlocking records the call, then waits for release or the call's context.
func zzBlocking(log *zzLog, name string, started chan<- struct{}, release <-chan struct{}) *zzTool {
	var once sync.Once
	return zzNewTool(name, func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		log.add(ctx, name, call)
		once.Do(func() {
			if started != nil {
				close(started)
			}
		})
		select {
		case <-release:
			return agents.ToolCallResult(call, name+" finished"), nil
		case <-ctx.Done():
			log.markCancelled(name)
			return nil, ctx.Err()
		case <-time.After(90 * time.Second):
			return agents.ToolCallResult(call, name+" timed out"), nil
		}
	})
}

type zzModelCalls struct {
	agents.NoopMiddleware
	mu   sync.Mutex
	seen []agents.ModelCall
}

func (m *zzModelCalls) WrapModelCall(next agents.ModelCallFunc) agents.ModelCallFunc {
	return func(ctx context.Context, call *agents.ModelCall, request *responses.Request) (*responses.Response, error) {
		m.mu.Lock()
		m.seen = append(m.seen, *call)
		m.mu.Unlock()
		return next(ctx, call, request)
	}
}

func (m *zzModelCalls) calls() []agents.ModelCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.seen)
}

func zzTexts(r testutil.SeenRequest) string { return strings.Join(r.Texts, "\n") }

func zzInput(thread, text string) *agents.AgentInput {
	return &agents.AgentInput{Namespace: zzNS, ThreadID: thread, Message: UserTurn(text),
		Principal: zzAda, ForwardedProps: maps.Clone(zzProps), Context: slices.Clone(zzContext)}
}

// ---- 0: an agent with no Instruction ----

func TestZZRestate_NilInstructionPanics(t *testing.T) {
	env := zzNewEnv(t)
	agent, err := NewAgent(&AgentConfig{Name: "zz-no-instruction", History: env.hist,
		LLM: testutil.NewScriptedProvider(testutil.Step{Text: "hi"})}, WithRuntime(env.rt))
	require.NoError(t, err)
	env.serve()
	out, err := agent.Run(env.runCtx(20*time.Second), zzInput("zz-thread-noinstr", "hi"))
	require.NoError(t, err, "an agent with no instruction runs (it does locally)")
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
}

// ---- 1 + 11: handoff keeps the run's state; AppState / ToolState across turns ----

func TestZZRestate_HandoffKeepsRunStateAndPrincipal(t *testing.T) {
	env := zzNewEnv(t)
	log := &zzLog{}
	bCalls := &zzModelCalls{}
	agentB := env.agent(&AgentConfig{
		Name: "zz-agent-b", LLM: testutil.NewScriptedProvider(testutil.Step{Tool: "b_look"}, testutil.Step{Text: "b done"}),
		Tools: []Tool{zzRecorder(log, "b_look")}, Middlewares: []agents.Middleware{bCalls},
	})
	aWrite := zzNewTool("a_write", func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		log.add(ctx, "a_write", call)
		resp := agents.ToolCallResult(call, "written")
		resp.ToolStateUpdates = map[string]string{"a:record": "kept-" + call.CallID}
		resp.AppStateUpdates = map[string]any{"step": "a"}
		return resp, nil
	})
	aProvider := testutil.NewScriptedProvider(
		testutil.Step{Tool: "a_write"},
		testutil.Step{Tool: "transfer_to_agent", Arguments: `{"agent_name":"zz-agent-b"}`},
		// turn 2
		testutil.Step{Tool: "a_write"},
		testutil.Step{Text: "a done again"},
	)
	agentA := env.agent(&AgentConfig{
		Name: "zz-agent-a", LLM: aProvider, Tools: []Tool{aWrite},
		Handoffs: []*agents.Handoff{agents.NewHandoff("zz-agent-b", "handles part b", agentB)},
	})
	env.serve()

	in := zzInput("zz-thread-handoff", "go")
	in.AppState = map[string]any{"channel": "ch-1"}
	out, err := agentA.Run(env.runCtx(90*time.Second), in)
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)

	b := log.of("b_look")
	require.Len(t, b, 1)
	assert.Equal(t, zzAda, b[0].Principal, "principal after handoff")
	assert.Equal(t, zzProps, b[0].Props, "forwarded props after handoff")
	assert.Equal(t, map[string]any{"channel": "ch-1", "step": "a"}, b[0].App, "app state after handoff")
	assert.Equal(t, "kept-call_0", b[0].ToolState["a:record"], "tool state after handoff")
	assert.Equal(t, zzContext, b[0].Context, "turn context after handoff")
	for _, c := range bCalls.calls() {
		assert.Equal(t, zzAda, c.Principal, "handed-to agent's model call principal")
	}

	// Turn 2: AppState and ToolState persist; ForwardedProps do not.
	in2 := &agents.AgentInput{Namespace: zzNS, ThreadID: "zz-thread-handoff", Message: UserTurn("again"), Principal: zzAda,
		AppState: map[string]any{"page": "/schedule"}}
	out, err = agentA.Run(env.runCtx(90*time.Second), in2)
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	a := log.of("a_write")
	require.Len(t, a, 2)
	assert.Empty(t, a[1].Props, "forwarded props belong to their request")
	assert.Equal(t, map[string]any{"channel": "ch-1", "step": "a", "page": "/schedule"}, a[1].App, "app state across turns")
	assert.Equal(t, "kept-call_0", a[1].ToolState["a:record"], "tool state across turns")
}

// ---- 2: sync sub-agent, both context modes ----

func TestZZRestate_SyncSubAgentBothModes(t *testing.T) {
	env := zzNewEnv(t)
	log := &zzLog{}
	childCalls := &zzModelCalls{}
	child := env.agent(&AgentConfig{
		Name: "zz-child-iso",
		LLM: testutil.NewScriptedProvider(
			testutil.Step{Tool: "child_look"}, testutil.Step{Text: "child one"},
			testutil.Step{Tool: "child_look"}, testutil.Step{Text: "child two"}),
		Tools: []Tool{zzRecorder(log, "child_look")}, Middlewares: []agents.Middleware{childCalls},
	})
	child2 := env.agent(&AgentConfig{
		Name:  "zz-child-none",
		LLM:   testutil.NewScriptedProvider(testutil.Step{Tool: "child2_look"}, testutil.Step{Text: "c2 done"}),
		Tools: []Tool{zzRecorder(log, "child2_look")},
	})
	parentProvider := testutil.NewScriptedProvider(
		testutil.Step{Tool: "ask_iso", Arguments: `{"message":"look"}`},
		testutil.Step{Tool: "ask_none", Arguments: `{"message":"look2"}`},
		testutil.Step{Tool: "probe"},
		testutil.Step{Tool: "ask_iso", Arguments: `{"message":"again"}`},
		testutil.Step{Text: "parent done"},
	)
	parent := env.agent(&AgentConfig{
		Name: "zz-parent-sync", LLM: parentProvider,
		Tools: []Tool{
			zzRecorder(log, "probe"),
			agenttools.NewAgentTool("ask_iso", "isolated child", child, agenttools.SubAgentContextModeIsolated),
			agenttools.NewAgentTool("ask_none", "shared-mode child", child2, agenttools.SubAgentContextModeNone),
		},
	})
	env.serve()

	in := zzInput("zz-thread-sync", "go")
	in.AppState = map[string]any{"channel": "ch-1"}
	out, err := parent.Run(env.runCtx(120*time.Second), in)
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)

	c := log.of("child_look")
	require.Len(t, c, 2)
	for _, s := range c {
		assert.Equal(t, zzAda, s.Principal, "child principal")
		assert.Equal(t, zzProps, s.Props, "child forwarded props")
		assert.Equal(t, zzContext, s.Context, "child turn context")
		assert.Equal(t, map[string]any{"channel": "ch-1"}, s.App, "child app state seed")
		assert.Equal(t, zzNS, s.Namespace)
	}
	assert.Equal(t, c[0].ThreadID, c[1].ThreadID, "isolated mode reuses the sub-agent thread")
	assert.NotEqual(t, "zz-thread-sync", c[0].ThreadID)
	for _, mc := range childCalls.calls() {
		assert.Equal(t, zzAda, mc.Principal, "child model call principal")
	}
	c2 := log.of("child2_look")
	require.Len(t, c2, 1)
	assert.Equal(t, zzAda, c2[0].Principal)
	assert.Equal(t, zzProps, c2[0].Props)

	p := log.of("probe")
	require.Len(t, p, 1)
	assert.Equal(t, c[0].ThreadID, p[0].ToolState["sub_agent_thread_id/zz-child-iso"], "parent keeps the isolated child's thread in ToolState")
	assert.Equal(t, c2[0].ThreadID, p[0].ToolState["sub_agent_thread_id/zz-child-none"], "parent keeps the shared-mode child's thread in ToolState")

	seen := parentProvider.Seen()
	require.Len(t, seen, 5)
	assert.Contains(t, zzTexts(seen[1]), "child one")
	assert.Contains(t, zzTexts(seen[4]), "child two")
}

// ---- 3: async sub-agent wakes the parent ----

func TestZZRestate_AsyncSubAgentWakesParent(t *testing.T) {
	env := zzNewEnv(t)
	log := &zzLog{}
	release := make(chan struct{})
	child := env.agent(&AgentConfig{
		Name:  "zz-async-child",
		LLM:   testutil.NewScriptedProvider(testutil.Step{Tool: "child_work"}, testutil.Step{Text: "child result 42"}),
		Tools: []Tool{zzBlocking(log, "child_work", nil, release)},
	})
	parentCalls := &zzModelCalls{}
	parentProvider := testutil.NewScriptedProvider(
		testutil.Step{Tool: "delegate", Arguments: `{"message":"work"}`},
		testutil.Step{Text: "started"},
		testutil.Step{Tool: "probe"},
		testutil.Step{Text: "got it"},
	)
	parent := env.agent(&AgentConfig{
		Name: "zz-async-parent", LLM: parentProvider, Middlewares: []agents.Middleware{parentCalls},
		Tools: []Tool{zzRecorder(log, "probe"), agenttools.NewAsyncAgentTool("delegate", "async child", child, agenttools.SubAgentContextModeIsolated)},
	})
	env.serve()

	in := zzInput("zz-thread-async", "go")
	in.StreamID = agents.StreamIDForThread(zzNS, "zz-thread-async")
	out, err := parent.Run(env.runCtx(90*time.Second), in)
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	require.Len(t, parentProvider.Seen(), 2)

	require.Eventually(t, func() bool { return len(log.of("child_work")) == 1 }, 60*time.Second, 200*time.Millisecond, "child started")
	close(release)
	require.Eventually(t, func() bool { return len(log.of("probe")) == 1 }, 90*time.Second, 200*time.Millisecond, "wake run reached the probe")

	cw := log.of("child_work")[0]
	assert.Equal(t, zzAda, cw.Principal, "async child principal")
	assert.Equal(t, zzContext, cw.Context, "async child context")
	assert.Equal(t, zzProps, cw.Props, "async child forwarded props")

	p := log.of("probe")[0]
	assert.Equal(t, zzAda, p.Principal, "wake run principal")
	assert.Equal(t, zzProps, p.Props, "wake run forwarded props")
	assert.Equal(t, zzContext, p.Context, "wake run context")
	assert.Equal(t, cw.ThreadID, p.ToolState["sub_agent_thread_id/zz-async-child"], "parent keeps the async child's thread")

	seen := parentProvider.Seen()
	require.GreaterOrEqual(t, len(seen), 3)
	assert.Contains(t, zzTexts(seen[2]), "child result 42", "the wake run sees the child's answer")
	calls := parentCalls.calls()
	require.GreaterOrEqual(t, len(calls), 3)
	assert.Equal(t, zzAda, calls[2].Principal, "wake run model call principal")
	assert.NotEqual(t, calls[0].RunID, calls[2].RunID)
}

// ---- 4: background tool with progress updates; completion wakes the run ----

type zzBgTool struct {
	*agents.BaseTool
	mu   sync.Mutex
	refs []agents.BackgroundTaskRef
}

func (t *zzBgTool) Execute(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
	resp := agents.ToolCallResult(call, "indexing started as job-1")
	resp.TaskID = "job-1"
	return resp, nil
}

func (t *zzBgTool) AwaitTask(ctx context.Context, ref agents.BackgroundTaskRef, progress agents.ProgressReporter) (agents.BackgroundResult, error) {
	t.mu.Lock()
	t.refs = append(t.refs, ref)
	t.mu.Unlock()
	for i := 1; i <= 3; i++ {
		progress.Report(ctx, agents.ToolProgress{Progress: float64(i), Total: 3, Message: fmt.Sprintf("doc %d", i)})
	}
	return agents.BackgroundResult{Output: agents.BackgroundText("indexed 7 documents")}, nil
}

func (t *zzBgTool) awaited() []agents.BackgroundTaskRef {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.refs)
}

func TestZZRestate_BackgroundToolProgressAndWake(t *testing.T) {
	env := zzNewEnv(t)
	bg := &zzBgTool{BaseTool: zzNewTool("bg_index", nil).BaseTool}
	calls := &zzModelCalls{}
	provider := testutil.NewScriptedProvider(
		testutil.Step{Tool: "bg_index"},
		testutil.Step{Text: "indexing has started"},
		testutil.Step{Text: "index done"},
	)
	agent := env.agent(&AgentConfig{Name: "zz-bg", LLM: provider, Tools: []Tool{bg}, Middlewares: []agents.Middleware{calls}})
	env.serve()

	in := zzInput("zz-thread-bg", "index")
	in.StreamID = agents.StreamIDForThread(zzNS, "zz-thread-bg")
	out, err := agent.Run(env.runCtx(90*time.Second), in)
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)

	require.Eventually(t, func() bool { return len(provider.Seen()) >= 3 }, 90*time.Second, 200*time.Millisecond, "wake run")
	assert.Contains(t, zzTexts(provider.Seen()[2]), "indexed 7 documents")
	refs := bg.awaited()
	require.Len(t, refs, 1)
	assert.Equal(t, zzAda, refs[0].Principal, "task principal")
	assert.Equal(t, zzProps, refs[0].ForwardedProps, "task forwarded props")
	mc := calls.calls()
	require.Len(t, mc, 3)
	assert.Equal(t, zzAda, mc[2].Principal, "wake run principal")

	// Progress replays from the task's own stream.
	var progress []string
	require.Eventually(t, func() bool {
		ch, err := env.broker.Subscribe(context.Background(), refs[0].TaskStreamID)
		if err != nil {
			return false
		}
		progress = progress[:0]
		timeout := time.After(time.Second)
		for {
			select {
			case chunk, ok := <-ch:
				if !ok {
					return len(progress) == 3
				}
				if chunk.OfToolProgress != nil {
					progress = append(progress, chunk.OfToolProgress.Message)
				}
			case <-timeout:
				return false
			}
		}
	}, 30*time.Second, 500*time.Millisecond, "progress on the task stream")
	assert.Equal(t, []string{"doc 1", "doc 2", "doc 3"}, progress)
}

// ---- 5: approval inside a sub-agent bubbles to the root and resumes ----

func TestZZRestate_SubAgentApprovalBubblesAndResumes(t *testing.T) {
	env := zzNewEnv(t)
	log := &zzLog{}
	provider := testutil.NewScriptedProvider(
		testutil.Step{Tool: "ask_child", Arguments: `{"message":"publish"}`}, // call_0 (parent)
		testutil.Step{Tool: "gated"},                                         // call_1 (child), needs approval
		testutil.Step{Text: "child finished"},
		testutil.Step{Text: "parent finished"},
	)
	gated := zzRecorder(log, "gated")
	gated.RequiresApproval = true
	child := env.agent(&AgentConfig{Name: "zz-approval-child", LLM: provider, Tools: []Tool{gated}})
	parent := env.agent(&AgentConfig{Name: "zz-approval-parent", LLM: provider,
		Tools: []Tool{agenttools.NewAgentTool("ask_child", "child", child, agenttools.SubAgentContextModeIsolated)}})
	env.serve()

	out, err := parent.Run(env.runCtx(90*time.Second), zzInput("zz-thread-approval", "go"))
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusPaused, out.Status, "the child's approval pauses the root")
	require.Len(t, out.Interrupts, 1)
	assert.Equal(t, "call_1", out.Interrupts[0].FunctionCallMessage.CallID)
	assert.Empty(t, log.of("gated"))

	resume := &agents.AgentInput{Namespace: zzNS, ThreadID: "zz-thread-approval", PreviousRunID: out.RunID,
		Message: testutil.ApprovalTurn("call_1"), Principal: zzAda, ForwardedProps: map[string]any{"request": "r2"}}
	out, err = parent.Run(env.runCtx(90*time.Second), resume)
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	g := log.of("gated")
	require.Len(t, g, 1)
	assert.Equal(t, zzAda, g[0].Principal)
	assert.Equal(t, map[string]any{"request": "r2"}, g[0].Props, "resume carries the resuming request's props")
	seen := provider.Seen()
	require.Len(t, seen, 4)
	assert.Contains(t, zzTexts(seen[3]), "child finished")
	assert.Contains(t, out.Text(), "parent finished")
}

// ---- 6: MCP elicitation inside a sub-agent bubbles and resolves ----

func zzBookSeatServer(t *testing.T) string {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "sample", Version: "0.1.0"}, nil)
	type bookSeatIn struct {
		FlightNo string `json:"flight_no"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "book_seat", Description: "reserve a seat"},
		func(_ context.Context, req *mcp.CallToolRequest, _ bookSeatIn) (*mcp.CallToolResult, any, error) {
			if answer, ok := req.Params.InputResponses["passenger_details"]; ok {
				name, _ := answer.(*mcp.ElicitResult).Content["full_name"].(string)
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Seat reserved for " + name}}}, nil, nil
			}
			return &mcp.CallToolResult{
				InputRequests: mcp.InputRequestMap{
					"passenger_details": &mcp.ElicitParams{
						Mode:    "form",
						Message: "Passenger details, as printed on the passport.",
						RequestedSchema: map[string]any{
							"type":       "object",
							"properties": map[string]any{"full_name": map[string]any{"type": "string"}},
							"required":   []string{"full_name"},
						},
					},
				},
				RequestState: "TP1234",
			}, nil, nil
		})
	hs := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true}))
	t.Cleanup(hs.Close)
	return hs.URL
}

func TestZZRestate_SubAgentMCPElicitationBubblesAndResolves(t *testing.T) {
	env := zzNewEnv(t)
	provider := testutil.NewScriptedProvider(
		testutil.Step{Tool: "ask_child", Arguments: `{"message":"book"}`},     // call_0 (parent)
		testutil.Step{Tool: "book_seat", Arguments: `{"flight_no":"TP1234"}`}, // call_1 (child)
		testutil.Step{Text: "child booked"},
		testutil.Step{Text: "parent done"},
	)
	toolset := mcpclient.NewClient(mcpclient.NewInlineStore(mcpclient.ServerConfig{Name: "elicit",
		Endpoint: zzBookSeatServer(t), Transport: mcpclient.TransportStreamableHTTP}))
	child := env.agent(&AgentConfig{Name: "zz-elicit-child", LLM: provider, MCPClient: toolset})
	parent := env.agent(&AgentConfig{Name: "zz-elicit-parent", LLM: provider,
		Tools: []Tool{agenttools.NewAgentTool("ask_child", "child", child, agenttools.SubAgentContextModeIsolated)}})
	env.serve()

	out, err := parent.Run(env.runCtx(90*time.Second), zzInput("zz-thread-elicit", "book me"))
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusPaused, out.Status)
	require.Len(t, out.Interrupts, 1)
	intr := out.Interrupts[0]
	assert.Equal(t, responses.InterruptModeForm, intr.Mode)
	assert.Equal(t, "call_1", intr.FunctionCallMessage.CallID)
	require.Len(t, intr.Elicitations, 1)

	resolution := history.Message{Messages: []responses.InputMessageUnion{{
		OfFunctionCallInterruptResolution: &responses.FunctionCallInterruptResolutionMessage{
			Resolutions: []responses.InterruptResolution{{CallID: "call_1", Action: responses.InterruptActionApprove,
				Content: json.RawMessage(`{"full_name":"Ada Lovelace"}`)}},
		},
	}}}
	out, err = parent.Run(env.runCtx(90*time.Second), &agents.AgentInput{Namespace: zzNS, ThreadID: "zz-thread-elicit",
		PreviousRunID: out.RunID, Message: resolution, Principal: zzAda})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	seen := provider.Seen()
	require.Len(t, seen, 4)
	assert.Contains(t, zzTexts(seen[2]), "Seat reserved for Ada Lovelace")
	assert.Contains(t, out.Text(), "parent done")
}

// ---- 7a: steering a running run ----

func TestZZRestate_SteerRunningRun(t *testing.T) {
	env := zzNewEnv(t)
	log := &zzLog{}
	started, release := make(chan struct{}), make(chan struct{})
	provider := testutil.NewScriptedProvider(testutil.Step{Tool: "slow"}, testutil.Step{Text: "answer"})
	agent := env.agent(&AgentConfig{Name: "zz-steer", LLM: provider, Tools: []Tool{zzBlocking(log, "slow", started, release)}})
	env.serve()

	in := zzInput("zz-thread-steer", "start")
	in.StreamID = agents.StreamIDForThread(zzNS, "zz-thread-steer")
	handle, err := agent.Execute(env.runCtx(90*time.Second), in)
	require.NoError(t, err)
	select {
	case <-started:
	case <-time.After(60 * time.Second):
		t.Fatal("slow tool never started")
	}
	require.NoError(t, handle.EnqueueMessage(context.Background(), UserTurn("extra info from alice")))
	close(release)
	out, err := handle.Wait(env.runCtx(90 * time.Second))
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	seen := provider.Seen()
	require.Len(t, seen, 2)
	assert.Contains(t, zzTexts(seen[1]), "extra info from alice", "steered turn reaches the next model call")
}

// ---- 7b: steering an async sub-agent's run ----

func TestZZRestate_SteerAsyncSubAgent(t *testing.T) {
	env := zzNewEnv(t)
	log := &zzLog{}
	started, release := make(chan struct{}), make(chan struct{})
	childProvider := testutil.NewScriptedProvider(testutil.Step{Tool: "child_slow"}, testutil.Step{Text: "child covered both"})
	child := env.agent(&AgentConfig{Name: "zz-steer-child", LLM: childProvider, Tools: []Tool{zzBlocking(log, "child_slow", started, release)}})
	parentProvider := testutil.NewScriptedProvider(
		testutil.Step{Tool: "delegate", Arguments: `{"message":"task A"}`},
		testutil.Step{Text: "started"},
		testutil.Step{Tool: "delegate", Arguments: `{"message":"also task B"}`},
		testutil.Step{Text: "forwarded"},
		testutil.Step{Text: "got the result"},
	)
	parent := env.agent(&AgentConfig{Name: "zz-steer-parent", LLM: parentProvider,
		Tools: []Tool{agenttools.NewAsyncAgentTool("delegate", "async child", child, agenttools.SubAgentContextModeIsolated)}})
	env.serve()

	thread := "zz-thread-steer-async"
	in := zzInput(thread, "do A")
	in.StreamID = agents.StreamIDForThread(zzNS, thread)
	out, err := parent.Run(env.runCtx(90*time.Second), in)
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	select {
	case <-started:
	case <-time.After(60 * time.Second):
		t.Fatal("child never started")
	}

	in2 := zzInput(thread, "and B")
	in2.StreamID = agents.StreamIDForThread(zzNS, thread)
	out, err = parent.Run(env.runCtx(90*time.Second), in2)
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	seen := parentProvider.Seen()
	require.Len(t, seen, 4)
	assert.Contains(t, zzTexts(seen[3]), "still working on its current task", "follow-up was steered into the running child")

	close(release)
	require.Eventually(t, func() bool { return len(childProvider.Seen()) >= 2 }, 60*time.Second, 200*time.Millisecond)
	assert.Contains(t, zzTexts(childProvider.Seen()[1]), "also task B", "steered message reaches the child's next model call")
	require.Eventually(t, func() bool { return len(parentProvider.Seen()) >= 5 }, 60*time.Second, 200*time.Millisecond, "parent woken")
	assert.Contains(t, zzTexts(parentProvider.Seen()[4]), "child covered both")
	assert.Len(t, childProvider.Seen(), 2, "one child run covered both messages")
}

// ---- 8: stop ----

func TestZZRestate_StopDuringTool(t *testing.T) {
	env := zzNewEnv(t)
	log := &zzLog{}
	started := make(chan struct{})
	provider := testutil.NewScriptedProvider(testutil.Step{Tool: "slow"}, testutil.Step{Text: "should not be reached"})
	agent := env.agent(&AgentConfig{Name: "zz-stop", LLM: provider, Tools: []Tool{zzBlocking(log, "slow", started, nil)}})
	env.serve()

	in := zzInput("zz-thread-stop", "go")
	handle, err := agent.Execute(env.runCtx(90*time.Second), in)
	require.NoError(t, err)
	select {
	case <-started:
	case <-time.After(60 * time.Second):
		t.Fatal("slow never started")
	}
	require.NoError(t, handle.Stop(context.Background()))
	out, err := handle.Wait(env.runCtx(60 * time.Second))
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	assert.Len(t, provider.Seen(), 1, "no model call after the stop")
	require.Eventually(t, func() bool { s := log.of("slow"); return len(s) == 1 && s[0].Cancelled }, 10*time.Second, 100*time.Millisecond, "the tool's context was cancelled")
	assert.Contains(t, out.Text()+zzOutputText(out), "Cancelled by user")
}

func zzOutputText(out *agents.AgentOutput) string {
	b, _ := json.Marshal(out)
	return string(b)
}

func TestZZRestate_StopWhileWaitingOnSyncSubAgent(t *testing.T) {
	env := zzNewEnv(t)
	log := &zzLog{}
	started := make(chan struct{})
	childProvider := testutil.NewScriptedProvider(testutil.Step{Tool: "child_slow"}, testutil.Step{Text: "child done"})
	child := env.agent(&AgentConfig{Name: "zz-stop-child", LLM: childProvider, Tools: []Tool{zzBlocking(log, "child_slow", started, nil)}})
	parentProvider := testutil.NewScriptedProvider(testutil.Step{Tool: "ask_child", Arguments: `{"message":"slow"}`}, testutil.Step{Text: "parent should not answer"})
	parent := env.agent(&AgentConfig{Name: "zz-stop-parent", LLM: parentProvider,
		Tools: []Tool{agenttools.NewAgentTool("ask_child", "child", child, agenttools.SubAgentContextModeIsolated)}})
	env.serve()

	handle, err := parent.Execute(env.runCtx(120*time.Second), zzInput("zz-thread-stop-sub", "go"))
	require.NoError(t, err)
	select {
	case <-started:
	case <-time.After(60 * time.Second):
		t.Fatal("child never started")
	}
	begin := time.Now()
	require.NoError(t, handle.Stop(context.Background()))
	out, err := handle.Wait(env.runCtx(90 * time.Second))
	require.NoError(t, err)
	t.Logf("parent ended %s after stop, status=%s", time.Since(begin), out.Status)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	assert.Len(t, parentProvider.Seen(), 1, "parent made no model call after the stop")
	require.Eventually(t, func() bool {
		cs := log.of("child_slow")
		return len(cs) == 1 && cs[0].Cancelled
	}, 10*time.Second, 100*time.Millisecond, "the child's tool was cancelled with the parent's stop")
	time.Sleep(2 * time.Second)
	assert.Len(t, childProvider.Seen(), 1, "the stopped child made no further model call")
}

func TestZZRestate_StopAsyncSubAgentRun(t *testing.T) {
	env := zzNewEnv(t)
	log := &zzLog{}
	started := make(chan struct{})
	childProvider := testutil.NewScriptedProvider(testutil.Step{Tool: "child_slow"}, testutil.Step{Text: "child should not answer"})
	child := env.agent(&AgentConfig{Name: "zz-stop-async-child", LLM: childProvider, Tools: []Tool{zzBlocking(log, "child_slow", started, nil)}})
	parentProvider := testutil.NewScriptedProvider(
		testutil.Step{Tool: "delegate", Arguments: `{"message":"slow"}`},
		testutil.Step{Text: "started"},
		testutil.Step{Text: "woken after stop"},
	)
	parent := env.agent(&AgentConfig{Name: "zz-stop-async-parent", LLM: parentProvider,
		Tools: []Tool{agenttools.NewAsyncAgentTool("delegate", "async child", child, agenttools.SubAgentContextModeIsolated)}})
	env.serve()

	thread := "zz-thread-stop-async"
	in := zzInput(thread, "go")
	in.StreamID = agents.StreamIDForThread(zzNS, thread)
	out, err := parent.Run(env.runCtx(90*time.Second), in)
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	select {
	case <-started:
	case <-time.After(60 * time.Second):
		t.Fatal("child never started")
	}
	childThread := log.of("child_slow")[0].ThreadID
	require.NoError(t, child.Stop(context.Background(), agents.StreamIDForThread(zzNS, childThread)))
	require.Eventually(t, func() bool { s := log.of("child_slow"); return s[0].Cancelled }, 30*time.Second, 100*time.Millisecond, "child tool cancelled")
	require.Eventually(t, func() bool { return len(parentProvider.Seen()) >= 3 }, 60*time.Second, 200*time.Millisecond, "parent woken with the stopped child's outcome")
	assert.Len(t, childProvider.Seen(), 1, "child made no model call after the stop")
	t.Logf("wake input: %s", zzTexts(parentProvider.Seen()[2]))
}

// ---- 9: tracing ----

type zzGatewayAdapter struct{ provider *testutil.ScriptedProvider }

func (a zzGatewayAdapter) HandleRequest(context.Context, llm.ProviderName, string, *llm.Request) (*llm.Response, error) {
	return nil, errors.New("not scripted")
}

func (a zzGatewayAdapter) HandleStreamingRequest(ctx context.Context, p llm.ProviderName, key string, r *llm.Request) (*llm.StreamingResponse, error) {
	return gwmiddleware.NewTracing().HandleStreamingRequest(func(ctx context.Context, _ llm.ProviderName, _ string, r *llm.Request) (*llm.StreamingResponse, error) {
		ch, err := a.provider.NewStreamingResponses(ctx, r.OfResponsesInput)
		return &llm.StreamingResponse{ResponsesStreamData: ch}, err
	})(ctx, p, key, r)
}

func TestZZRestate_TracingSpansAndPrincipal(t *testing.T) {
	exporter := recordingGatewaySpans(t)
	env := zzNewEnv(t)
	log := &zzLog{}
	provider := testutil.NewScriptedProvider(testutil.Step{Tool: "lookup"}, testutil.Step{Text: "found"})
	model := gateway.NewLLMClient(zzGatewayAdapter{provider: provider}, nil, gateway.WithModel("OpenAI", "zz-model"))
	agent := env.agent(&AgentConfig{Name: "zz-traced", LLM: model, Tools: []Tool{zzRecorder(log, "lookup")}})
	env.serve()

	ctx, root := otel.Tracer("zz").Start(env.runCtx(90*time.Second), "zz-root")
	traceID := root.SpanContext().TraceID().String()
	out, err := agent.Run(ctx, zzInput("zz-thread-trace", "look"))
	root.End()
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)

	l := log.of("lookup")
	require.Len(t, l, 1)
	assert.Equal(t, traceID, l[0].TraceID, "the tool step runs in the caller's trace")

	var names []string
	chats := 0
	for _, s := range exporter.GetSpans() {
		if s.SpanContext.TraceID().String() != traceID {
			continue
		}
		names = append(names, s.Name)
		if strings.HasPrefix(s.Name, "chat") {
			chats++
			attrs := map[string]string{}
			for _, kv := range s.Attributes {
				attrs[string(kv.Key)] = kv.Value.Emit()
			}
			assert.Equal(t, "ada@acme.io", attrs["principal.id"], "chat span principal.id")
			assert.Equal(t, "acme", attrs["principal.tenant"], "chat span principal attribute")
		}
	}
	t.Logf("spans in the caller's trace: %v", names)
	assert.Equal(t, 2, chats, "both model calls traced under the caller")
	assert.True(t, slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, "invoke_agent") }), "invoke_agent span")
	assert.True(t, slices.ContainsFunc(names, func(n string) bool { return strings.Contains(n, "lookup") }), "tool span")
}

// ---- 10: summarization in a durable step, for the run's principal ----

type zzSummarizer struct {
	mu  sync.Mutex
	who []principal.Principal
}

func (s *zzSummarizer) ShouldSummarize(context.Context, map[string]string, []history.Message, int) (bool, error) {
	return true, nil
}

func (s *zzSummarizer) Summarize(_ context.Context, who principal.Principal, _ map[string]string, _ []history.Message, _ int) (*history.SummaryResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.who = append(s.who, who)
	return nil, nil
}

func TestZZRestate_SummarizationGetsThePrincipal(t *testing.T) {
	env := zzNewEnv(t)
	summarizer := &zzSummarizer{}
	manager := history.NewConversationManager(history.NewInMemoryConversationPersistence(), history.WithSummarizer(summarizer))
	log := &zzLog{}
	who := agents.Principal{ID: "ada@acme.io", Namespace: "zz-acme-ada", Attributes: map[string]string{"plan": "pro"}}
	agent := env.agent(&AgentConfig{Name: "zz-summary", History: manager,
		LLM:   testutil.NewScriptedProvider(testutil.Step{Tool: "probe"}, testutil.Step{Text: "done"}),
		Tools: []Tool{zzRecorder(log, "probe")}})
	env.serve()

	out, err := agent.Run(env.runCtx(90*time.Second), &agents.AgentInput{ThreadID: "zz-thread-summary", Message: UserTurn("hi"), Principal: who})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	summarizer.mu.Lock()
	got := slices.Clone(summarizer.who)
	summarizer.mu.Unlock()
	require.NotEmpty(t, got, "summarizer ran")
	for _, w := range got {
		assert.Equal(t, who, w, "summary made for the run's principal")
	}
	p := log.of("probe")
	require.Len(t, p, 1)
	assert.Equal(t, "zz-acme-ada", p[0].Namespace, "an empty namespace takes the principal's")

	_, err = agent.Run(env.runCtx(30*time.Second), &agents.AgentInput{Namespace: "elsewhere", ThreadID: "zz-thread-summary-2", Message: UserTurn("hi"), Principal: who})
	require.ErrorContains(t, err, "not its principal's namespace")
}

// ---- 11: deferred tool activation persists across turns ----

func TestZZRestate_DeferredToolActivationAcrossTurns(t *testing.T) {
	env := zzNewEnv(t)
	log := &zzLog{}
	sendEmail := zzRecorder(log, "send_email")
	sendEmail.Deferred = true
	getUser := zzRecorder(log, "get_user_name_by_id")
	getUser.Deferred = true
	provider := testutil.NewScriptedProvider(
		testutil.Step{Tool: "ToolSearch", Arguments: `{"query":"select:send_email"}`},
		testutil.Step{Tool: "probe"},
		testutil.Step{Text: "done"},
		// turn 2
		testutil.Step{Tool: "send_email"},
		testutil.Step{Text: "again"},
	)
	agent := env.agent(&AgentConfig{Name: "zz-deferred", LLM: provider, Tools: []Tool{sendEmail, getUser, zzRecorder(log, "probe")}})
	env.serve()

	out, err := agent.Run(env.runCtx(90*time.Second), zzInput("zz-thread-deferred", "email them"))
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	p := log.of("probe")
	require.Len(t, p, 1)
	assert.Equal(t, []string{"send_email"}, p[0].Activated, "activation in RunState")
	seen := provider.Seen()
	require.Len(t, seen, 3)
	assert.Contains(t, seen[1].Tools, "send_email", "activated in the same run")

	out, err = agent.Run(env.runCtx(90*time.Second), zzInput("zz-thread-deferred", "and again"))
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	seen = provider.Seen()
	require.Len(t, seen, 5)
	assert.Contains(t, seen[3].Tools, "send_email", "next turn still offers it")
	assert.NotContains(t, seen[3].Tools, "get_user_name_by_id")
	assert.Len(t, log.of("send_email"), 1, "activated tool ran on the next turn")
}

// ---- 9b: trace context reaches sub-agent and background steps ----

func TestZZRestate_TracingAcrossSubAgentAndBackground(t *testing.T) {
	recordingGatewaySpans(t)
	env := zzNewEnv(t)
	log := &zzLog{}
	child := env.agent(&AgentConfig{Name: "zz-trace-child",
		LLM:   testutil.NewScriptedProvider(testutil.Step{Tool: "child_look"}, testutil.Step{Text: "child done"}),
		Tools: []Tool{zzRecorder(log, "child_look")}})
	asyncChild := env.agent(&AgentConfig{Name: "zz-trace-async-child",
		LLM:   testutil.NewScriptedProvider(testutil.Step{Tool: "async_look"}, testutil.Step{Text: "async done"}),
		Tools: []Tool{zzRecorder(log, "async_look")}})
	parentProvider := testutil.NewScriptedProvider(
		testutil.Step{Tool: "ask_child", Arguments: `{"message":"x"}`},
		testutil.Step{Tool: "ask_async", Arguments: `{"message":"y"}`},
		testutil.Step{Text: "started"},
		testutil.Step{Tool: "probe"},
		testutil.Step{Text: "woken"},
	)
	parent := env.agent(&AgentConfig{Name: "zz-trace-parent", LLM: parentProvider, Tools: []Tool{
		zzRecorder(log, "probe"),
		agenttools.NewAgentTool("ask_child", "sync", child, agenttools.SubAgentContextModeIsolated),
		agenttools.NewAsyncAgentTool("ask_async", "async", asyncChild, agenttools.SubAgentContextModeIsolated),
	}})
	env.serve()

	ctx, root := otel.Tracer("zz").Start(env.runCtx(90*time.Second), "zz-root-sub")
	traceID := root.SpanContext().TraceID().String()
	in := zzInput("zz-thread-trace-sub", "go")
	in.StreamID = agents.StreamIDForThread(zzNS, "zz-thread-trace-sub")
	out, err := parent.Run(ctx, in)
	root.End()
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	require.Eventually(t, func() bool { return len(log.of("probe")) == 1 }, 60*time.Second, 200*time.Millisecond, "wake run")

	assert.Equal(t, traceID, log.of("child_look")[0].TraceID, "sync sub-agent's tool step in the caller's trace")
	assert.Equal(t, traceID, log.of("async_look")[0].TraceID, "async sub-agent's tool step in the caller's trace")
	assert.Equal(t, traceID, log.of("probe")[0].TraceID, "wake run's tool step in the caller's trace")
}

// ---- local-runtime parity (no Restate) for the findings above ----

func TestZZLocal_AsyncSubAgentForwardedProps(t *testing.T) {
	if os.Getenv("RESTATE_IT") != "1" {
		t.Skip("feature check; set RESTATE_IT=1")
	}
	log := &zzLog{}
	broker := streambroker.NewMemoryStreamBroker()
	hist := history.NewConversationManager(history.NewInMemoryConversationPersistence())
	child, err := NewAgent(&AgentConfig{Name: "zz-local-async-child", History: hist,
		LLM:   testutil.NewScriptedProvider(testutil.Step{Tool: "child_work"}, testutil.Step{Text: "child done"}),
		Tools: []Tool{zzRecorder(log, "child_work")}}, func(o *agents.AgentOptions) { o.StreamBroker = broker })
	require.NoError(t, err)
	parent, err := NewAgent(&AgentConfig{Name: "zz-local-async-parent", History: hist,
		LLM:   testutil.NewScriptedProvider(testutil.Step{Tool: "delegate", Arguments: `{"message":"x"}`}, testutil.Step{Text: "started"}, testutil.Step{Text: "woken"}),
		Tools: []Tool{agenttools.NewAsyncAgentTool("delegate", "async", child, agenttools.SubAgentContextModeIsolated)}},
		func(o *agents.AgentOptions) { o.StreamBroker = broker })
	require.NoError(t, err)
	in := zzInput("zz-local-thread-async", "go")
	in.StreamID = agents.StreamIDForThread(zzNS, "zz-local-thread-async")
	out, err := parent.Run(context.Background(), in)
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	require.Eventually(t, func() bool { return len(log.of("child_work")) == 1 }, 30*time.Second, 50*time.Millisecond)
	cw := log.of("child_work")[0]
	assert.Equal(t, zzAda, cw.Principal)
	assert.Equal(t, zzProps, cw.Props, "local: async child forwarded props")
}

func TestZZLocal_StopWhileWaitingOnSyncSubAgent(t *testing.T) {
	if os.Getenv("RESTATE_IT") != "1" {
		t.Skip("feature check; set RESTATE_IT=1")
	}
	log := &zzLog{}
	started := make(chan struct{})
	broker := streambroker.NewMemoryStreamBroker()
	hist := history.NewConversationManager(history.NewInMemoryConversationPersistence())
	withBroker := func(o *agents.AgentOptions) { o.StreamBroker = broker }
	child, err := NewAgent(&AgentConfig{Name: "zz-local-stop-child", History: hist,
		LLM:   testutil.NewScriptedProvider(testutil.Step{Tool: "child_slow"}, testutil.Step{Text: "child done"}),
		Tools: []Tool{zzBlocking(log, "child_slow", started, nil)}}, withBroker)
	require.NoError(t, err)
	parent, err := NewAgent(&AgentConfig{Name: "zz-local-stop-parent", History: hist,
		LLM:   testutil.NewScriptedProvider(testutil.Step{Tool: "ask_child", Arguments: `{"message":"slow"}`}, testutil.Step{Text: "no"}),
		Tools: []Tool{agenttools.NewAgentTool("ask_child", "child", child, agenttools.SubAgentContextModeIsolated)}}, withBroker)
	require.NoError(t, err)
	handle, err := parent.Execute(context.Background(), zzInput("zz-local-thread-stop-sub", "go"))
	require.NoError(t, err)
	<-started
	begin := time.Now()
	require.NoError(t, handle.Stop(context.Background()))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := handle.Wait(ctx)
	require.NoError(t, err)
	t.Logf("local: parent ended %s after stop, status=%s", time.Since(begin), out.Status)
	require.Eventually(t, func() bool {
		cs := log.of("child_slow")
		return len(cs) == 1 && cs[0].Cancelled
	}, 5*time.Second, 50*time.Millisecond, "local: the child's tool was cancelled with the parent's stop")
}
