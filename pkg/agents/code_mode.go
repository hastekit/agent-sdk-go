package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/codemode"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
)

const (
	// DefaultCodeToolName is the code tool's name unless
	// CodeModeOptions.ToolName says otherwise.
	DefaultCodeToolName = "run_code"
	// DefaultCodeMaxOutputBytes is how much of a script's output the model is
	// shown unless CodeModeOptions.MaxOutputBytes says otherwise.
	DefaultCodeMaxOutputBytes = 64 << 10
)

// CodeModeOptions shape code mode, also known as programmatic tool calling:
// rather than calling tools one at a time, the model writes a script that
// calls them, and reads only what the script returns. What the calls returned
// on the way stays out of the conversation, and one model turn can loop over,
// filter and combine many calls. The zero value is a usable default.
//
// The agent's own Tools and its MCP tools move into the script: the model is
// no longer offered them directly. These stay direct:
//
//   - tools that need approval, so a person approves a call before any part of
//     a script that depends on it has run
//   - background tools, whose results arrive after the script has ended
//   - handoffs, skills, client tools and provider tools such as web search
//   - deferred tools, until ToolSearch activates them. From then on they can
//     be called both ways.
//
// Each call a script makes is an ordinary tool call: it goes through the
// agent's tool executor and middlewares, is traced and logged, is stopped with
// the run, and is an activity or step of its own under a durable runtime.
// Calls made together, with Promise.all, run at the same time where
// RunsInParallel allows it. A call that asks the user something pauses the
// run, and the script carries on from there when it resumes.
type CodeModeOptions struct {
	// ToolName is the tool the model calls with a script. Empty means
	// DefaultCodeToolName.
	ToolName string

	// Include chooses which tools move into the script. Those it returns
	// false for stay direct. Nil moves every tool that can be.
	Include func(tool *BaseTool) bool

	// Timeout bounds the script's own computing between tool calls, not the
	// tools' time. Zero means codemode.DefaultTimeout.
	Timeout time.Duration
	// MaxToolCalls bounds the calls one script may make. Zero means
	// codemode.DefaultMaxToolCalls.
	MaxToolCalls int
	// MaxOutputBytes bounds how much of a script's result, and as much again
	// of its logs, the model is shown. Zero means DefaultCodeMaxOutputBytes.
	MaxOutputBytes int

	// Runner evaluates the scripts. Nil means codemode.JavaScript, which runs
	// them in process; see there for what it does and does not contain.
	Runner codemode.Runner
}

// WithRunner is a copy of the options whose scripts are evaluated by what wrap
// makes of their runner. A durable runtime uses it to journal evaluations. It
// is nil for nil options.
func (o *CodeModeOptions) WithRunner(wrap func(codemode.Runner) codemode.Runner) *CodeModeOptions {
	if o == nil {
		return nil
	}
	wrapped := *o
	wrapped.Runner = wrap(o.runner())
	return &wrapped
}

func (o *CodeModeOptions) runner() codemode.Runner {
	if o.Runner == nil {
		return codemode.JavaScript{}
	}
	return o.Runner
}

func (o *CodeModeOptions) toolName() string {
	if o.ToolName == "" {
		return DefaultCodeToolName
	}
	return o.ToolName
}

func (o *CodeModeOptions) maxOutputBytes() int {
	if o.MaxOutputBytes <= 0 {
		return DefaultCodeMaxOutputBytes
	}
	return o.MaxOutputBytes
}

// codeTool runs the scripts the model writes. It is built for each run, in the
// loop, and calls the run's tools through the loop's own executor.
type codeTool struct {
	*BaseTool
	agent *Agent
	tools []Tool
}

// codeCallable reports whether a script may call tool.
func (o *CodeModeOptions) codeCallable(tool Tool) bool {
	descriptor := toolDescriptor(tool)
	if functionName(tool) == "" || descriptor.RequiresApproval {
		return false
	}
	if _, ok := tool.(BackgroundTool); ok {
		return false
	}
	return o.Include == nil || o.Include(descriptor)
}

