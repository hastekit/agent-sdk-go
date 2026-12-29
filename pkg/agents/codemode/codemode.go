// Package codemode evaluates the scripts a model writes to call tools: code
// mode, or programmatic tool calling. The agent loop offers it to a model as
// one tool (see agents.CodeModeOptions).
//
// A script is never kept alive while its tools run. Runner.Run evaluates it
// from the start with the results it has been given so far, and stops when it
// is waiting for calls that have none. The caller runs those and evaluates the
// script again with their results added. So nothing but JSON is held between
// evaluations: a durable runtime can journal each one, and a run can pause on
// a call and resume in another process.
package codemode

import (
	"context"
	"time"
)

const (
	// DefaultTimeout is how long one evaluation may take unless Run.Timeout
	// says otherwise.
	DefaultTimeout = 5 * time.Second
	// DefaultMaxToolCalls is how many calls a script may make unless
	// Run.MaxToolCalls says otherwise.
	DefaultMaxToolCalls = 100
	// DefaultMaxLogBytes is how much a script may log unless Run.MaxLogBytes
	// says otherwise.
	DefaultMaxLogBytes = 64 << 10
)

// Runner evaluates scripts. Given the same Run it must return the same Step:
// a script is evaluated again from the start after each round of tool calls,
// and has to make the same calls in the same order each time.
type Runner interface {
	// Run evaluates a script. A script that fails is a Step with an Error; an
	// error of Run's own means the script could not be evaluated.
	Run(ctx context.Context, run *Run) (*Step, error)
}

// Run is one evaluation of a script.
type Run struct {
	Code string `json:"code"`
	// Tools are the names the script may call.
	Tools []string `json:"tools"`
	// Rounds are the results of the calls earlier evaluations returned, one
	// round for each Step, in the order of its Calls.
	Rounds [][]Result `json:"rounds,omitempty"`
	// StartedAt is the time the script reads, and seeds its random numbers.
	// Leave it zero on the first evaluation, and pass on Step.StartedAt after.
	StartedAt time.Time `json:"started_at,omitzero"`

	// Timeout bounds this evaluation. It does not include the tools' time.
	Timeout      time.Duration `json:"timeout,omitempty"`
	MaxToolCalls int           `json:"max_tool_calls,omitempty"`
	MaxLogBytes  int           `json:"max_log_bytes,omitempty"`
}

// Call is a tool call a script made.
type Call struct {
	Name string `json:"name"`
	// Arguments is a JSON object.
	Arguments string `json:"arguments"`
}

// Result is what a call came to.
type Result struct {
	// Output is the tool's output. A script gets it parsed when it is JSON,
	// and as a string otherwise.
	Output string `json:"output,omitempty"`
	// Error, when set, is thrown in the script in place of a result.
	Error string `json:"error,omitempty"`
}

// Step is where an evaluation stopped. With Calls, the script is waiting for
// their results. Without, it has ended.
type Step struct {
	Calls []Call `json:"calls,omitempty"`

	// Output is what the script returned: a string as it is, any other value
	// as JSON, and nothing for undefined.
	Output string `json:"output,omitempty"`
	// Error is why the script failed.
	Error string `json:"error,omitempty"`
	// Logs is what the script logged, a line for each call to console.
	Logs string `json:"logs,omitempty"`

	StartedAt time.Time `json:"started_at,omitzero"`
}
