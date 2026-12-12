//go:build featurecheck

package temporal_runtime

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/prompts"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 1. Handoff under Temporal: the specialist runs on its own activities and the
// run keeps its principal, AppState, ToolState, props and context.
func TestFeatureCheck_HandoffPreservesRunState(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	h := fcHistory()
	stamp := fcNewTool("stamp", func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		r := fcText(call, "stamped")
		r.AppStateUpdates = map[string]any{"stamped": "yes"}
		r.ToolStateUpdates = map[string]string{"fc/stamp": "v1"}
		return r, nil
	})
	inspect := fcNewTool("inspect", nil)
	rootLLM := fcNewLLM("root", fcStep{Tool: "stamp"}, fcStep{Tool: "transfer_to_agent", Args: `{"agent_name":"Specialist"}`})
	specLLM := fcNewLLM("spec", fcStep{Tool: "inspect"}, fcStep{Text: "specialist done"})

	specOpts := &agents.AgentOptions{Name: "Specialist", LLM: specLLM, Instruction: prompts.New("spec"), Tools: []agents.Tool{inspect}, History: h}
	specAgent := agents.NewAgent(specOpts)
	rootOpts := &agents.AgentOptions{Name: "Root", LLM: rootLLM, Instruction: prompts.New("root"), Tools: []agents.Tool{stamp}, History: h,
		Handoffs: []*agents.Handoff{agents.NewHandoff("Specialist", "handles it", specAgent)}}
	agents.NewAgent(rootOpts)

	ctxItems := []agents.ContextItem{{Description: "page", Value: "/home"}}
	out, err := fcRun(t, fcEnv(t, broker, rootOpts, specOpts), "Root", &agents.AgentInput{
		ThreadID: "th-handoff", StreamID: "s-handoff", Principal: fcWho,
		AppState: map[string]any{"seed": "s"}, ForwardedProps: map[string]any{"fp": "x"}, Context: ctxItems,
		Message: fcUser("hi"),
	})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	assert.Contains(t, out.Text(), "specialist done")

	require.Len(t, inspect.Calls(), 1)
	call := inspect.Calls()[0]
	assert.Equal(t, "Specialist", call.AgentName)
	assert.Equal(t, fcWho, call.Principal)
	assert.Equal(t, "acme", call.Namespace, "namespace settled from the principal")
	assert.Equal(t, "s", call.AppState["seed"])
	assert.Equal(t, "yes", call.AppState["stamped"])
	assert.Equal(t, "v1", call.ToolState("fc/stamp"))
	assert.Equal(t, "x", call.ForwardedProps["fp"])
	assert.Equal(t, ctxItems, call.Context)

	for _, s := range append(rootLLM.Seen(), specLLM.Seen()...) {
		assert.Equal(t, fcWho, s.Principal, "every model call is bound to the run's principal")
	}
	require.Len(t, specLLM.Seen(), 2)
	assert.Contains(t, specLLM.Seen()[0].joined(), "<context>")

	state := fcThreadState(t, h, "acme", "th-handoff")
	assert.Equal(t, "yes", state.AppState["stamped"])
	assert.Equal(t, "s", state.AppState["seed"])
	assert.Equal(t, "v1", state.RunState.ToolState["fc/stamp"])
	assert.Equal(t, "Specialist", state.RunState.LastAgentName)
}