// prepareCodeMode adds the code tool to a run's tools. direct is false for the
// names of those the model calls only from code. mcpTools are the run's; with
// the agent's own they are the ones a script may call.
func (e *Agent) prepareCodeMode(ctx context.Context, tools, mcpTools []Tool) (_ []Tool, direct func(name string) bool, _ error) {
	direct = func(string) bool { return true }
	if e.codeMode == nil {
		return tools, direct, nil
	}

	configured := map[string]bool{}
	for _, tool := range slices.Concat(e.tools, mcpTools) {
		configured[functionName(tool)] = true
	}
	var callable []Tool
	var declared []codemode.Tool
	inCode := map[string]bool{}
	deferred := false
	for _, tool := range tools {
		name := functionName(tool)
		if !configured[name] || !e.codeMode.codeCallable(tool) {
			continue
		}
		callable = append(callable, tool)
		descriptor := tool.GetToolDescriptor()
		if descriptor.Deferred {
			deferred = true
			continue
		}
		inCode[name] = true
		function := descriptor.ToolUnion.OfFunction
		declaration := codemode.Tool{Name: name, Input: function.Parameters, Output: descriptor.OutputSchema}
		if function.Description != nil {
			declaration.Description = *function.Description
		}
		declared = append(declared, declaration)
	}
	if len(callable) == 0 {
		return tools, direct, nil
	}

	name := e.codeMode.toolName()
	if taken := findTool(tools, name); taken != nil {
		if _, ok := taken.(*clientTool); !ok {
			return nil, nil, fmt.Errorf("code mode: the agent already has a tool named %q; set CodeModeOptions.ToolName", name)
		}
		slog.WarnContext(ctx, "client tool ignored: name is taken by a server tool", slog.String("tool", name))
		tools = slices.DeleteFunc(slices.Clone(tools), func(tool Tool) bool { return functionName(tool) == name })
	}
	code := &codeTool{
		BaseTool: &BaseTool{ToolUnion: responses.ToolUnion{OfFunction: &responses.FunctionTool{
			Name:        name,
			Description: utils.Ptr(codeToolDescription(declared, deferred)),
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"code": map[string]any{
						"type":        "string",
						"description": "The JavaScript to run: the body of an async function.",
					},
				},
				"required": []string{"code"},
			},
			Strict: utils.Ptr(false),
		}}},
		agent: e,
		tools: callable,
	}
	return append(slices.Clone(tools), code), func(name string) bool { return !inCode[name] }, nil
}

func codeToolDescription(tools []codemode.Tool, deferred bool) string {
	var b strings.Builder
	b.WriteString(`Runs JavaScript that calls tools. Use it for every call to the tools declared below: they can only be called from code. Do as much as you can in one script: call several tools, loop over results, filter and combine them, and return only what you need to see.

- The code is the body of an async function: use await, and return the result. Only what you return or console.log is shown to you, not what the tools return.
- Call a tool with one object: const user = await tools.get_user({ id: "1" }). A name that is not an identifier needs brackets: tools["get-user"]({ id: "1" }).
- A tool's output is parsed when it is JSON, and is a string otherwise. When you do not know its shape, return a sample before relying on it.
- Make independent calls together with Promise.all. A failed call throws an Error; catch it to carry on without it.
- It is plain JavaScript, not TypeScript, with no network, files, timers, imports or require. Nothing is kept between scripts. The clock stands still while a script runs.`)
	if deferred {
		b.WriteString("\n- A deferred tool can be called the same way once ToolSearch has activated it.")
	}
	if len(tools) > 0 {
		b.WriteString("\n\n")
		b.WriteString(codemode.Declarations(tools))
	}
	return b.String()
}

// codeStateKey is where a paused script is kept in RunState.ToolState, by its
// call's id.
const codeStateKey = "code_mode:"

// codeState is a script waiting on tool calls. The script itself is in the
// call's arguments, and its evaluation is repeated from the results.
type codeState struct {
	StartedAt time.Time           `json:"started_at"`
	Rounds    [][]codemode.Result `json:"rounds,omitempty"`
	// Made names the calls of those rounds.
	Made []string `json:"made,omitempty"`
	// Current is the round the script is waiting for, one for each call.
	Current []codeCall `json:"current"`
}

