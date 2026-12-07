package skills

import (
	"context"
	"fmt"
	"io/fs"
	"strings"

	"github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
)

// ReadSkillToolName is the name of the tool NewClient hands out. Its hint
// names the same tool, so the two never drift apart.
const ReadSkillToolName = "read_skill"

// skillHint tells the model how to read the skills NewClient serves.
const skillHint = "Read enabled skills using " + ReadSkillToolName + " with the exact name listed. Pass file to read a bundled resource."

type readInput struct {
	Name string `json:"name"`
	File string `json:"file,omitempty"`
}

func readToolDescriptor() *agents.BaseTool {
	return &agents.BaseTool{
		ToolUnion: responses.ToolUnion{
			OfFunction: &responses.FunctionTool{
				Name:        ReadSkillToolName,
				Description: utils.Ptr("Read a skill's instructions. Call this with the name of a skill listed in <available_skills> before doing the kind of work that skill covers. A skill may bundle extra files (references, scripts); read one by passing its path in `file`."),
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"name": map[string]string{
							"type":        "string",
							"description": "Name of the skill to read, exactly as listed in <available_skills>",
						},
						"file": map[string]string{
							"type":        "string",
							"description": "Optional path of a file in the skill's folder to read instead, relative to that folder, as the skill's instructions refer to it. Omit this to read the instructions, which is what tells you whether there is anything else worth reading.",
						},
					},
					"required": []string{"name"},
				},
			},
		},
		RequiresApproval: false,
		// Sources are read-only but may resolve content remotely.
		Annotations: &agents.ToolAnnotations{
			Title:           "Read skill",
			ReadOnlyHint:    utils.Ptr(true),
			DestructiveHint: utils.Ptr(false),
			IdempotentHint:  utils.Ptr(true),
			OpenWorldHint:   utils.Ptr(true),
		},
	}
}

func readResponse(params *agents.ToolCall, output string) *agents.ToolCallResponse {
	return &agents.ToolCallResponse{
		FunctionCallOutputMessage: &responses.FunctionCallOutputMessage{
			ID:     params.ID,
			CallID: params.CallID,
			Output: responses.FunctionCallOutputContentUnion{
				OfString: utils.Ptr(output),
			},
		},
	}
}

// readTool is read_skill for one run. It reads only the run's enabled skills,
// and only paths that stay inside a skill's folder; within an enabled skill
// any file is readable.
type readTool struct {
	*agents.BaseTool
	store      Store
	namespace  string
	runContext map[string]any
	enabled    map[string]bool
}

func newReadTool(store Store, namespace string, runContext map[string]any, skills []agents.Skill) *readTool {
	enabled := make(map[string]bool, len(skills))
	for _, skill := range skills {
		enabled[skill.Name] = true
	}
	return &readTool{BaseTool: readToolDescriptor(), store: store, namespace: namespace, runContext: runContext, enabled: enabled}
}

func (t *readTool) Execute(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
	var in readInput
	if err := sonic.Unmarshal([]byte(call.Arguments), &in); err != nil {
		return nil, err
	}
	if !t.enabled[in.Name] {
		return nil, fmt.Errorf("skill %q is not enabled for this run", in.Name)
	}
	if in.File != "" && (!fs.ValidPath(in.File) || strings.Contains(in.File, "\\")) {
		return nil, fmt.Errorf("skill %q: invalid file path %q", in.Name, in.File)
	}
	content, err := t.store.ReadSkill(ctx, t.namespace, t.runContext, in.Name, in.File)
	if err != nil {
		return nil, err
	}
	return readResponse(call, content), nil
}
