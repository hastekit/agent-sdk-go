package temporal_agent_builder

import (
	"context"
	"fmt"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentconfig"
	"github.com/hastekit/agent-sdk-go/pkg/agents/runtime/temporal_runtime"
	"go.temporal.io/sdk/workflow"
)

const (
	listSkillsActivity = WorkflowName + "_ListSkillsActivity"
	skillToolActivity  = WorkflowName + "_SkillToolActivity"
)

// SkillListInput is the skill listing activity's input: the config's skill
// picks and the run's principal.
type SkillListInput struct {
	Skills    []string         `json:"skills"`
	Principal agents.Principal `json:"principal"`
}

// SkillToolInput is the skill tool activity's input: the picks, the run's
// enabled skills, and the tool call it answers.
type SkillToolInput struct {
	Skills    []string         `json:"skills"`
	Principal agents.Principal `json:"principal"`
	Enabled   []agents.Skill   `json:"enabled"`
	Call      *agents.ToolCall `json:"call"`
}

// skillClient rebuilds the config's skill client: the Builder's catalog
// filtered to the picks.
func (a *AgentBuilder) skillClient(names []string) (*temporal_runtime.TemporalSkillClient, error) {
	client := a.builder.SkillClient(names)
	if client == nil {
		return nil, configError(fmt.Errorf("%w: the worker has no skill catalog for this agent's skills", agentconfig.ErrInvalid))
	}
	return temporal_runtime.NewTemporalSkillClient(client, a.broker, agents.ToolCallMiddlewaresOf(a.builder.Middlewares())...), nil
}

// ListSkills lists the picked skills.
func (a *AgentBuilder) ListSkills(ctx context.Context, in *SkillListInput) ([]agents.Skill, error) {
	client, err := a.skillClient(in.Skills)
	if err != nil {
		return nil, err
	}
	return client.ListSkills(ctx, in.Principal)
}

// ExecuteSkillTool runs the config's skill tool for one call; a skill left
// out of the picks is not found.
func (a *AgentBuilder) ExecuteSkillTool(ctx context.Context, in *SkillToolInput) (*agents.ToolCallResponse, error) {
	client, err := a.skillClient(in.Skills)
	if err != nil {
		return nil, err
	}
	return client.ExecuteSkillTool(ctx, in.Principal, in.Enabled, in.Call)
}

// skillClientProxy is the workflow-side skill client: listing and reading run
// in activities carrying the config's skill picks. It asks the config's
// client for its skill tools only for their descriptors.
type skillClientProxy struct {
	ctx    workflow.Context
	skills []string
	client agents.SkillClient
}

var _ agents.SkillClient = (*skillClientProxy)(nil)

// GetSkillHint is the config's client's own hint.
func (s *skillClientProxy) GetSkillHint() string { return s.client.GetSkillHint() }

func newSkillClientProxy(ctx workflow.Context, skills []string, client agents.SkillClient) agents.SkillClient {
	return &skillClientProxy{ctx: ctx, skills: skills, client: client}
}

func (s *skillClientProxy) ListSkills(_ context.Context, who agents.Principal) ([]agents.Skill, error) {
	var skills []agents.Skill
	err := workflow.ExecuteActivity(s.ctx, listSkillsActivity, &SkillListInput{Skills: s.skills, Principal: who}).Get(s.ctx, &skills)
	return skills, err
}

// GetSkillTools runs each skill tool call in the skill tool activity.
func (s *skillClientProxy) GetSkillTools(who agents.Principal, skills []agents.Skill) []agents.Tool {
	return temporal_runtime.NewTemporalSkillToolProxies(s.client.GetSkillTools(who, skills), func(call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		var out *agents.ToolCallResponse
		input := &SkillToolInput{Skills: s.skills, Principal: who, Enabled: skills, Call: call}
		err := workflow.ExecuteActivity(s.ctx, skillToolActivity, input).Get(s.ctx, &out)
		return out, err
	})
}
