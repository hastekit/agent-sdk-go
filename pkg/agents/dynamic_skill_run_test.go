package agents_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/prompts"
	"github.com/hastekit/agent-sdk-go/pkg/agents/skills"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

func TestDynamicSkillRunAdvertisesAndReadsOneSnapshot(t *testing.T) {
	set := &runSkillClient{t: t}
	llm := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("read1", "read_skill", `{"name":"review"}`),
		toolCallResponse("read2", "read_skill", `{"name":"review","file":"check.md"}`),
		textResponse("ready"),
	}}
	agent := agents.NewAgent(&agents.AgentOptions{Name: "reviewer", SkillClient: set, Instruction: prompts.New("Use skills.", prompts.WithResolver(prompts.DefaultResolvers()...))}).WithLLM(llm)
	out := runAgent(t, agent, &agents.AgentInput{Principal: agents.Principal{Namespace: "test"}, ThreadID: "dynamic-skills", Message: userMessage("review the release"), Skills: agents.SkillSelection{Disable: []string{"secret"}}})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	require.Equal(t, 1, set.lists)
	require.Equal(t, 2, set.reads)
	encoded, err := json.Marshal(llm.request(0))
	require.NoError(t, err)
	require.Contains(t, string(encoded), "review")
	require.NotContains(t, string(encoded), "secret")
	encoded, err = json.Marshal(llm.request(2))
	require.NoError(t, err)
	require.Contains(t, string(encoded), "review instructions")
}

type runSkillClient struct {
	t            *testing.T
	lists, reads int
}

func (s *runSkillClient) ListSkills(context.Context, agents.Scope) ([]agents.Skill, error) {
	s.lists++
	return []agents.Skill{{Name: "review", Description: "Review releases"}, {Name: "secret", Description: "Hidden by the run's selection"}}, nil
}

func (s *runSkillClient) GetSkillTools(scope agents.Scope, enabled []agents.Skill) []agents.Tool {
	// The run's selection disabled "secret", so the reader is never given it.
	require.Len(s.t, enabled, 1)
	require.Equal(s.t, "review", enabled[0].Name)
	return skills.NewClient(s).GetSkillTools(agents.Scope{Principal: agents.Principal{Namespace: "test"}}, enabled)
}

func (s *runSkillClient) GetSkillHint() string { return skills.NewClient(s).GetSkillHint() }

// ReadSkill makes runSkillClient its own store too.
func (s *runSkillClient) ReadSkill(_ context.Context, scope agents.Scope, name, _ string) (string, error) {
	s.reads++
	require.Equal(s.t, "review", name)
	return "review instructions", nil
}
