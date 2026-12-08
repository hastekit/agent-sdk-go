package restate_runtime

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/stretchr/testify/assert"
)

type plainTool struct{ *agents.BaseTool }

func (plainTool) Execute(context.Context, *agents.ToolCall) (*agents.ToolCallResponse, error) {
	return nil, nil
}

type subAgentTool struct{ plainTool }

func (subAgentTool) SubAgent() {}

// Every sub-agent call's step is tried once; every other tool's step keeps
// Restate's retries.
func TestSubAgentToolStepsAreTriedOnce(t *testing.T) {
	assert.Len(t, toolRunOptions(subAgentTool{plainTool{&agents.BaseTool{}}}, "research"), 2, "named, and tried once")
	assert.Len(t, toolRunOptions(plainTool{&agents.BaseTool{}}, "lookup"), 1, "named only")
}
