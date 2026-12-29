package codemode

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// drive evaluates a script to its end, answering its calls with tool, and
// returns the last step and the calls of each round.
func drive(t *testing.T, run Run, tool func(Call) Result) (*Step, [][]Call) {
	t.Helper()
	var rounds [][]Call
	for {
		// Through JSON, as a durable runtime would hold it.
		data, err := json.Marshal(run)
		require.NoError(t, err)
		var stored Run
		require.NoError(t, json.Unmarshal(data, &stored))

		step, err := JavaScript{}.Run(t.Context(), &stored)
		require.NoError(t, err)
		if len(step.Calls) == 0 {
			return step, rounds
		}
		rounds = append(rounds, step.Calls)
		results := make([]Result, len(step.Calls))
		for i, call := range step.Calls {
			results[i] = tool(call)
		}
		run.Rounds = append(run.Rounds, results)
		run.StartedAt = step.StartedAt
	}
}

func echo(call Call) Result { return Result{Output: call.Arguments} }

func TestScriptResults(t *testing.T) {
	for name, test := range map[string]struct{ code, output, err, logs string }{
		"object":           {code: `return {a: 1}`, output: `{"a":1}`},
		"string":           {code: `return "plain"`, output: "plain"},
		"null":             {code: `return null`, output: "null"},
		"nothing":          {code: `1 + 1`},
		"trailing comment": {code: `return 1 // one`, output: "1"},
		"logs":             {code: `console.log("a", {b: 1}, new Error("no")); console.error(2)`, logs: "a {\"b\":1} Error: no\n2\n"},
		"throw":            {code: "\nthrow new Error('broken')", err: "Error: broken\n\tat script:2:"},
		"throw a value":    {code: `throw {code: 7}`, err: `{"code":7}`},
		"syntax":           {code: `return (`, err: "SyntaxError"},
		"cyclic":           {code: `const a = {}; a.a = a; return a`, err: "not JSON"},
		"never settles":    {code: `await new Promise(() => {})`, err: "never happen"},
		"recursion":        {code: `const f = () => f(); f()`, err: "stack"},
		"unknown tool":     {code: `await tools.nope({})`, err: "TypeError"},
		"positional args":  {code: `await tools.echo("x")`, err: "takes one object"},
		"no host access":   {code: `return [typeof require, typeof process, typeof fetch, typeof setTimeout]`, output: `["undefined","undefined","undefined","undefined"]`},
		"replaced JSON":    {code: `JSON.stringify = () => "x"; JSON.parse = null; return await tools.echo({a: 1})`, output: `{"a":1}`},
		"unhandled reject": {code: `Promise.reject(new Error("lost")); return 1`, output: "1", logs: "Uncaught (in promise) Error: lost"},
		"handled later":    {code: `const p = Promise.reject(new Error("x")); await null; try { await p } catch {} return 1`, output: "1"},
	} {
		t.Run(name, func(t *testing.T) {
			step, _ := drive(t, Run{Code: test.code, Tools: []string{"echo"}}, echo)
			assert.Equal(t, test.output, step.Output)
			if test.err == "" {
				assert.Empty(t, step.Error)
			} else {
				assert.Contains(t, step.Error, test.err)
			}
			if test.logs == "" {
				assert.Empty(t, step.Logs)
			} else {
				assert.Contains(t, step.Logs, test.logs)
			}
		})
	}
}

func TestCallsMadeTogetherAreOneRound(t *testing.T) {
	step, rounds := drive(t, Run{Tools: []string{"echo", "get-user"}, Code: `
		const all = await Promise.all([1, 2, 3].map(async n => (await tools.echo({n})).n * 2));
		const user = await tools["get-user"]();
		return {all, user};
	`}, echo)
	assert.Equal(t, `{"all":[2,4,6],"user":{}}`, step.Output)
	require.Len(t, rounds, 2)
	assert.Equal(t, []Call{{"echo", `{"n":1}`}, {"echo", `{"n":2}`}, {"echo", `{"n":3}`}}, rounds[0])
	assert.Equal(t, []Call{{"get-user", "{}"}}, rounds[1])
}

