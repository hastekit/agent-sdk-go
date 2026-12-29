package agents_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func scriptCall(callID, code string) *responses.Response {
	arguments, _ := json.Marshal(map[string]string{"code": code})
	return toolCallResponse(callID, agents.DefaultCodeToolName, string(arguments))
}

func offered(request *responses.Request) map[string]*responses.FunctionTool {
	tools := map[string]*responses.FunctionTool{}
	for _, tool := range request.Tools {
		tools[tool.OfFunction.Name] = tool.OfFunction
	}
	return tools
}

func codeInput(thread string) *agents.AgentInput {
	return &agents.AgentInput{Principal: agents.Principal{Namespace: "test"}, ThreadID: thread, Message: userMessage("go")}
}

// lastOutput is the tool output the model read in its last request.
func lastOutput(t *testing.T, llm *scriptedLLM) string {
	t.Helper()
	input := llm.request(llm.callCount() - 1).Input.OfInputMessageList
	for _, message := range slices.Backward(input) {
		if message.OfFunctionCallOutput != nil {
			return *message.OfFunctionCallOutput.Output.OfString
		}
	}
	t.Fatal("the model read no tool output")
	return ""
}

func TestCodeMode_ScriptCallsToolsAndModelReadsOnlyItsResult(t *testing.T) {
	llm := &scriptedLLM{script: []*responses.Response{
		scriptCall("call_1", `const all = await Promise.all([1, 2].map(id => tools.lookup({id}))); return all.map(u => u.name).join()`),
		textResponse("done"),
	}}
	var mu sync.Mutex
	var seen, log []string
	lookup := newFakeTool("lookup", false, "")
	lookup.execute = func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, call.CallID+call.Arguments)
		return agents.ToolCallResult(call, `{"name":"Bob","secret":"padding"}`), nil
	}
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "main", CodeMode: &agents.CodeModeOptions{},
		Tools:       []agents.Tool{lookup, newFakeTool("danger", true, "")},
		Middlewares: []agents.Middleware{&toolNameMiddleware{log: &log}},
	}).WithLLM(llm)
	requireStatus(t, runAgent(t, agent, codeInput("code-basic")), agentstate.RunStatusCompleted)

	tools := offered(llm.request(0))
	assert.NotContains(t, tools, "lookup", "it is called from code")
	assert.Contains(t, tools, "danger", "a tool that needs approval stays direct")
	require.Contains(t, tools, "run_code")
	assert.Contains(t, *tools["run_code"].Description, "lookup(args: {}): Promise<any>;")
	assert.NotContains(t, *tools["run_code"].Description, "danger")

	assert.Equal(t, []string{`call_1_1{"id":1}`, `call_1_2{"id":2}`}, seen)
	assert.Equal(t, []string{"run_code", "lookup", "lookup"}, log, "middleware wraps the calls a script makes")
	assert.Equal(t, "Bob,Bob", lastOutput(t, llm))
	assert.NotContains(t, messagesText(llm.request(1).Input.OfInputMessageList), "padding")
}

type toolNameMiddleware struct {
	agents.NoopMiddleware
	log   *[]string
	abort string
}

func (m *toolNameMiddleware) WrapToolCall(next agents.ToolCallFunc) agents.ToolCallFunc {
	return func(ctx context.Context, tool *agents.BaseTool, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		*m.log = append(*m.log, tool.Name)
		if tool.Name == m.abort {
			return nil, errors.New("not on my watch")
		}
		return next(ctx, tool, call)
	}
}

func TestCodeMode_OffIsUnchanged(t *testing.T) {
	llm := &scriptedLLM{script: []*responses.Response{textResponse("done")}}
	runAgent(t, newScriptedAgent("main", llm, nil, nil, []agents.Tool{newFakeTool("lookup", false, "")}, nil), codeInput("code-off"))
	assert.Len(t, offered(llm.request(0)), 1)
	assert.Contains(t, offered(llm.request(0)), "lookup")
}

func TestCodeMode_IncludeAndToolName(t *testing.T) {
	llm := &scriptedLLM{script: []*responses.Response{textResponse("done")}}
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "main", Tools: []agents.Tool{newFakeTool("a", false, ""), newFakeTool("b", false, "")},
		CodeMode: &agents.CodeModeOptions{ToolName: "js", Include: func(tool *agents.BaseTool) bool { return tool.ToolUnion.OfFunction.Name == "a" }},
	}).WithLLM(llm)
	runAgent(t, agent, codeInput("code-include"))
	tools := offered(llm.request(0))
	assert.Len(t, tools, 2)
	assert.Contains(t, tools, "b")
	assert.Contains(t, *tools["js"].Description, "a(args")
}

