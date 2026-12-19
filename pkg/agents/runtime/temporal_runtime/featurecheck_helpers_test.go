//go:build featurecheck

package temporal_runtime

// Feature-check helpers: a scripted, principal-recording LLM, a probe tool,
// and an environment that registers several agents the way a worker does.

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

type fcStep struct {
	Tool   string
	Args   string
	ArgsFn func(seen fcSeen) string
	Text   string
}

type fcSeen struct {
	Tools        []string
	Texts        []string
	Instructions string
	Principal    agents.Principal
}

func (s fcSeen) joined() string { return strings.Join(s.Texts, "\n") }

// fcLLM streams its steps in order and records each request, and whom it was
// bound to (llm.CallProvider).
type fcLLM struct {
	llm.Provider
	name  string
	mu    sync.Mutex
	steps []fcStep
	seen  []fcSeen
}

var _ llm.CallProvider = (*fcLLM)(nil)

func fcNewLLM(name string, steps ...fcStep) *fcLLM { return &fcLLM{name: name, steps: steps} }

func (p *fcLLM) Seen() []fcSeen {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]fcSeen(nil), p.seen...)
}

func (p *fcLLM) For(call llm.Call) llm.Provider { return &fcBound{parent: p, who: call.Principal} }

func (p *fcLLM) NewStreamingResponses(ctx context.Context, in *responses.Request) (chan *responses.ResponseChunk, error) {
	return p.stream(agents.Principal{}, in)
}

func (p *fcLLM) NewResponses(ctx context.Context, in *responses.Request) (*responses.Response, error) {
	return p.respond(agents.Principal{}, in)
}

type fcBound struct {
	llm.Provider
	parent *fcLLM
	who    agents.Principal
}

func (b *fcBound) NewStreamingResponses(ctx context.Context, in *responses.Request) (chan *responses.ResponseChunk, error) {
	return b.parent.stream(b.who, in)
}

func (b *fcBound) NewResponses(ctx context.Context, in *responses.Request) (*responses.Response, error) {
	return b.parent.respond(b.who, in)
}

func (p *fcLLM) next(who agents.Principal, in *responses.Request) (int, fcStep) {
	seen := fcSeen{Principal: who}
	for _, tool := range in.Tools {
		if tool.OfFunction != nil {
			seen.Tools = append(seen.Tools, tool.OfFunction.Name)
		}
	}
	if in.Instructions != nil {
		seen.Instructions = *in.Instructions
	}
	add := func(content responses.InputContent) {
		for _, part := range content {
			if part.OfInputText != nil {
				seen.Texts = append(seen.Texts, part.OfInputText.Text)
			}
			if part.OfOutputText != nil {
				seen.Texts = append(seen.Texts, part.OfOutputText.Text)
			}
		}
	}
	for _, item := range in.Input.OfInputMessageList {
		if item.OfInputMessage != nil {
			add(item.OfInputMessage.Content)
		}
		if item.OfEasyInput != nil {
			if item.OfEasyInput.Content.OfString != nil {
				seen.Texts = append(seen.Texts, *item.OfEasyInput.Content.OfString)
			}
			add(item.OfEasyInput.Content.OfInputMessageList)
		}
		if item.OfFunctionCallOutput != nil && item.OfFunctionCallOutput.Output.OfString != nil {
			seen.Texts = append(seen.Texts, *item.OfFunctionCallOutput.Output.OfString)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	turn := len(p.seen)
	p.seen = append(p.seen, seen)
	step := fcStep{Text: "done"}
	if turn < len(p.steps) {
		step = p.steps[turn]
	}
	if step.ArgsFn != nil {
		step.Args = step.ArgsFn(seen)
	}
	return turn, step
}

func (p *fcLLM) stream(who agents.Principal, in *responses.Request) (chan *responses.ResponseChunk, error) {
	turn, step := p.next(who, in)
	id := fmt.Sprintf("%s_item_%d", p.name, turn)
	var item responses.ChunkOutputItemData
	if step.Tool != "" {
		callID := fmt.Sprintf("%s_call_%d", p.name, turn)
		args := step.Args
		if args == "" {
			args = "{}"
		}
		item = responses.ChunkOutputItemData{Type: "function_call", Id: id, Status: "completed", CallID: &callID, Name: &step.Tool, Arguments: &args}
	} else {
		content := responses.ChunkOutputItemContent{{OfOutputText: &responses.OutputTextContent{Type: constants.ContentTypeOutputText(""), Text: step.Text}}}
		item = responses.ChunkOutputItemData{Type: "message", Id: id, Status: "completed", Role: constants.RoleAssistant, Content: &content}
	}
	stream := make(chan *responses.ResponseChunk, 2)
	stream <- &responses.ResponseChunk{OfOutputItemDone: &responses.ChunkOutputItem[constants.ChunkTypeOutputItemDone]{Item: item}}
	stream <- &responses.ResponseChunk{OfResponseCompleted: &responses.ChunkResponse[constants.ChunkTypeResponseCompleted]{}}
	close(stream)
	return stream, nil
}

func (p *fcLLM) respond(who agents.Principal, in *responses.Request) (*responses.Response, error) {
	turn, step := p.next(who, in)
	return &responses.Response{Output: []responses.OutputMessageUnion{{OfOutputMessage: &responses.OutputMessage{
		ID:      fmt.Sprintf("%s_item_%d", p.name, turn),
		Role:    constants.RoleAssistant,
		Content: &responses.OutputContent{{OfOutputText: &responses.OutputTextContent{Text: step.Text}}},
	}}}}, nil
}

// fcTool records every call it gets (as it arrived, after the activity's
// deserialization) and answers with fn, or with "<name> ok".
type fcTool struct {
	*agents.BaseTool
	name  string
	mu    sync.Mutex
	calls []*agents.ToolCall
	fn    func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error)
}

func fcNewTool(name string, fn func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error)) *fcTool {
	return &fcTool{name: name, fn: fn, BaseTool: &agents.BaseTool{ToolUnion: responses.ToolUnion{OfFunction: &responses.FunctionTool{
		Name: name, Description: utils.Ptr(name + " tool"),
		Parameters: map[string]any{"type": "object", "properties": map[string]any{}},
	}}}}
}