// A namespace that is not the principal's is refused under Temporal too.
func TestFeatureCheck_PrincipalNamespaceMismatchRefused(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	rootLLM := fcNewLLM("root", fcStep{Text: "never"})
	rootOpts := &agents.AgentOptions{Name: "Root", LLM: rootLLM, Instruction: prompts.New("root"), History: fcHistory()}
	agents.NewAgent(rootOpts)
	_, err := fcRun(t, fcEnv(t, broker, rootOpts), "Root", &agents.AgentInput{
		Namespace: "other", ThreadID: "th-ns", StreamID: "s-ns", Principal: fcWho, Message: fcUser("hi"),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not its principal's namespace")
	assert.Empty(t, rootLLM.Seen())
}

// 2. Sync sub-agent, both context modes: the child gets the principal, props
// and context; the parent records the child's thread in ToolState; the next
// turn continues the same child thread.
func TestFeatureCheck_SyncSubAgent(t *testing.T) {
	for _, mode := range []agents.SubAgentContextMode{agents.SubAgentContextModeNone, agents.SubAgentContextModeIsolated} {
		t.Run(string(mode), func(t *testing.T) {
			broker := streambroker.NewMemoryStreamBroker()
			h := fcHistory()
			inspect := fcNewTool("inspect", nil)
			childLLM := fcNewLLM("child", fcStep{Tool: "inspect"}, fcStep{Text: "child answer 1"}, fcStep{Text: "child answer 2"})
			child := agents.NewAgent(&agents.AgentOptions{Name: "Child", LLM: childLLM, Instruction: prompts.New("child"),
				Tools: []agents.Tool{inspect}, History: fcHistory(), StreamBroker: broker})

			second := fcStep{Tool: "research", Args: `{"message":"q2"}`}
			if mode == agents.SubAgentContextModeNone {
				second.ArgsFn = func(seen fcSeen) string {
					return fmt.Sprintf(`{"message":"q2","thread_id":%q}`, fcLastThreadID(seen))
				}
			}
			parentLLM := fcNewLLM("parent",
				fcStep{Tool: "research", Args: `{"message":"q1"}`}, fcStep{Text: "p1"},
				second, fcStep{Text: "p2"})
			parentOpts := &agents.AgentOptions{Name: "Parent", LLM: parentLLM, Instruction: prompts.New("parent"), History: h,
				Tools: []agents.Tool{agents.NewAgentTool("research", "researches", child, mode)}}
			agents.NewAgent(parentOpts)

			ctxItems := []agents.ContextItem{{Description: "page", Value: "/docs"}}
			in := func(text string) *agents.AgentInput {
				return &agents.AgentInput{ThreadID: "th-sub", StreamID: "s-sub", Principal: fcWho,
					ForwardedProps: map[string]any{"fp": "x"}, Context: ctxItems, Message: fcUser(text)}
			}
			out, err := fcRun(t, fcEnv(t, broker, parentOpts), "Parent", in("go"))
			require.NoError(t, err)
			require.Equal(t, agentstate.RunStatusCompleted, out.Status)

			require.Len(t, inspect.Calls(), 1)
			call := inspect.Calls()[0]
			assert.Equal(t, fcWho, call.Principal)
			assert.Equal(t, "acme", call.Namespace)
			assert.Equal(t, "x", call.ForwardedProps["fp"], "the child gets the request's forwarded props")
			assert.Equal(t, ctxItems, call.Context, "the child gets the turn context")
			childThread := call.ThreadID
			require.NotEqual(t, "th-sub", childThread)
			assert.Contains(t, childLLM.Seen()[0].joined(), "<context>", "the child's model sees the context block")
			for _, s := range childLLM.Seen() {
				assert.Equal(t, fcWho, s.Principal)
			}
			assert.Contains(t, parentLLM.Seen()[1].joined(), "child answer 1")

			state := fcThreadState(t, h, "acme", "th-sub")
			assert.Equal(t, childThread, state.RunState.ToolState["sub_agent_thread_id/Child"], "the parent records the child's thread")

			out, err = fcRun(t, fcEnv(t, broker, parentOpts), "Parent", in("again"))
			require.NoError(t, err)
			require.Equal(t, agentstate.RunStatusCompleted, out.Status)
			require.Len(t, childLLM.Seen(), 3)
			assert.Contains(t, childLLM.Seen()[2].joined(), "q1", "the second call continues the same child thread")
			assert.Contains(t, childLLM.Seen()[2].joined(), "q2")
			assert.Contains(t, parentLLM.Seen()[3].joined(), "child answer 2")
			state = fcThreadState(t, h, "acme", "th-sub")
			assert.Equal(t, childThread, state.RunState.ToolState["sub_agent_thread_id/Child"])
		})
	}
}

// 11. Deferred-tool activation, AppState and ToolState persist across turns.
func TestFeatureCheck_DeferredToolsAndStatePersistAcrossTurns(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	h := fcHistory()
	secret := fcNewTool("secret_tool", nil)
	secret.Deferred = true
	stamp := fcNewTool("stamp", func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		r := fcText(call, "stamped")
		r.AppStateUpdates = map[string]any{"stamped": "yes"}
		r.ToolStateUpdates = map[string]string{"fc/stamp": "v1"}
		return r, nil
	})
	inspect := fcNewTool("inspect", nil)
	rootLLM := fcNewLLM("root",
		fcStep{Tool: "ToolSearch", Args: `{"query":"select:secret_tool"}`}, fcStep{Tool: "secret_tool"}, fcStep{Tool: "stamp"}, fcStep{Text: "done1"},
		fcStep{Tool: "inspect"}, fcStep{Text: "done2"})
	rootOpts := &agents.AgentOptions{Name: "Root", LLM: rootLLM, Instruction: prompts.New("root"), History: h,
		Tools: []agents.Tool{secret, stamp, inspect}}
	agents.NewAgent(rootOpts)

	out, err := fcRun(t, fcEnv(t, broker, rootOpts), "Root", &agents.AgentInput{ThreadID: "th-persist", StreamID: "s-persist",
		Principal: fcWho, AppState: map[string]any{"seed": "s"}, Message: fcUser("one")})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	seen := rootLLM.Seen()
	assert.NotContains(t, seen[0].Tools, "secret_tool")
	assert.Contains(t, seen[1].Tools, "secret_tool", "activated from the next call")
	assert.Len(t, secret.Calls(), 1)

	out, err = fcRun(t, fcEnv(t, broker, rootOpts), "Root", &agents.AgentInput{ThreadID: "th-persist", StreamID: "s-persist",
		Principal: fcWho, AppState: map[string]any{"turn": "2"}, Message: fcUser("two")})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	seen = rootLLM.Seen()
	require.Len(t, seen, 6)
	assert.Contains(t, seen[4].Tools, "secret_tool", "activation persists into the next turn")

	require.Len(t, inspect.Calls(), 1)
	call := inspect.Calls()[0]
	assert.Equal(t, "yes", call.AppState["stamped"], "AppState persists across turns")
	assert.Equal(t, "s", call.AppState["seed"])
	assert.Equal(t, "2", call.AppState["turn"], "the new turn's AppState lies over the saved")
	assert.Equal(t, "v1", call.ToolState("fc/stamp"), "ToolState persists across turns")
	require.NotNil(t, call.RunState)
	assert.Contains(t, call.RunState.ActivatedDeferredTools, "secret_tool")
}

// 7. A message enqueued into a running run is folded into its next model call.
func TestFeatureCheck_SteeringFoldsIntoRunningRun(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	steer := fcNewTool("busy", func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		// The user sends a follow-up while the tool works.
		require.NoError(t, broker.EnqueueMessage(ctx, call.StreamID, fcUser("STEERED follow-up")))
		return fcText(call, "busy ok"), nil
	})
	rootLLM := fcNewLLM("root", fcStep{Tool: "busy"}, fcStep{Text: "answered"})
	rootOpts := &agents.AgentOptions{Name: "Root", LLM: rootLLM, Instruction: prompts.New("root"), History: fcHistory(), Tools: []agents.Tool{steer}}
	agents.NewAgent(rootOpts)

	out, err := fcRun(t, fcEnv(t, broker, rootOpts), "Root", &agents.AgentInput{ThreadID: "th-steer", StreamID: "s-steer", Principal: fcWho, Message: fcUser("start")})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	seen := rootLLM.Seen()
	require.Len(t, seen, 2)
	assert.Contains(t, seen[1].joined(), "STEERED follow-up")
}

