package agents

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

type stubSkillStore struct {
	List func(context.Context, Principal) ([]Skill, error)
	Read func(context.Context, Principal, string, string) (string, error)
}

func (s stubSkillStore) ListSkills(ctx context.Context, who Principal) ([]Skill, error) {
	if s.List == nil {
		return nil, fmt.Errorf("skill store has no list function")
	}
	return s.List(ctx, who)
}

func (s stubSkillStore) ReadSkill(ctx context.Context, who Principal, name, file string) (string, error) {
	if s.Read == nil {
		return "", fmt.Errorf("skill store has no reader")
	}
	return s.Read(ctx, who, name, file)
}

// readSkillToolName and testSkillHint stand in for the skills package's tool
// name and hint.
const (
	readSkillToolName = "read_skill"
	testSkillHint     = "Read skills with read_skill."
)

// newTestSkillClient hands out a stub read_skill over a stub store; the real
// tool lives in the skills package, which this package's tests cannot import.
func newTestSkillClient(store stubSkillStore) SkillClient {
	return testSkillClient{store: store}
}

type testSkillClient struct{ store stubSkillStore }

func (c testSkillClient) ListSkills(ctx context.Context, who Principal) ([]Skill, error) {
	return c.store.ListSkills(ctx, who)
}

func (c testSkillClient) GetSkillHint() string { return testSkillHint }

func (c testSkillClient) GetSkillTools(who Principal, skills []Skill) []Tool {
	enabled := map[string]bool{}
	for _, skill := range skills {
		enabled[skill.Name] = true
	}
	return []Tool{&stubReadTool{
		BaseTool: &BaseTool{ToolUnion: responses.ToolUnion{OfFunction: &responses.FunctionTool{Name: readSkillToolName}}},
		store:    c.store, who: who, enabled: enabled,
	}}
}

// stubReadTool reads the run's enabled skills and nothing else.
type stubReadTool struct {
	*BaseTool
	store   stubSkillStore
	who     Principal
	enabled map[string]bool
}

func (t *stubReadTool) Execute(ctx context.Context, call *ToolCall) (*ToolCallResponse, error) {
	var in struct{ Name, File string }
	if err := json.Unmarshal([]byte(call.Arguments), &in); err != nil {
		return nil, err
	}
	if !t.enabled[in.Name] {
		return nil, fmt.Errorf("skill %q is not enabled for this run", in.Name)
	}
	content, err := t.store.ReadSkill(ctx, t.who, in.Name, in.File)
	if err != nil {
		return nil, err
	}
	return &ToolCallResponse{FunctionCallOutputMessage: &responses.FunctionCallOutputMessage{
		CallID: call.CallID,
		Output: responses.FunctionCallOutputContentUnion{OfString: &content},
	}}, nil
}