func TestAFailedCallThrows(t *testing.T) {
	step, _ := drive(t, Run{Tools: []string{"echo"}, Code: `
		try { await tools.echo({}) } catch (e) { return [e instanceof Error, e.message] }
	`}, func(Call) Result { return Result{Error: "down"} })
	assert.Equal(t, `[true,"down"]`, step.Output)

	step, _ = drive(t, Run{Tools: []string{"echo"}, Code: `await tools.echo({})`}, func(Call) Result { return Result{Error: "down"} })
	assert.Contains(t, step.Error, "Error: down")
}

func TestOutputThatIsNotJSONIsAString(t *testing.T) {
	step, _ := drive(t, Run{Tools: []string{"echo"}, Code: `return (await tools.echo({})).toUpperCase()`},
		func(Call) Result { return Result{Output: "not json"} })
	assert.Equal(t, "NOT JSON", step.Output)
}

func TestCallsNotWaitedForAreMade(t *testing.T) {
	step, rounds := drive(t, Run{Tools: []string{"echo"}, Code: `tools.echo({}); return "done"`}, echo)
	assert.Equal(t, "done", step.Output)
	assert.Len(t, rounds, 1)
}

// A script must take the same path every time it is evaluated, whatever it
// reads of time and chance.
func TestEvaluationsRepeat(t *testing.T) {
	step, rounds := drive(t, Run{Tools: []string{"echo"}, Code: `
		const seen = [];
		for (let i = 0; i < 3; i++) {
			seen.push(await tools.echo({r: Math.random(), t: Date.now()}));
			await tools.echo({again: seen});
		}
		return seen;
	`}, func(call Call) Result {
		time.Sleep(2 * time.Millisecond)
		return echo(call)
	})
	require.Len(t, rounds, 6)
	var last struct{ Again json.RawMessage }
	require.NoError(t, json.Unmarshal([]byte(rounds[5][0].Arguments), &last))
	assert.JSONEq(t, step.Output, string(last.Again))
}

func TestLimits(t *testing.T) {
	// Before a call, and after one is answered.
	for _, code := range []string{`for (;;) {}`, `await tools.echo({}); for (;;) {}`} {
		step, _ := drive(t, Run{Code: code, Tools: []string{"echo"}, Timeout: 50 * time.Millisecond}, echo)
		assert.Contains(t, step.Error, "longer than 50ms")
	}

	step, rounds := drive(t, Run{Tools: []string{"echo"}, MaxToolCalls: 2, Code: `for (;;) await tools.echo({})`}, echo)
	assert.Contains(t, step.Error, "at most 2 tool calls")
	assert.Len(t, rounds, 2)

	step, _ = drive(t, Run{MaxLogBytes: 10, Code: `for (let i = 0; i < 100; i++) console.log("four")`}, echo)
	assert.Equal(t, "four\nfour\n[further logs dropped]\n", step.Logs)
}

func TestCancelledEvaluationIsAnError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	_, err := JavaScript{}.Run(ctx, &Run{Code: `for (;;) {}`})
	assert.ErrorIs(t, err, context.Canceled)
}

func TestResultsMustAnswerTheCalls(t *testing.T) {
	_, err := JavaScript{}.Run(t.Context(), &Run{Code: `await tools.echo({})`, Tools: []string{"echo"}, Rounds: [][]Result{{{}, {}}}})
	assert.ErrorIs(t, err, errRoundMismatch)
}

func TestDeclarations(t *testing.T) {
	got := Declarations([]Tool{
		{
			Name: "search", Description: "Finds things. */ Quickly.",
			Input: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]string{"type": "string", "description": "What to find"},
					"sort":  map[string]any{"enum": []string{"new", "old"}},
					"tags":  map[string]any{"type": "array", "items": map[string]any{"type": []string{"string", "null"}}},
				},
				"required": []string{"query"},
			},
			Output: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"root":  map[string]any{"$ref": "#/$defs/Node"},
					"count": map[string]any{"type": "integer"},
				},
				"$defs": map[string]any{"Node": map[string]any{
					"type":       "object",
					"properties": map[string]any{"next": map[string]any{"$ref": "#/$defs/Node"}},
				}},
			},
		},
		{Name: "get-user"},
	})
	assert.Equal(t, strings.TrimSpace(`
declare const tools: {
  /** Finds things. *\/ Quickly. */
  search(args: {
    /** What to find */
    query: string;
    sort?: "new" | "old";
    tags?: Array<string | null>;
  }): Promise<{
    count?: number;
    root?: {
      next?: unknown;
    };
  }>;
  "get-user"(args: {}): Promise<any>;
};`), got)
}