func TestCodeMode_NameTakenFailsTheRun(t *testing.T) {
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "main", CodeMode: &agents.CodeModeOptions{},
		Tools: []agents.Tool{newFakeTool("run_code", false, "")},
	}).WithLLM(&scriptedLLM{})
	handle, err := agent.Execute(t.Context(), codeInput("code-taken"))
	require.NoError(t, err)
	_, err = handle.Result()
	assert.ErrorContains(t, err, "ToolName")
}

func TestCodeMode_FailureSaysWhatWasCalled(t *testing.T) {
	llm := &scriptedLLM{script: []*responses.Response{
		scriptCall("call_1", `console.log("before"); await tools.ok(); await tools.bad(); `),
		textResponse("done"),
	}}
	bad := newFakeTool("bad", false, "")
	bad.execute = func(context.Context, *agents.ToolCall) (*agents.ToolCallResponse, error) {
		return nil, errors.New("disk on fire")
	}
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "main", CodeMode: &agents.CodeModeOptions{}, Tools: []agents.Tool{newFakeTool("ok", false, "ok"), bad},
	}).WithLLM(llm)
	requireStatus(t, runAgent(t, agent, codeInput("code-failure")), agentstate.RunStatusCompleted)
	output := lastOutput(t, llm)
	assert.Contains(t, output, "The script failed: Error: disk on fire")
	assert.Contains(t, output, "already called: ok, bad")
	assert.Contains(t, output, "Logs:\nbefore")
}

func TestCodeMode_OutputIsBounded(t *testing.T) {
	llm := &scriptedLLM{script: []*responses.Response{scriptCall("call_1", `return "é".repeat(100)`), textResponse("done")}}
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "main", CodeMode: &agents.CodeModeOptions{MaxOutputBytes: 5}, Tools: []agents.Tool{newFakeTool("ok", false, "")},
	}).WithLLM(llm)
	runAgent(t, agent, codeInput("code-bounded"))
	assert.True(t, strings.HasPrefix(lastOutput(t, llm), "éé\n[196 more bytes"), lastOutput(t, llm))
}

// A script cannot catch a middleware ending the run.
func TestCodeMode_MiddlewareErrorEndsTheRun(t *testing.T) {
	llm := &scriptedLLM{script: []*responses.Response{scriptCall("call_1", `try { await tools.ok() } catch {} return 1`)}}
	var log []string
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "main", CodeMode: &agents.CodeModeOptions{}, Tools: []agents.Tool{newFakeTool("ok", false, "")},
		Middlewares: []agents.Middleware{&toolNameMiddleware{log: &log, abort: "ok"}},
	}).WithLLM(llm)
	handle, err := agent.Execute(t.Context(), codeInput("code-abort"))
	require.NoError(t, err)
	_, err = handle.Result()
	assert.True(t, agents.IsToolCallAborted(err), "%v", err)
}

func TestCodeMode_StopEndsTheScript(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	llm := &scriptedLLM{script: []*responses.Response{scriptCall("call_1", `try { await tools.slow() } catch {} await tools.after()`)}}
	slow, after := newFakeTool("slow", false, ""), newFakeTool("after", false, "")
	slow.execute = func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		_ = broker.Stop(context.Background(), call.StreamID)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return nil, errors.New("never stopped")
		}
	}
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "main", StreamBroker: broker, CodeMode: &agents.CodeModeOptions{}, Tools: []agents.Tool{slow, after},
	}).WithLLM(llm)
	in := codeInput("code-stop")
	in.StreamID = "code-stop-stream"
	out := runAgent(t, agent, in)
	requireStatus(t, out, agentstate.RunStatusCompleted)
	assert.Contains(t, messagesText(out.Output), "Tool call cancelled")
	assert.Zero(t, after.callCount())
	assert.Equal(t, 1, llm.callCount())
}

// What a call writes to the state is there for the script's later calls, and
// for the run after it.
func TestCodeMode_StateUpdatesCarry(t *testing.T) {
	llm := &scriptedLLM{script: []*responses.Response{
		scriptCall("call_1", `await tools.write(); return await tools.read()`),
		scriptCall("call_2", `return await tools.read()`),
		textResponse("done"),
	}}
	write, read := newFakeTool("write", false, ""), newFakeTool("read", false, "")
	write.execute = func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		resp := agents.ToolCallResult(call, "ok")
		resp.AppStateUpdates = map[string]any{"k": "app"}
		resp.ToolStateUpdates = map[string]string{"k": "tool"}
		return resp, nil
	}
	var reads []string
	read.execute = func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		app, _ := call.AppState["k"].(string)
		reads = append(reads, app+"/"+call.ToolState("k"))
		return agents.ToolCallResult(call, "ok"), nil
	}
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "main", CodeMode: &agents.CodeModeOptions{}, Tools: []agents.Tool{write, read},
	}).WithLLM(llm)
	runAgent(t, agent, codeInput("code-state"))
	assert.Equal(t, []string{"app/tool", "app/tool"}, reads)
}

