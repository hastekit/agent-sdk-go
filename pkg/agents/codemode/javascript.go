package codemode

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"time"

	"github.com/dop251/goja"
)

// JavaScript evaluates scripts as the body of an async JavaScript function, in
// process, in a VM of their own. A script reaches nothing but its tools: there
// is no network, file system, timer or module loading.
//
// It bounds a script's time, not its memory, so it keeps a script from
// reaching what it should not but does not keep a hostile one from exhausting
// the process. Evaluate scripts elsewhere, with a Runner of your own, where
// that matters.
type JavaScript struct{}

var _ Runner = JavaScript{}

// pendingCall is a call the script made that has not been answered.
type pendingCall struct {
	Call
	resolve, reject func(any) error
}

// evaluation is one Run in progress.
type evaluation struct {
	vm        *goja.Runtime
	run       *Run
	stringify goja.Callable
	parse     goja.Callable
	newError  func(message string) goja.Value

	pending []pendingCall
	calls   int
	logs    strings.Builder
	logFull bool
	// uncaught are rejected promises nothing handles, in order.
	uncaught []*goja.Promise
}

func (JavaScript) Run(ctx context.Context, in *Run) (*Step, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	run := *in
	if run.Timeout <= 0 {
		run.Timeout = DefaultTimeout
	}
	if run.MaxToolCalls <= 0 {
		run.MaxToolCalls = DefaultMaxToolCalls
	}
	if run.MaxLogBytes <= 0 {
		run.MaxLogBytes = DefaultMaxLogBytes
	}
	if run.StartedAt.IsZero() {
		run.StartedAt = time.Now().UTC().Truncate(time.Millisecond)
	}

	// On one line, so an error's line numbers are the script's own.
	program, err := goja.Compile("script", "(async () => {"+run.Code+"\n})()", true)
	if err != nil {
		return &Step{Error: err.Error(), StartedAt: run.StartedAt}, nil
	}

	e := newEvaluation(&run)
	evalCtx, cancel := context.WithTimeout(ctx, run.Timeout)
	defer cancel()
	defer context.AfterFunc(evalCtx, func() { e.vm.Interrupt(evalCtx.Err()) })()

	step, err := e.evaluate(program)
	if err != nil {
		var interrupted *goja.InterruptedError
		var overflow *goja.StackOverflowError
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.As(err, &interrupted):
			step = &Step{Error: fmt.Sprintf("the script computed for longer than %s", run.Timeout)}
		case errors.As(err, &overflow):
			step = &Step{Error: "the script recursed too deeply: stack overflow"}
		case errors.Is(err, errRoundMismatch):
			return nil, err
		default:
			step = &Step{Error: err.Error()}
		}
	}
	step.StartedAt = run.StartedAt
	if len(step.Calls) == 0 {
		step.Logs = e.logs.String()
	}
	return step, nil
}

// errRoundMismatch means the results do not answer the calls the script made.
var errRoundMismatch = errors.New("results do not match the script's calls")

func newEvaluation(run *Run) *evaluation {
	vm := goja.New()
	vm.SetMaxCallStackSize(1024)
	vm.SetTimeSource(func() time.Time { return run.StartedAt })
	vm.SetRandSource(rand.New(rand.NewSource(run.StartedAt.UnixNano())).Float64)

	e := &evaluation{vm: vm, run: run}

	// Held from before the script runs, which may replace the globals.
	json := vm.Get("JSON").ToObject(vm)
	e.stringify, _ = goja.AssertFunction(json.Get("stringify"))
	e.parse, _ = goja.AssertFunction(json.Get("parse"))
	errorClass := vm.Get("Error")
	e.newError = func(message string) goja.Value {
		value, err := vm.New(errorClass, vm.ToValue(message))
		if err != nil {
			return vm.ToValue(message)
		}
		return value
	}

	vm.SetPromiseRejectionTracker(func(p *goja.Promise, operation goja.PromiseRejectionOperation) {
		if operation == goja.PromiseRejectionReject {
			e.uncaught = append(e.uncaught, p)
			return
		}
		for i, other := range e.uncaught {
			if other == p {
				e.uncaught = append(e.uncaught[:i], e.uncaught[i+1:]...)
				return
			}
		}
	})

	tools := vm.NewObject()
	for _, name := range run.Tools {
		_ = tools.Set(name, func(call goja.FunctionCall) goja.Value { return e.call(name, call.Argument(0)) })
	}
	_ = vm.Set("tools", tools)

	console := vm.NewObject()
	for _, level := range []string{"log", "info", "warn", "error", "debug"} {
		_ = console.Set(level, func(call goja.FunctionCall) goja.Value {
			e.log(call.Arguments)
			return goja.Undefined()
		})
	}
	_ = vm.Set("console", console)
	return e
}

