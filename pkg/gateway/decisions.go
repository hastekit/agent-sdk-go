package gateway

import (
	"context"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/decisions"
)

func (g *LLMGateway) handleDecisionRequest(ctx context.Context, providerName llm.ProviderName, p llm.Provider, in *decisions.Request) (*decisions.Response, error) {
	if err := in.Validate(); err != nil {
		return nil, err
	}
	resp, err := p.NewDecision(ctx, in)
	if err != nil {
		return nil, err
	}
	if resp.Provider == "" {
		resp.Provider = string(providerName)
	}
	if resp.Model == "" {
		resp.Model = in.Model
	}
	return resp, nil
}