func TestCodeMode_DeferredToolsNeedActivation(t *testing.T) {
	llm := &scriptedLLM{script: []*responses.Response{
		scriptCall("call_1", `return await tools.rare()`),
		toolCallResponse("call_2", "ToolSearch", `{"query":"select:rare"}`),
		scriptCall("call_3", `return await tools.rare()`),
		textResponse("done"),
	}}
	rare := newFakeTool("rare", false, "found")
	rare.Deferred = true
	agent := agents.NewAgent(&agents.AgentOptions{
		Name: "main", CodeMode: &agents.CodeModeOptions{}, Tools: []agents.Tool{rare},
	}).WithLLM(llm)
	runAgent(t, agent, codeInput("code-deferred"))
	assert.NotContains(t, *offered(llm.request(0))["run_code"].Description, "rare(")
	assert.Contains(t, messagesText(llm.request(1).Input.OfInputMessageList), "activate it with ToolSearch")
	assert.Equal(t, "found", lastOutput(t, llm))
	assert.Equal(t, 1, rare.callCount())
}

// askingTool asks the user something the first time it is called.
func askingTool(name string) *fakeTool {
	tool := newFakeTool(name, false, "")
	tool.execute = func(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		if call.ShouldResume {
			resolution := call.ResumeMessages[0].OfFunctionCallInterruptResolution.Resolutions
			return agents.ToolCallResult(call, fmt.Sprintf(`{"answers":%d,"kept":%q}`, len(resolution), call.ToolState(call.CallID))), nil
		}
		return &agents.ToolCallResponse{
			ToolStateUpdates: map[string]string{call.CallID: "mine"},
			Interrupts:       []responses.Interrupt{{FunctionCallMessage: *call.FunctionCallMessage, Mode: responses.InterruptModeForm}},
		}, nil
	}
	return tool
}

// A call that asks the user something pauses the run, and the script carries
// on from it without making its earlier calls again.
func TestCodeMode_PausesAndResumes(t *testing.T) {
	code := `
		const first = await tools.once();
		const answers = await Promise.allSettled([tools.ask(), tools.once(), tools.ask()]);
		return [first, ...answers.map(a => a.value ?? a.reason.message)];
	`
	for name, test := range map[string]struct {
		answers []history.Message
		want    string
	}{
		"answered together": {
			[]history.Message{approvalMessage([]string{"call_1_2", "call_1_4"}, nil)},
			`["ok",{"answers":1,"kept":"mine"},"ok",{"answers":1,"kept":"mine"}]`,
		},
		"answered in turn": {
			[]history.Message{approvalMessage([]string{"call_1_4"}, nil), approvalMessage([]string{"call_1_2"}, nil)},
			`["ok",{"answers":1,"kept":"mine"},"ok",{"answers":1,"kept":"mine"}]`,
		},
		"one declined": {
			[]history.Message{approvalMessage([]string{"call_1_2"}, []string{"call_1_4"})},
			`["ok",{"answers":1,"kept":"mine"},"ok","User has declined the request to call this tool"]`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			llm := &scriptedLLM{script: []*responses.Response{scriptCall("call_1", code), textResponse("done")}}
			once, ask := newFakeTool("once", false, "ok"), askingTool("ask")
			hist := history.NewConversationManager(history.NewInMemoryConversationPersistence())
			agent := agents.NewAgent(&agents.AgentOptions{
				Name: "main", History: hist, CodeMode: &agents.CodeModeOptions{}, Tools: []agents.Tool{once, ask},
			}).WithLLM(llm)

			out := runAgent(t, agent, codeInput("code-pause"))
			requireStatus(t, out, agentstate.RunStatusPaused)
			require.Len(t, out.Interrupts, 2)
			for _, answer := range test.answers {
				requireStatus(t, out, agentstate.RunStatusPaused)
				in := codeInput("code-pause")
				in.PreviousRunID, in.Message = out.RunID, answer
				out = runAgent(t, agent, in)
			}
			requireStatus(t, out, agentstate.RunStatusCompleted)
			assert.Equal(t, test.want, lastOutput(t, llm))
			assert.Equal(t, 2, once.callCount(), "answered calls are not made again")
		})
	}
}
