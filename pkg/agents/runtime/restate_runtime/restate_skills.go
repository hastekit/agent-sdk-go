package restate_runtime

import (
	"context"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	restate "github.com/restatedev/sdk-go"
)

// RestateSkillClient wraps the agent's SkillClient: listings run in a Restate
// run step, and each call to one of the client's skill tools runs in one,
// like any other tool, so store access stays inside the step and only results are journaled.
type RestateSkillClient struct {
	restateCtx  restate.WorkflowContext
	client      agents.SkillClient
	broker      agents.StreamBroker
	middlewares []agents.ToolCallMiddleware
}

var _ agents.SkillClient = (*RestateSkillClient)(nil)

// GetSkillHint is the client's own hint.
func (s *RestateSkillClient) GetSkillHint() string { return s.client.GetSkillHint() }

func NewRestateSkillClient(restateCtx restate.WorkflowContext, client agents.SkillClient, broker agents.StreamBroker, middlewares ...agents.ToolCallMiddleware) *RestateSkillClient {
	return &RestateSkillClient{restateCtx: restateCtx, client: client, broker: broker, middlewares: middlewares}
}

func (s *RestateSkillClient) ListSkills(_ context.Context, namespace string, rc map[string]any) ([]agents.Skill, error) {
	return restate.Run(s.restateCtx, func(ctx restate.RunContext) ([]agents.Skill, error) {
		return s.client.ListSkills(ctx, namespace, rc)
	}, restate.WithName("ListSkills"))
}

// GetSkillTools wraps each of the client's skill tools so every call runs in
// a step, with tracing and middleware, once and never on replay.
func (s *RestateSkillClient) GetSkillTools(namespace string, rc map[string]any, skills []agents.Skill) []agents.Tool {
	tools := s.client.GetSkillTools(namespace, rc, skills)
	wrapped := make([]agents.Tool, len(tools))
	for i, tool := range tools {
		if tool != nil {
			wrapped[i] = NewRestateTool(s.restateCtx, tool, s.broker, s.middlewares...)
		}
	}
	return wrapped
}