// 8. Stopping a run while a tool is running cancels the tool and completes the
// run with the cancellation notice.
func TestFeatureCheck_StopWhileToolRunning(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	started := make(chan struct{})
	cancelled := make(chan struct{})
	slow := fcNewTool("slow", func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		close(started)
		select {
		case <-ctx.Done():
			close(cancelled)
			return nil, ctx.Err()
		case <-time.After(20 * time.Second):
			return fcText(call, "slow finished"), nil
		}
	})
	rootLLM := fcNewLLM("root", fcStep{Tool: "slow"}, fcStep{Text: "should not be called"})
	rootOpts := &agents.AgentOptions{Name: "Root", LLM: rootLLM, Instruction: prompts.New("root"), History: fcHistory(), Tools: []agents.Tool{slow}}
	agents.NewAgent(rootOpts)

	go func() {
		<-started
		_ = broker.Stop(context.Background(), "s-stop")
	}()
	out, err := fcRun(t, fcEnv(t, broker, rootOpts), "Root", &agents.AgentInput{ThreadID: "th-stop", StreamID: "s-stop", Principal: fcWho, Message: fcUser("start")})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the running tool's context was not cancelled")
	}
	assert.Len(t, rootLLM.Seen(), 1, "no model call after the stop")
	text := fcOutputText(out)
	assert.Contains(t, text, "Cancelled by user")
	assert.Contains(t, text, "stopped by the user while this tool was running")
}

