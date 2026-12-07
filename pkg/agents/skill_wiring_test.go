package agents

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

func testSkillStore() stubSkillStore {
	return stubSkillStore{List: func(context.Context, string, map[string]any) ([]Skill, error) {
		return []Skill{{Name: "pdf", Description: "Fill and read PDF forms.", AlwaysOn: true}}, nil
	}, Read: func(_ context.Context, _ string, _ map[string]any, name, file string) (string, error) {
		if file != "" {
			return "field syntax\n", nil
		}
		return "Use pdftk for forms.", nil
	}}
}

func TestAgentBuildsSkillToolsPerRun(t *testing.T) {
	agent := NewAgent(&AgentOptions{Name: "skilled", SkillClient: newTestSkillClient(testSkillStore())})
	tools, skills, hint, err := agent.prepareSkills(context.Background(), &AgentInput{}, agent.tools)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || functionName(tools[0]) != readSkillToolName {
		t.Fatalf("tools: %v", tools)
	}
	if len(skills) != 1 || skills[0].Name != "pdf" || hint != testSkillHint {
		t.Fatalf("skills=%v hint=%q", skills, hint)
	}
	if len(agent.tools) != 0 {
		t.Fatal("mutated shared tools")
	}
}
func TestAgentWithoutSkillsIsUnchanged(t *testing.T) {
	agent := NewAgent(&AgentOptions{Name: "plain"})
	tools, skills, hint, err := agent.prepareSkills(context.Background(), &AgentInput{}, nil)
	if err != nil || len(tools) != 0 || len(skills) != 0 || hint != "" {
		t.Fatalf("%v %v %q %v", tools, skills, hint, err)
	}
}

// toolsSkillClient lists one skill and hands out the given tools.
type toolsSkillClient struct{ tools []Tool }

func (c toolsSkillClient) ListSkills(context.Context, string, map[string]any) ([]Skill, error) {
	return []Skill{{Name: "pdf"}}, nil
}

func (c toolsSkillClient) GetSkillTools(string, map[string]any, []Skill) []Tool { return c.tools }

func (c toolsSkillClient) GetSkillHint() string { return "" }

func namedTool(name string) Tool {
	return &stubReadTool{BaseTool: &BaseTool{ToolUnion: responses.ToolUnion{OfFunction: &responses.FunctionTool{Name: name}}}}
}

func TestAgentAddsEverySkillToolAndChecksTheirNames(t *testing.T) {
	ctx := context.Background()
	agent := NewAgent(&AgentOptions{Name: "skilled", SkillClient: toolsSkillClient{tools: []Tool{namedTool(readSkillToolName), namedTool("search_skill")}}})
	tools, _, _, err := agent.prepareSkills(ctx, &AgentInput{}, nil)
	if err != nil || len(tools) != 2 || functionName(tools[1]) != "search_skill" {
		t.Fatalf("tools=%v err=%v", tools, err)
	}
	// An agent tool may not share a skill tool's name.
	if _, _, _, err := agent.prepareSkills(ctx, &AgentInput{}, []Tool{namedTool("search_skill")}); err == nil {
		t.Fatal("a tool clashing with a skill tool was accepted")
	}
	// The agent knows no tool by name: a client may hand out any tools, or
	// none, but each needs its own name.
	for _, ok := range [][]Tool{nil, {namedTool("search_skill")}} {
		agent := NewAgent(&AgentOptions{Name: "skilled", SkillClient: toolsSkillClient{tools: ok}})
		if _, _, _, err := agent.prepareSkills(ctx, &AgentInput{}, nil); err != nil {
			t.Fatalf("skill tools %v: %v", ok, err)
		}
	}
	for _, bad := range [][]Tool{{namedTool(readSkillToolName), namedTool(readSkillToolName)}, {namedTool(readSkillToolName), nil}, {namedTool("")}} {
		agent := NewAgent(&AgentOptions{Name: "skilled", SkillClient: toolsSkillClient{tools: bad}})
		if _, _, _, err := agent.prepareSkills(ctx, &AgentInput{}, nil); err == nil {
			t.Fatalf("skill tools %v were accepted", bad)
		}
	}
}
