package agents

import (
	"context"
)

type MCPToolset interface {
	GetName() string
	// ListTools lists the tools for a run acting for who.
	ListTools(ctx context.Context, who Principal) ([]Tool, error)
}
