package agents

import (
	"context"
)

type MCPToolset interface {
	GetName() string
	// ListTools lists the tools for a run in scope.
	ListTools(ctx context.Context, scope Scope) ([]Tool, error)
}