func (t *fcTool) Execute(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
	t.mu.Lock()
	t.calls = append(t.calls, call)
	t.mu.Unlock()
	if t.fn != nil {
		return t.fn(ctx, call)
	}
	return fcText(call, t.name+" ok"), nil
}

func (t *fcTool) Calls() []*agents.ToolCall {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]*agents.ToolCall(nil), t.calls...)
}

func fcText(call *agents.ToolCall, text string) *agents.ToolCallResponse {
	return &agents.ToolCallResponse{FunctionCallOutputMessage: &responses.FunctionCallOutputMessage{
		ID: call.ID, CallID: call.CallID, Output: responses.FunctionCallOutputContentUnion{OfString: utils.Ptr(text)},
	}}
}

func fcUser(text string) history.Message {
	return messages.New("user", []responses.InputMessageUnion{responses.UserMessage(text)})
}

// fcEnv registers every agent's activities and workflows, as a worker does.
func fcEnv(t *testing.T, broker agents.StreamBroker, all ...*agents.AgentOptions) *testsuite.TestWorkflowEnvironment {
	t.Helper()
	configs := map[string]*agents.AgentOptions{}
	for _, o := range all {
		configs[o.Name] = o
	}
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	for _, o := range all {
		ta := NewTemporalAgent(configs, o, broker)
		for name, fn := range ta.GetActivities() {
			env.RegisterActivityWithOptions(fn, activity.RegisterOptions{Name: name})
		}
		for name, fn := range ta.GetWorkflows() {
			env.RegisterWorkflowWithOptions(fn, workflow.RegisterOptions{Name: name})
		}
	}
	return env
}

func fcRun(t *testing.T, env *testsuite.TestWorkflowEnvironment, agent string, in *agents.AgentInput) (*agents.AgentOutput, error) {
	t.Helper()
	env.ExecuteWorkflow(agent+"_AgentWorkflow", in)
	require.True(t, env.IsWorkflowCompleted())
	if err := env.GetWorkflowError(); err != nil {
		return nil, err
	}
	var out agents.AgentOutput
	require.NoError(t, env.GetWorkflowResult(&out))
	return &out, nil
}

// fcThreadState reads what the thread's next turn would start from.
func fcThreadState(t *testing.T, h *history.CommonConversationManager, namespace, threadID string) *history.ConversationRunManager {
	t.Helper()
	run, err := history.NewRun(context.Background(), h, namespace, threadID, "")
	require.NoError(t, err)
	return run
}

var fcThreadIDPattern = regexp.MustCompile(`Thread ID: ([0-9a-f-]+)`)

func fcLastThreadID(seen fcSeen) string {
	for i := len(seen.Texts) - 1; i >= 0; i-- {
		if m := fcThreadIDPattern.FindStringSubmatch(seen.Texts[i]); m != nil {
			return m[1]
		}
	}
	return ""
}

func fcHistory() *history.CommonConversationManager {
	return history.NewConversationManager(history.NewInMemoryConversationPersistence())
}

var fcWho = agents.Principal{ID: "ada@acme.io", Namespace: "acme", Attributes: map[string]string{"plan": "pro"}}