// 8b. Stopping a run while it waits on a sync sub-agent ends the parent run
// and stops the child's run.
func TestFeatureCheck_StopWhileSyncSubAgentRunning(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	started := make(chan struct{})
	childCancelled := make(chan struct{})
	release := make(chan struct{})
	childTool := fcNewTool("child_slow", func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		close(started)
		select {
		case <-ctx.Done():
			close(childCancelled)
			return nil, ctx.Err()
		case <-release:
			return fcText(call, "child slow finished"), nil
		}
	})
	childLLM := fcNewLLM("child", fcStep{Tool: "child_slow"}, fcStep{Text: "child done"})
	child := agents.NewAgent(&agents.AgentOptions{Name: "Child", LLM: childLLM, Instruction: prompts.New("child"),
		Tools: []agents.Tool{childTool}, History: fcHistory(), StreamBroker: broker})
	parentLLM := fcNewLLM("parent", fcStep{Tool: "research", Args: `{"message":"q"}`}, fcStep{Text: "should not be called"})
	parentOpts := &agents.AgentOptions{Name: "Parent", LLM: parentLLM, Instruction: prompts.New("parent"), History: fcHistory(),
		Tools: []agents.Tool{agents.NewAgentTool("research", "researches", child, agents.SubAgentContextModeIsolated)}}
	agents.NewAgent(parentOpts)

	go func() {
		<-started
		_ = broker.Stop(context.Background(), "s-stop-sub")
	}()
	defer close(release)
	begin := time.Now()
	out, err := fcRun(t, fcEnv(t, broker, parentOpts), "Parent", &agents.AgentInput{ThreadID: "th-stop-sub", StreamID: "s-stop-sub", Principal: fcWho, Message: fcUser("start")})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	assert.Contains(t, fcOutputText(out), "Cancelled by user")
	assert.Len(t, parentLLM.Seen(), 1)
	t.Logf("parent stopped after %s", time.Since(begin))
	select {
	case <-childCancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("the child's run was not stopped when the parent was (its tool still running)")
	}
	time.Sleep(200 * time.Millisecond)
	assert.Len(t, childLLM.Seen(), 1, "the stopped child made no further model call")
}

func fcOutputText(out *agents.AgentOutput) string {
	var b strings.Builder
	for _, m := range out.Output {
		switch {
		case m.OfFunctionCallOutput != nil && m.OfFunctionCallOutput.Output.OfString != nil:
			b.WriteString(*m.OfFunctionCallOutput.Output.OfString + "\n")
		case m.OfInputMessage != nil:
			for _, c := range m.OfInputMessage.Content {
				if c.OfOutputText != nil {
					b.WriteString(c.OfOutputText.Text + "\n")
				}
				if c.OfInputText != nil {
					b.WriteString(c.OfInputText.Text + "\n")
				}
			}
		case m.OfEasyInput != nil:
			if m.OfEasyInput.Content.OfString != nil {
				b.WriteString(*m.OfEasyInput.Content.OfString + "\n")
			}
			for _, c := range m.OfEasyInput.Content.OfInputMessageList {
				if c.OfOutputText != nil {
					b.WriteString(c.OfOutputText.Text + "\n")
				}
			}
		}
	}
	return b.String() + out.Text()
}

var _ = slices.Contains[[]string]
