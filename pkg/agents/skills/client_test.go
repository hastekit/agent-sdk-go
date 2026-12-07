package skills

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

// recordingStore lists nothing and records each read.
type recordingStore struct{ reads []string }

func (s *recordingStore) ListSkills(context.Context, string, map[string]any) ([]agents.Skill, error) {
	return nil, nil
}

func (s *recordingStore) ReadSkill(_ context.Context, namespace string, rc map[string]any, name, file string) (string, error) {
	s.reads = append(s.reads, namespace+"/"+name+":"+file)
	return name + " content", nil
}

func readCall(args string) *agents.ToolCall {
	return &agents.ToolCall{FunctionCallMessage: &responses.FunctionCallMessage{ID: "fc_1", CallID: "call_1", Name: ReadSkillToolName, Arguments: args}}
}

func TestReadSkillReadsOnlyEnabledSkills(t *testing.T) {
	store, err := NewFSStore(fstest.MapFS{
		"review/SKILL.md": {Data: skillFile("review", "Review it")},
		"deploy/SKILL.md": {Data: skillFile("deploy", "Ship it")},
	})
	require.NoError(t, err)
	reader := NewClient(store).GetSkillTools("tenant", nil, []agents.Skill{{Name: "review"}})[0]
	out, err := reader.Execute(t.Context(), readCall(`{"name":"review"}`))
	require.NoError(t, err)
	require.Equal(t, "Review it", *out.Output.OfString)
	require.Equal(t, "call_1", out.CallID)
	_, err = reader.Execute(t.Context(), readCall(`{"name":"deploy"}`))
	require.ErrorContains(t, err, "not enabled", "a skill the run did not enable is not read")
}

// Within an enabled skill any file is readable, listed or not, as long as the
// path stays in the skill's folder. Namespace and run context reach the store.
func TestReadSkillKeepsPathsInTheSkill(t *testing.T) {
	store := &recordingStore{}
	reader := NewClient(store).GetSkillTools("tenant", map[string]any{"user": "alice"}, []agents.Skill{{Name: "help"}})[0]
	for _, args := range []string{`{"name":"help"}`, `{"name":"help","file":"refs/help.md"}`, `{"name":"help","file":"private.txt"}`} {
		_, err := reader.Execute(t.Context(), readCall(args))
		require.NoError(t, err, args)
	}
	for _, args := range []string{`{"name":"drafts"}`, `{"name":"help","file":"../refs/help.md"}`, `{"name":"help","file":"/etc/passwd"}`, `{"name":"help","file":"refs\\help.md"}`, `not json`} {
		_, err := reader.Execute(t.Context(), readCall(args))
		require.Error(t, err, args)
	}
	require.Equal(t, []string{"tenant/help:", "tenant/help:refs/help.md", "tenant/help:private.txt"}, store.reads)
}

func TestReadSkillIsAReadOnlyTool(t *testing.T) {
	descriptor := NewClient(&recordingStore{}).GetSkillTools("", nil, nil)[0].GetToolDescriptor()
	require.Equal(t, ReadSkillToolName, descriptor.ToolUnion.OfFunction.Name)
	require.True(t, descriptor.Annotations.IsReadOnly())
	require.False(t, descriptor.RequiresApproval)
}