// codeCall is a call a script is waiting for: answered, paused on the user,
// or, with neither, not made yet.
type codeCall struct {
	Result     *codemode.Result      `json:"result,omitempty"`
	Interrupts []responses.Interrupt `json:"interrupts,omitempty"`
}

// Execute runs a script to its end, or until a call pauses for the user.
//
// It runs in the loop, never inside an activity or step: only the evaluations
// and the calls are those. So it must do nothing a replay would not repeat.
func (t *codeTool) Execute(ctx context.Context, params *ToolCall) (*ToolCallResponse, error) {
	var in struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal([]byte(params.Arguments), &in); err != nil {
		return nil, fmt.Errorf("read the script: %w", err)
	}
	if strings.TrimSpace(in.Code) == "" {
		return nil, errors.New("no code to run")
	}

	var state codeState
	stateKey := codeStateKey + params.CallID
	if params.ShouldResume {
		// Starting over would repeat the calls the script has made.
		if err := json.Unmarshal([]byte(params.ToolState(stateKey)), &state); err != nil {
			return nil, fmt.Errorf("the paused script cannot be resumed: %w", err)
		}
	}

	options := t.agent.codeMode
	run := &codemode.Run{
		Code:         in.Code,
		Rounds:       state.Rounds,
		StartedAt:    state.StartedAt,
		Timeout:      options.Timeout,
		MaxToolCalls: options.MaxToolCalls,
		MaxLogBytes:  options.maxOutputBytes(),
	}
	for _, tool := range t.tools {
		run.Tools = append(run.Tools, functionName(tool))
	}

	round := &codeRound{tool: t, params: params, calls: state.Current, resume: params.ResumeMessages}
	made := state.Made
	round.number = len(made)

	for {
		step, err := options.runner().Run(ctx, run)
		if err != nil {
			return nil, err
		}
		run.StartedAt = step.StartedAt

		if len(step.Calls) == 0 {
			if params.ShouldResume {
				round.toolState(map[string]string{stateKey: ""})
			}
			return round.response(ToolCallResult(params, codeOutput(step, made, options.maxOutputBytes()))), nil
		}

		interrupts, err := round.execute(ctx, step.Calls)
		if err != nil {
			return nil, err
		}
		if len(interrupts) > 0 {
			record, err := json.Marshal(codeState{StartedAt: run.StartedAt, Rounds: run.Rounds, Made: made, Current: round.calls})
			if err != nil {
				return nil, fmt.Errorf("record the paused script: %w", err)
			}
			round.toolState(map[string]string{stateKey: string(record)})
			return round.response(&ToolCallResponse{Interrupts: interrupts}), nil
		}

		results := make([]codemode.Result, len(round.calls))
		for i, call := range round.calls {
			results[i] = *call.Result
			made = append(made, step.Calls[i].Name)
		}
		run.Rounds = append(slices.Clone(run.Rounds), results)
		round.next()
	}
}

// codeRound makes a script's calls, a round at a time, and gathers what they
// change besides their results.
type codeRound struct {
	tool   *codeTool
	params *ToolCall

	// number counts the calls of earlier rounds, which gives each call an id
	// that is the same when the script is resumed or replayed.
	number int
	calls  []codeCall
	// resume holds the user's answers to the calls the script is paused on.
	resume []responses.InputMessageUnion

	toolUpdates map[string]string
	appUpdates  map[string]any
	activated   []string
}

func (r *codeRound) next() {
	r.number += len(r.calls)
	r.calls, r.resume = nil, nil
}

func (r *codeRound) toolState(updates map[string]string) {
	if r.toolUpdates == nil && len(updates) > 0 {
		r.toolUpdates = map[string]string{}
	}
	maps.Copy(r.toolUpdates, updates)
}

// response adds what the script's calls changed to the script's own response.
func (r *codeRound) response(resp *ToolCallResponse) *ToolCallResponse {
	resp.ToolStateUpdates = r.toolUpdates
	resp.AppStateUpdates = r.appUpdates
	resp.ActivatedDeferredTools = r.activated
	return resp
}

