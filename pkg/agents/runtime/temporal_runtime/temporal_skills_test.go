package temporal_runtime_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/runtime/temporal_runtime"
	"github.com/hastekit/agent-sdk-go/pkg/agents/skills"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/converter"
)

func skillSource(t *testing.T) *skills.FSStore {
	t.Helper()

	root := t.TempDir()
	dir := filepath.Join(root, "changelog")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(
		"---\nname: changelog\ndescription: Write a release changelog entry.\n---\n\nGroup by Added and Fixed.\n"), 0o644))
	client, err := skills.NewDirStore(root, skills.WithMountPath("/skills"))
	require.NoError(t, err)
	return client
}

// The agent adds the tool that reads its skills itself, so it never appears in
// AgentOptions.Tools. Without an activity registered under its name, the
// workflow's first read_skill call fails on an unknown activity type.
func TestGetActivities_RegistersTheSkillActivities(t *testing.T) {
	options := &agents.AgentOptions{
		Name:        "Release_Agent",
		SkillClient: skills.NewClient(skillSource(t)),
		History:     history.NewConversationManager(history.NewInMemoryConversationPersistence()),
	}

	activities := temporal_runtime.NewTemporalAgent(nil, options, nil).GetActivities()

	assert.Contains(t, activities, "Release_Agent_Skills_ListSkills")
	assert.Contains(t, activities, "Release_Agent_Skills_ExecuteSkillTool")
}

func TestGetActivities_RegistersNothingExtraWithoutSkills(t *testing.T) {
	options := &agents.AgentOptions{
		Name:    "Plain_Agent",
		History: history.NewConversationManager(history.NewInMemoryConversationPersistence()),
	}

	activities := temporal_runtime.NewTemporalAgent(nil, options, nil).GetActivities()

	assert.NotContains(t, activities, "Plain_Agent_read_skill_ExecuteToolActivity")
	assert.NotContains(t, activities, "Plain_Agent_Skills_ListSkills")
}

// The workflow builds the prompt's Dependencies and the activity renders them
// on the worker, so the skills and the hint introducing them have to survive
// Temporal's data converter — a section the model never sees is a skill it
// never uses.
func TestDependencies_CarrySkillsAcrossTheActivityBoundary(t *testing.T) {
	registry := skillSource(t)
	listed, err := registry.ListSkills(context.Background(), agents.Scope{Principal: agents.Principal{Namespace: "default"}})
	require.NoError(t, err)
	hint := skills.NewClient(registry).GetSkillHint()

	payload, err := converter.GetDefaultDataConverter().ToPayload(&agents.Dependencies{
		Skills:    listed,
		SkillHint: hint,
	})
	require.NoError(t, err)

	var got agents.Dependencies
	require.NoError(t, converter.GetDefaultDataConverter().FromPayload(payload, &got))

	require.Len(t, got.Skills, 1)
	assert.Equal(t, "changelog", got.Skills[0].Name)
	assert.Equal(t, "Write a release changelog entry.", got.Skills[0].Description)
	assert.Equal(t, "/skills/changelog/SKILL.md", got.Skills[0].FileLocation)
	assert.Equal(t, hint, got.SkillHint)
	assert.Contains(t, got.SkillHint, skills.ReadSkillToolName)
}