// call records a call the script made, and returns the promise of its result.
func (e *evaluation) call(name string, argument goja.Value) goja.Value {
	arguments := "{}"
	if !goja.IsUndefined(argument) && !goja.IsNull(argument) {
		object, ok := argument.(*goja.Object)
		if !ok || object.ClassName() == "Array" {
			panic(e.vm.NewTypeError("tools.%s takes one object, its named arguments", name))
		}
		encoded, err := e.stringify(goja.Undefined(), object)
		if err != nil {
			panic(err)
		}
		if goja.IsUndefined(encoded) {
			panic(e.vm.NewTypeError("the arguments of tools.%s are not JSON", name))
		}
		arguments = encoded.String()
	}
	if e.calls >= e.run.MaxToolCalls {
		panic(e.newError(fmt.Sprintf("a script may make at most %d tool calls", e.run.MaxToolCalls)))
	}
	e.calls++
	promise, resolve, reject := e.vm.NewPromise()
	e.pending = append(e.pending, pendingCall{Call: Call{Name: name, Arguments: arguments}, resolve: resolve, reject: reject})
	return e.vm.ToValue(promise)
}

func (e *evaluation) log(values []goja.Value) {
	if e.logFull {
		return
	}
	parts := make([]string, len(values))
	for i, value := range values {
		parts[i] = e.text(value)
	}
	line := strings.Join(parts, " ") + "\n"
	if e.logs.Len()+len(line) > e.run.MaxLogBytes {
		e.logFull = true
		line = "[further logs dropped]\n"
	}
	e.logs.WriteString(line)
}

// text shows a value: an error as itself, an object as JSON.
func (e *evaluation) text(value goja.Value) string {
	if object, ok := value.(*goja.Object); ok && object.ClassName() != "Error" {
		if encoded, err := e.stringify(goja.Undefined(), object); err == nil && !goja.IsUndefined(encoded) {
			return encoded.String()
		}
	}
	return value.String()
}

// evaluate runs the script, answers its calls with each round of results in
// turn, and reports where that leaves it. An error is one the script could not
// catch.
func (e *evaluation) evaluate(program *goja.Program) (*Step, error) {
	value, err := e.vm.RunProgram(program)
	if err != nil {
		return nil, err
	}
	script, ok := value.Export().(*goja.Promise)
	if !ok {
		return nil, errors.New("the script is not the body of a function")
	}

	for _, round := range e.run.Rounds {
		// Answering a call runs the script on, which may make more: those
		// belong to the next round.
		calls := e.pending
		e.pending = nil
		if len(calls) != len(round) {
			return nil, fmt.Errorf("%w: %d results for %d calls", errRoundMismatch, len(round), len(calls))
		}
		for i, call := range calls {
			if err := e.answer(call, round[i]); err != nil {
				return nil, err
			}
		}
	}

	// Calls the script did not wait for are made too, so they come before the
	// question of whether it has ended.
	if len(e.pending) > 0 {
		step := &Step{Calls: make([]Call, len(e.pending))}
		for i, call := range e.pending {
			step.Calls[i] = call.Call
		}
		return step, nil
	}

	for _, p := range e.uncaught {
		if p != script {
			e.log([]goja.Value{e.vm.ToValue("Uncaught (in promise)"), e.vm.ToValue(e.failure(p.Result()))})
		}
	}
	switch script.State() {
	case goja.PromiseStateRejected:
		return &Step{Error: e.failure(script.Result())}, nil
	case goja.PromiseStatePending:
		return &Step{Error: "the script is waiting for something other than a tool call, which will never happen"}, nil
	}
	return e.output(script.Result())
}

// answer settles a call with its result.
func (e *evaluation) answer(call pendingCall, result Result) error {
	if result.Error != "" {
		return call.reject(e.newError(result.Error))
	}
	output := e.vm.ToValue(result.Output)
	parsed, err := e.parse(goja.Undefined(), output)
	var exception *goja.Exception
	switch {
	case err == nil:
		return call.resolve(parsed)
	case errors.As(err, &exception):
		return call.resolve(output) // not JSON
	default:
		return err
	}
}

// output is the Step of a script that returned value.
func (e *evaluation) output(value goja.Value) (*Step, error) {
	if value == nil || goja.IsUndefined(value) {
		return &Step{}, nil
	}
	if text, ok := value.Export().(string); ok {
		return &Step{Output: text}, nil
	}
	encoded, err := e.stringify(goja.Undefined(), value)
	if err != nil {
		var exception *goja.Exception
		if errors.As(err, &exception) {
			return &Step{Error: "the script's result is not JSON: " + e.failure(exception.Value())}, nil
		}
		return nil, err
	}
	if goja.IsUndefined(encoded) {
		return &Step{Error: "the script's result is not JSON"}, nil
	}
	return &Step{Output: encoded.String()}, nil
}

// failure describes what the script threw: an error with where it came from.
func (e *evaluation) failure(value goja.Value) string {
	if value == nil {
		return "unknown error"
	}
	if object, ok := value.(*goja.Object); ok && object.ClassName() == "Error" {
		if stack := object.Get("stack"); stack != nil && !goja.IsUndefined(stack) {
			if text := strings.TrimSpace(stack.String()); text != "" {
				return text
			}
		}
	}
	return e.text(value)
}