// execute makes the round's calls that have no result yet. It returns the
// interrupts of those waiting for the user, if any. An error ends the script:
// the run was stopped, or a middleware ended it.
func (r *codeRound) execute(ctx context.Context, calls []codemode.Call) ([]responses.Interrupt, error) {
	if r.calls == nil {
		r.calls = make([]codeCall, len(calls))
	}
	if len(r.calls) != len(calls) {
		return nil, fmt.Errorf("the paused script made %d calls and now makes %d", len(r.calls), len(calls))
	}

	var executions []ExecutableToolCall
	var names []string
	for i, call := range calls {
		waiting := &r.calls[i]
		if waiting.Result != nil {
			continue
		}
		execution := r.execution(i, call)
		if len(waiting.Interrupts) > 0 {
			answers := resolutionsFor(r.resume, waiting.Interrupts)
			if len(answers) == 0 {
				continue // the user answered another call; this one still waits
			}
			if declined(answers, execution.ToolCall.CallID) {
				*waiting = codeCall{Result: &codemode.Result{Error: "User has declined the request to call this tool"}}
				continue
			}
			execution.ToolCall.ShouldResume = true
			execution.ToolCall.ResumeMessages = []responses.InputMessageUnion{{
				OfFunctionCallInterruptResolution: &responses.FunctionCallInterruptResolutionMessage{Resolutions: answers},
			}}
		}
		if descriptor := toolDescriptor(execution.Tool); descriptor == nil {
			waiting.Result = &codemode.Result{Error: "tool not found: " + call.Name}
			continue
		} else if descriptor.Deferred && !slices.Contains(execution.ToolCall.RunState.ActivatedDeferredTools, call.Name) {
			waiting.Result = &codemode.Result{Error: call.Name + " is deferred: activate it with ToolSearch before calling it"}
			continue
		}
		executions = append(executions, execution)
		names = append(names, call.Name)
	}

	if len(executions) > 0 {
		r.tool.agent.durableStep.Do(func() {
			r.params.ReportProgress(ctx, ToolProgress{
				Progress: float64(r.number + len(executions)),
				Message:  "Calling " + strings.Join(names, ", "),
			})
		})
		for i, result := range r.tool.agent.toolExecutor.ExecuteAll(ctx, executions) {
			if err := r.record(ctx, executions[i], result); err != nil {
				return nil, err
			}
		}
	}

	var interrupts []responses.Interrupt
	for _, call := range r.calls {
		interrupts = append(interrupts, call.Interrupts...)
	}
	return interrupts, nil
}

// execution is the round's i-th call as the executor runs it. It belongs to
// the same turn as the script, and sees what the script's calls have changed.
func (r *codeRound) execution(i int, call codemode.Call) ExecutableToolCall {
	id := fmt.Sprintf("_%d", r.number+i+1)
	inner := *r.params
	inner.FunctionCallMessage = &responses.FunctionCallMessage{
		ID:        r.params.ID + id,
		CallID:    r.params.CallID + id,
		Name:      call.Name,
		Arguments: call.Arguments,
	}
	inner.ShouldResume, inner.ResumeMessages = false, nil
	inner.Progress = r.tool.agent.progressReporter(inner.StreamID, inner.CallID, inner.Name)
	if inner.RunState = r.params.RunState.Clone(); inner.RunState == nil {
		inner.RunState = agentstate.NewRunState()
	}
	inner.RunState.ApplyToolState(r.toolUpdates)
	inner.RunState.ActivateDeferredTools(r.activated...)
	inner.AppState = applyAppState(maps.Clone(r.params.AppState), r.appUpdates)
	return ExecutableToolCall{Index: i, ToolName: call.Name, Tool: findTool(r.tool.tools, call.Name), ToolCall: &inner}
}

