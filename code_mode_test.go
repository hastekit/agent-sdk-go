package sdk

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hastekit/agent-sdk-go/pkg/agents/codemode"
	"github.com/stretchr/testify/assert"
)

type codeTree struct {
	ID       uuid.UUID  `json:"id"`
	Made     time.Time  `json:"made"`
	Children []codeTree `json:"children,omitempty"`
}

type noInput struct{}

func outputDeclaration[S any]() string {
	tool := NewTool(func(context.Context, noInput) (out S, _ error) { return out, nil }, WithName("t"))
	return codemode.Declarations([]codemode.Tool{{Name: "t", Output: tool.GetToolDescriptor().OutputSchema}})
}

// A function tool says what it returns, whatever Go type that is.
func TestFunctionToolOutputSchema(t *testing.T) {
	assert.Contains(t, outputDeclaration[codeTree](), "Promise<{\n    children?: Array<")
	assert.Contains(t, outputDeclaration[codeTree](), "id: string;\n    made: string;")
	assert.Contains(t, outputDeclaration[[]string](), "Promise<Array<string>>")
	assert.Contains(t, outputDeclaration[string](), "Promise<string>")
	assert.Contains(t, outputDeclaration[*codeTree](), "children?")
	assert.Contains(t, outputDeclaration[json.RawMessage](), "Promise<any>")
	assert.Contains(t, outputDeclaration[any](), "Promise<any>")
	assert.Contains(t, outputDeclaration[chan int](), "Promise<any>")
	assert.Contains(t, outputDeclaration[map[string]int](), "Promise<Record<string, number>>")
}
