package agentconfig_test

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/hastekit/agent-sdk-go/internal/testutil"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentconfig"
	"github.com/hastekit/agent-sdk-go/pkg/agents/mcpclient"
	"github.com/hastekit/agent-sdk-go/pkg/agents/skills"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// skillCatalog is a skills folder holding a skill for each name.
func skillCatalog(t *testing.T, names ...string) *skills.FSStore {
	t.Helper()
	root := t.TempDir()
	for _, name := range names {
		dir := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: "+name+"\n---\nbody"), 0o644))
	}
	store, err := skills.NewDirStore(root)
	require.NoError(t, err)
	return store
}

// picksBuilder offers configs four skills and two global servers, and gives
// tenant-a two servers of its own.
func picksBuilder(t *testing.T) *agentconfig.Builder {
	t.Helper()
	ctx := context.Background()
	skillStore := skillCatalog(t, "house-style", "legal-review", "my-notes", "my-extra")
	// Nothing listens at these endpoints: a server a run lists still reports a
	// status, so the statuses show which servers the agent has.
	userServers, err := mcpclient.NewFileStore(t.TempDir())
	require.NoError(t, err)
	mcpClient := mcpclient.NewClient(userServers, mcpclient.WithInlineServers(
		mcpclient.ServerConfig{Name: "docs", Endpoint: "http://127.0.0.1:1/mcp", Transport: mcpclient.TransportStreamableHTTP},
		mcpclient.ServerConfig{Name: "billing", Endpoint: "http://127.0.0.1:1/mcp", Transport: mcpclient.TransportStreamableHTTP},
	))
	for _, name := range []string{"notes", "extra"} {
		require.NoError(t, userServers.Put(ctx, "tenant-a", mcpclient.ServerConfig{Name: name, Endpoint: "https://" + name + ".invalid/mcp", Transport: mcpclient.TransportStreamableHTTP}))
	}
	builder, err := agentconfig.NewBuilder(agentconfig.Dependencies{
		Models: agentconfig.Models{testutil.FixtureModel: testutil.NewScriptedProvider()},
		Skills: skillStore,
		MCP:    mcpClient,
	})
	require.NoError(t, err)
	return builder
}

// A config agent has its picks and nothing else, every one always on, and
// reads no other skill of the catalog.
func TestPickedSkillsAreTheAgentsOnlySkillsAndAlwaysOn(t *testing.T) {
	builder := picksBuilder(t)
	agent := agents.NewAgent(&agents.AgentOptions{Name: "a", SkillClient: builder.SkillClient([]string{"house-style", "my-notes"})})

	listed, err := agent.ListSkills(context.Background(), "tenant-a", nil, agents.SkillSelection{Disable: []string{"house-style", "my-notes", "my-extra"}})
	require.NoError(t, err)
	enabled := map[string]bool{}
	alwaysOn := map[string]bool{}
	for _, skill := range listed {
		enabled[skill.Name] = skill.Enabled
		alwaysOn[skill.Name] = skill.AlwaysOn
	}
	assert.Equal(t, map[string]bool{"house-style": true, "my-notes": true}, enabled, "picks stay on whatever a run selects")
	assert.Equal(t, map[string]bool{"house-style": true, "my-notes": true}, alwaysOn)

	// Even a reader handed an unpicked skill, as a durable runtime's activity
	// could be, does not read it.
	reader := builder.SkillClient([]string{"house-style"}).GetSkillTools("tenant-a", nil, []agents.Skill{{Name: "legal-review"}})[0]
	_, err = reader.Execute(context.Background(), &agents.ToolCall{FunctionCallMessage: &responses.FunctionCallMessage{CallID: "c1", Name: skills.ReadSkillToolName, Arguments: `{"name":"legal-review"}`}})
	assert.Error(t, err, "an unpicked skill is not read")

	// Picking nothing gives the agent no skills at all.
	assert.Nil(t, builder.SkillClient(nil))
}

func TestPickedConnectorsAreTheAgentsOnlyServersAndAlwaysOn(t *testing.T) {
	builder := picksBuilder(t)
	client := builder.MCPClient(map[string]mcpclient.ToolFilter{"docs": {}, "notes": {}})
	names := func(selection agents.MCPSelection) []string {
		statuses, _, err := client.ListTools(context.Background(), "tenant-a", nil, selection)
		require.NoError(t, err)
		var listed []string
		for _, status := range statuses {
			listed = append(listed, status.Name)
		}
		sort.Strings(listed)
		return listed
	}
	assert.Equal(t, []string{"docs", "notes"}, names(agents.MCPSelection{}), "only the picks: no unpicked built-in, no other user server")
	assert.Equal(t, []string{"docs", "notes"}, names(agents.MCPSelection{Disable: []string{"docs", "notes", "extra"}}),
		"a run cannot turn a pick off")

	// Picking nothing gives the agent no servers at all.
	assert.Nil(t, builder.MCPClient(nil))
}

// Listed without connecting, a config agent's servers are its picks, all
// always on.
func TestConfigAgentsListTheirServersWithPicksAlwaysOn(t *testing.T) {
	builder := picksBuilder(t)
	client := builder.MCPClient(map[string]mcpclient.ToolFilter{"docs": {}, "notes": {}})
	lister, ok := client.(mcpclient.ServerLister)
	require.True(t, ok)
	listed, err := lister.ListServers(context.Background(), "tenant-a", nil)
	require.NoError(t, err)
	assert.Equal(t, []mcpclient.ListedServer{{Name: "docs", AlwaysOn: true}, {Name: "notes", AlwaysOn: true}}, listed)
}