// record keeps what a call came to. An error is one the script must not see.
func (r *codeRound) record(ctx context.Context, execution ExecutableToolCall, result ToolExecutionResult) error {
	call := &r.calls[execution.Index]
	if result.Err != nil {
		// Returned as it came: the executor running the script reads from it
		// that the run was stopped, or ended by a middleware.
		if ctx.Err() != nil || result.Cancelled || IsToolCallAborted(result.Err) {
			return result.Err
		}
		slog.ErrorContext(ctx, "tool execution failed", slog.String("tool_name", execution.ToolName), slog.Any("error", result.Err))
		*call = codeCall{Result: &codemode.Result{Error: failureText(result.Err)}}
		return nil
	}

	resp := result.Response
	if resp == nil {
		*call = codeCall{Result: &codemode.Result{Error: "tool returned no response"}}
		return nil
	}
	r.toolState(resp.ToolStateUpdates)
	if r.appUpdates == nil && len(resp.AppStateUpdates) > 0 {
		r.appUpdates = map[string]any{}
	}
	maps.Copy(r.appUpdates, resp.AppStateUpdates)
	r.activated = append(r.activated, resp.ActivatedDeferredTools...)

	switch {
	case len(resp.Interrupts) > 0:
		*call = codeCall{Interrupts: resp.Interrupts}
	case resp.TaskID != "":
		*call = codeCall{Result: &codemode.Result{Error: "the tool started a background task, which code cannot wait for"}}
	case resp.FunctionCallOutputMessage == nil:
		*call = codeCall{Result: &codemode.Result{Error: "tool returned no response"}}
	default:
		*call = codeCall{Result: &codemode.Result{Output: outputText(resp.Output)}}
	}
	return nil
}

// failureText is err's text, which is never empty: a Result without one
// succeeded.
func failureText(err error) string {
	if text := err.Error(); text != "" {
		return text
	}
	return "tool execution failed"
}

// resolutionsFor finds the user's answers to interrupts among messages.
func resolutionsFor(messages []responses.InputMessageUnion, interrupts []responses.Interrupt) []responses.InterruptResolution {
	var found []responses.InterruptResolution
	for _, message := range messages {
		if message.OfFunctionCallInterruptResolution == nil {
			continue
		}
		for _, resolution := range message.OfFunctionCallInterruptResolution.Resolutions {
			if slices.ContainsFunc(interrupts, func(i responses.Interrupt) bool { return i.FunctionCallMessage.CallID == resolution.CallID }) {
				found = append(found, resolution)
			}
		}
	}
	return found
}

// declined reports whether the user turned down the call itself, as opposed to
// one made inside it, which is for its tool to deal with.
func declined(resolutions []responses.InterruptResolution, callID string) bool {
	return slices.ContainsFunc(resolutions, func(r responses.InterruptResolution) bool {
		return r.CallID == callID && r.Action == responses.InterruptActionReject
	})
}

// outputText is a tool's output as a script reads it. A script cannot use
// images and files, so it is told they were there.
func outputText(output responses.FunctionCallOutputContentUnion) string {
	if output.OfString != nil {
		return *output.OfString
	}
	var parts []string
	for _, part := range output.OfList {
		switch {
		case part.OfInputText != nil:
			parts = append(parts, part.OfInputText.Text)
		case part.OfOutputText != nil:
			parts = append(parts, part.OfOutputText.Text)
		case part.OfInputImage != nil:
			parts = append(parts, "[image omitted]")
		case part.OfInputFile != nil:
			parts = append(parts, "[file omitted]")
		}
	}
	return strings.Join(parts, "\n")
}

// codeOutput is what the model reads of a script that has ended.
func codeOutput(step *codemode.Step, made []string, limit int) string {
	var sections []string
	if step.Error != "" {
		failure := "The script failed: " + truncateText(step.Error, limit)
		if len(made) > 0 {
			// These have happened, whatever became of the script.
			failure += "\nIt had already called: " + strings.Join(made, ", ")
		}
		sections = append(sections, failure)
	} else if step.Output != "" {
		sections = append(sections, truncateText(step.Output, limit))
	}
	if logs := strings.TrimRight(step.Logs, "\n"); logs != "" {
		sections = append(sections, "Logs:\n"+truncateText(logs, limit))
	}
	if len(sections) == 0 {
		return "The script ended without returning anything."
	}
	return strings.Join(sections, "\n\n")
}

// truncateText cuts text to limit bytes, at a character's boundary, and says so.
func truncateText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return fmt.Sprintf("%s\n[%d more bytes not shown: return less]", text[:cut], len(text)-cut)
}
