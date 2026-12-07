package temporal_runtime

import (
	"context"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/skills"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

func TestSkillStoreUsesActivities(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	client := &activitySkillStore{t: t}
	opts := &agents.AgentOptions{Name: "helper", SkillClient: skills.NewClient(client), History: history.NewConversationManager(history.NewInMemoryConversationPersistence())}
	acts := NewTemporalAgent(nil, opts, nil).GetActivities()
	for _, suffix := range []string{"_ListSkills", "_ExecuteSkillTool"} {
		name := "helper_Skills" + suffix
		require.Contains(t, acts, name)
		env.RegisterActivityWithOptions(acts[name], activity.RegisterOptions{Name: name})
	}
	env.ExecuteWorkflow(func(ctx workflow.Context) (string, error) {
		ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute})
		proxy := &temporalSkillClientProxy{ctx: ctx, prefix: "helper_Skills", client: opts.SkillClient}
		rc := map[string]any{"user": "alice"}
		skills, err := proxy.ListSkills(context.Background(), "tenant", rc)
		if err != nil {
			return "", err
		}
		require.Len(t, skills, 1)
		require.True(t, skills[0].AlwaysOn)
		reader := proxy.GetSkillTools("tenant", rc, skills)[0]
		// The client's reader, run in the activity, refuses a skill the run did not enable.
		_, err = reader.Execute(context.Background(), &agents.ToolCall{FunctionCallMessage: &responses.FunctionCallMessage{Name: "read_skill", CallID: "c0", Arguments: `{"name":"other"}`}})
		require.ErrorContains(t, err, "not enabled")
		resp, err := reader.Execute(context.Background(), &agents.ToolCall{FunctionCallMessage: &responses.FunctionCallMessage{Name: "read_skill", CallID: "c1", Arguments: `{"name":"review","file":"ref.md"}`}})
		if err != nil {
			return "", err
		}
		require.Equal(t, "c1", resp.CallID)
		return *resp.Output.OfString, nil
	})
	require.NoError(t, env.GetWorkflowError())
	var result string
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "instructions", result)
	require.Equal(t, 1, client.listed)
	require.Equal(t, 1, client.read)
}

type activitySkillStore struct {
	t            *testing.T
	listed, read int
}

func (s *activitySkillStore) ListSkills(ctx context.Context, namespace string, rc map[string]any) ([]agents.Skill, error) {
	require.True(s.t, activity.IsActivity(ctx))
	require.Equal(s.t, "tenant", namespace)
	require.NotContains(s.t, rc, "Namespace")
	s.listed++
	require.Equal(s.t, "alice", rc["user"])
	return []agents.Skill{{Name: "review", AlwaysOn: true}}, nil
}

// ReadSkill runs inside the activity, only for a skill the run enabled.
func (s *activitySkillStore) ReadSkill(ctx context.Context, namespace string, rc map[string]any, name, file string) (string, error) {
	require.True(s.t, activity.IsActivity(ctx))
	require.Equal(s.t, "tenant", namespace)
	require.NotContains(s.t, rc, "Namespace")
	s.read++
	require.Equal(s.t, "review", name)
	require.Equal(s.t, "ref.md", file)
	return "instructions", nil
}
