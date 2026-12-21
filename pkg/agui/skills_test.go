package agui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/skills"
	"github.com/stretchr/testify/require"
)

func TestSkillSelectionInput(t *testing.T) {
	// A legacy enable list is ignored: skills are on unless disabled.
	for _, raw := range []string{`{"skills":{"enable":["review"],"disable":["draft"]}}`, `{"skills":{"disable":13}}`} {
		var fp map[string]any
		require.NoError(t, json.Unmarshal([]byte(raw), &fp))
		in := RunAgentInput{ForwardedProps: fp}
		selection, err := in.SkillSelection()
		if raw == `{"skills":{"disable":13}}` {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
			require.Equal(t, []string{"draft"}, selection.Disable)
		}
	}
}

// skillAgents is a registry of named agents for HTTP tests.
type skillAgents map[string]*agents.Agent

func (s skillAgents) AgentNames(context.Context, agents.Principal) ([]string, error) {
	var names []string
	for name := range s {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}
func (s skillAgents) Agent(_ context.Context, _ agents.Principal, name string) (*agents.Agent, bool, error) {
	agent, ok := s[name]
	return agent, ok, nil
}

// skillFolder is a skills folder holding a skill for each name.
func skillFolder(t *testing.T, names ...string) *skills.FSStore {
	t.Helper()
	root := t.TempDir()
	for _, name := range names {
		dir := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: About "+name+"\n---\nInstructions"), 0o644))
	}
	store, err := skills.NewDirStore(root)
	require.NoError(t, err)
	return store
}

// alwaysOn marks some of a store's skills always on, as a host's store marks
// its own built-ins.
type alwaysOn struct {
	skills.Store
	names []string
}

func (s alwaysOn) ListSkills(ctx context.Context, who agents.Principal) ([]agents.Skill, error) {
	listed, err := s.Store.ListSkills(ctx, who)
	for i := range listed {
		listed[i].AlwaysOn = slices.Contains(s.names, listed[i].Name)
	}
	return listed, err
}

// Each agent lists its own skills, split into those always on and those a run
// may turn off. Nothing uploads or changes skills over HTTP.
func TestAgentSkillsRoute(t *testing.T) {
	store := skillFolder(t, "review", "style")
	registry := skillAgents{
		"reviewer": agents.NewAgent(&agents.AgentOptions{Name: "reviewer", SkillClient: skills.NewClient(alwaysOn{Store: store, names: []string{"review"}})}),
		"plain":    agents.NewAgent(&agents.AgentOptions{Name: "plain"}),
	}
	handler := NewHandler(registry, WithPrincipalResolver(func(*http.Request) (agents.Principal, error) { return agents.Principal{Namespace: "tenant"}, nil }))
	get := func(path string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		return recorder
	}

	recorder := get("/agents/reviewer/skills")
	require.Equal(t, http.StatusOK, recorder.Code)
	require.JSONEq(t, `{"skills":[{"name":"review","description":"About review"}],"optional":[{"name":"style","description":"About style"}]}`, recorder.Body.String())
	recorder = get("/agents/plain/skills")
	require.Equal(t, http.StatusOK, recorder.Code)
	require.JSONEq(t, `{"skills":[],"optional":[]}`, recorder.Body.String())
	require.Equal(t, http.StatusNotFound, get("/agents/nobody/skills").Code)

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(method, "/skills", nil))
		require.Equal(t, http.StatusNotFound, recorder.Code, "no skill management routes")
	}
}
