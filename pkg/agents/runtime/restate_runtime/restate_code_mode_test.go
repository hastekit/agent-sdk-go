package restate_runtime

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/codemode"
	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type countingRunner struct{ runs int }

func (r *countingRunner) Run(context.Context, *codemode.Run) (*codemode.Step, error) {
	r.runs++
	return &codemode.Step{}, nil
}

// A replay reads where an evaluation stopped from the journal, rather than
// evaluating the script again.
func TestCodeModeEvaluationIsAStep(t *testing.T) {
	journaled := &codemode.Step{Calls: []codemode.Call{{Name: "lookup", Arguments: "{}"}}}
	mockCtx := mocks.NewMockContext(t)
	mockCtx.EXPECT().Run(mock.Anything, mock.Anything, mock.Anything).RunAndReturn(
		func(_ func(restate.RunContext) (any, error), output any, _ ...restate.RunOption) error {
			*output.(**codemode.Step) = journaled
			return nil
		})

	evaluator := &countingRunner{}
	options := (&agents.CodeModeOptions{MaxToolCalls: 3, Runner: evaluator}).
		WithRunner(newRestateCodeRunner(restate.WithMockContext(mockCtx)))
	assert.Equal(t, 3, options.MaxToolCalls)

	step, err := options.Runner.Run(t.Context(), &codemode.Run{Code: "await tools.lookup()"})
	require.NoError(t, err)
	assert.Equal(t, journaled, step)
	assert.Zero(t, evaluator.runs)
}
