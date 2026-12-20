package skills_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/skills"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

type promptRecorder struct{ skills []agents.Skill }

func (p *promptRecorder) GetPrompt(_ context.Context, d *agents.Dependencies) (string, error) {
	p.skills = d.Skills
	return "Use your skills", nil
}

type doneLLM struct{}

func (doneLLM) NewStreamingResponses(_ context.Context, _ *agents.ModelCall, _ *responses.Request, _ func(*responses.ResponseChunk)) (*responses.Response, error) {
	return &responses.Response{}, nil
}

// A folder store is shared by every agent and namespace, and a skill added on
// disk reaches each agent on its next listing.
func TestStoreIsSharedAcrossAgents(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := skills.NewDirStore(dir)
	require.NoError(t, err)
	var configured []*agents.Agent
	for _, name := range []string{"reviewer", "writer"} {
		configured = append(configured, agents.NewAgent(&agents.AgentOptions{Name: name, SkillClient: skills.NewClient(store)}))
	}
	for _, agent := range configured {
		catalog, err := agent.ListSkills(ctx, agents.Scope{Principal: agents.Principal{Namespace: "tenant"}}, agents.SkillSelection{})
		require.NoError(t, err)
		require.Empty(t, catalog)
	}
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "review"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "review", "SKILL.md"), []byte("---\nname: review\ndescription: Review work\n---\nInstructions"), 0o644))
	for _, agent := range configured {
		for _, namespace := range []string{"tenant", "other"} {
			catalog, err := agent.ListSkills(ctx, agents.Scope{Principal: agents.Principal{Namespace: namespace}}, agents.SkillSelection{})
			require.NoError(t, err)
			require.Len(t, catalog, 1)
			require.True(t, catalog[0].Enabled, "on unless a run turns it off")
			catalog, err = agent.ListSkills(ctx, agents.Scope{Principal: agents.Principal{Namespace: namespace}}, agents.SkillSelection{Disable: []string{"review"}})
			require.NoError(t, err)
			require.False(t, catalog[0].Enabled, "a run may turn a store's skill off")
		}
	}

	prompt := &promptRecorder{}
	agent := agents.NewAgent(&agents.AgentOptions{Name: "tester", SkillClient: skills.NewClient(store), Instruction: prompt}).WithLLM(doneLLM{})
	_, err = agent.Run(ctx, &agents.AgentInput{Principal: agents.Principal{Namespace: "tenant"}})
	require.NoError(t, err)
	require.Len(t, prompt.skills, 1)
	require.Equal(t, "review", prompt.skills[0].Name)
}
