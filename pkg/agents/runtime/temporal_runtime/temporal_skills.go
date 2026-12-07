package temporal_runtime

import (
	"context"
	"fmt"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"go.temporal.io/sdk/workflow"
)

// TemporalSkillClient backs the agent's two skill activities with the agent's
// own SkillClient. Listing and reading run as activities, so only their
// serialized results enter workflow history and store access or credentials
// stay on the worker.
type TemporalSkillClient struct {
	client      agents.SkillClient
	broker      agents.StreamBroker
	middlewares []agents.ToolCallMiddleware
}

func NewTemporalSkillClient(client agents.SkillClient, broker agents.StreamBroker, middlewares ...agents.ToolCallMiddleware) *TemporalSkillClient {
	return &TemporalSkillClient{client: client, broker: broker, middlewares: middlewares}
}

func (c *TemporalSkillClient) ListSkills(ctx context.Context, namespace string, rc map[string]any) ([]agents.Skill, error) {
	return c.client.ListSkills(ctx, namespace, rc)
}

// ExecuteSkillTool runs the client's skill tool the call names, built for the
// run's enabled skills, with tracing and middleware, inside the activity and
// never during replay.
func (c *TemporalSkillClient) ExecuteSkillTool(ctx context.Context, namespace string, rc map[string]any, skills []agents.Skill, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
	tool := FindSkillTool(c.client.GetSkillTools(namespace, rc, skills), call.Name)
	if tool == nil {
		return nil, fmt.Errorf("skill client has no tool %q", call.Name)
	}
	return NewTemporalTool(tool, c.broker, c.middlewares...).Execute(ctx, call)
}

// FindSkillTool returns the tool named name, or nil.
func FindSkillTool(tools []agents.Tool, name string) agents.Tool {
	for _, tool := range tools {
		if tool == nil {
			continue
		}
		if d := tool.GetToolDescriptor(); d != nil && d.ToolUnion.OfFunction != nil && d.ToolUnion.OfFunction.Name == name {
			return tool
		}
	}
	return nil
}

// temporalSkillClientProxy is the workflow-side client that schedules those
// activities. It asks the agent's client for its skill tools only for their
// descriptors: calls go to the ExecuteSkillTool activity.
type temporalSkillClientProxy struct {
	ctx    workflow.Context
	prefix string
	client agents.SkillClient
}

var _ agents.SkillClient = (*temporalSkillClientProxy)(nil)

// GetSkillHint is the agent's client's own hint.
func (s *temporalSkillClientProxy) GetSkillHint() string { return s.client.GetSkillHint() }

func (s *temporalSkillClientProxy) ListSkills(_ context.Context, namespace string, rc map[string]any) ([]agents.Skill, error) {
	var skills []agents.Skill
	err := workflow.ExecuteActivity(s.ctx, s.prefix+"_ListSkills", namespace, rc).Get(s.ctx, &skills)
	return skills, err
}

func (s *temporalSkillClientProxy) GetSkillTools(namespace string, rc map[string]any, skills []agents.Skill) []agents.Tool {
	return NewTemporalSkillToolProxies(s.client.GetSkillTools(namespace, rc, skills), func(call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		var out *agents.ToolCallResponse
		err := workflow.ExecuteActivity(s.ctx, s.prefix+"_ExecuteSkillTool", namespace, rc, skills, call).Get(s.ctx, &out)
		return out, err
	})
}

// NewTemporalSkillToolProxies is the workflow side of a skill client's tools:
// each tool, built in the workflow, describes itself, and execute runs each
// call in the activity that runs the real tool. A nil tool stays nil, so the
// agent reports it.
func NewTemporalSkillToolProxies(tools []agents.Tool, execute func(call *agents.ToolCall) (*agents.ToolCallResponse, error)) []agents.Tool {
	proxies := make([]agents.Tool, len(tools))
	for i, tool := range tools {
		if tool != nil {
			proxies[i] = &skillToolProxy{Tool: tool, execute: execute}
		}
	}
	return proxies
}

type skillToolProxy struct {
	agents.Tool
	execute func(call *agents.ToolCall) (*agents.ToolCallResponse, error)
}

func (t *skillToolProxy) Execute(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
	return t.execute(call)
}
