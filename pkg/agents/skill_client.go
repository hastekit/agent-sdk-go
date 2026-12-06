package agents

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// SkillSelection disables skills by name for one run. AlwaysOn skills cannot
// be disabled; every other listed skill is enabled unless named here.
// Unknown names are ignored so one selection can pass through agents with
// different catalogs during handoffs.
type SkillSelection struct {
	Disable []string `json:"disable,omitempty"`
}

// SkillClient is how an agent reaches its skills: it lists them, hands out the
// run's skill tools, limited to that run's enabled skills, and says in
// GetSkillHint how the model reads them; the prompt shows that hint above the
// skill list. Tools must have unique names that no other agent tool has.
// skills.NewClient reads a skills.Store.
//
// Durable runtimes wrap whatever client the agent has, as they wrap its
// MCPClient: listings run as activities or journaled steps, and each call to
// a tool GetSkillTools returns runs inside one. GetSkillTools and
// GetSkillHint may run in workflow code, so they must do no I/O; reading
// belongs in the tools' Execute.
type SkillClient interface {
	ListSkills(ctx context.Context, namespace string, runContext map[string]any) ([]Skill, error)
	GetSkillTools(namespace string, runContext map[string]any, skills []Skill) []Tool
	GetSkillHint() string
}

// ListedSkill is a catalog entry for clients building a skill picker. Name can
// be copied directly into SkillSelection. Enabled describes the supplied
// selection; an AlwaysOn entry is always enabled.
type ListedSkill struct {
	Skill
	Enabled bool `json:"enabled"`
}

func validSkillPart(name string) bool {
	return name != "" && name == strings.TrimSpace(name) && !strings.ContainsAny(name, "/\\") && name != "." && name != ".."
}

// skillEnabled is the one place selection policy lives, so no caller can turn
// off an AlwaysOn skill.
func skillEnabled(skill Skill, selection SkillSelection) bool {
	return skill.AlwaysOn || !slices.Contains(selection.Disable, skill.Name)
}

// listSkills validates the client's listing and applies the selection.
// It returns the full catalog and the enabled skills by name.
func (e *Agent) listSkills(ctx context.Context, namespace string, rc map[string]any, selection SkillSelection) ([]ListedSkill, map[string]Skill, error) {
	if e.skillClient == nil {
		return nil, nil, nil
	}

	skills, err := e.skillClient.ListSkills(ctx, namespace, rc)
	if err != nil {
		return nil, nil, fmt.Errorf("list skills: %w", err)
	}

	// The listing is the trusted set of skills the tools may read, so reject anything ambiguous.
	listedSkills := make([]ListedSkill, 0, len(skills))
	enabled := map[string]Skill{}
	seen := map[string]bool{}
	for _, skill := range skills {
		if !validSkillPart(skill.Name) {
			return nil, nil, fmt.Errorf("invalid skill name %q", skill.Name)
		}

		if seen[skill.Name] {
			return nil, nil, fmt.Errorf("duplicate skill %q", skill.Name)
		}
		seen[skill.Name] = true

		listedSkill := ListedSkill{
			Skill:   skill,
			Enabled: skillEnabled(skill, selection),
		}

		listedSkills = append(listedSkills, listedSkill)
		if listedSkill.Enabled {
			enabled[skill.Name] = skill
		}
	}

	return listedSkills, enabled, nil
}

// ListSkills returns the current catalog for a UI or other caller. A run lists
// again using its own context; this result is not a reservation or authorization.
func (e *Agent) ListSkills(ctx context.Context, namespace string, runContext map[string]any, selection SkillSelection) ([]ListedSkill, error) {
	catalog, _, err := e.listSkills(ctx, namespace, runContext, selection)
	return catalog, err
}

// prepareSkills asks the client for the run's skill tools, limited to the enabled
// catalog, without mutating shared configuration.
func (e *Agent) prepareSkills(ctx context.Context, in *AgentInput, tools []Tool) ([]Tool, []Skill, string, error) {
	if e.skillClient == nil {
		return tools, nil, "", nil
	}

	runContext := maps.Clone(in.RunContext)
	if runContext == nil {
		runContext = map[string]any{}
	}

	listedSkills, enabled, err := e.listSkills(ctx, in.Namespace, runContext, in.Skills)
	if err != nil {
		return nil, nil, "", err
	}
	if len(enabled) == 0 {
		return tools, nil, "", nil
	}

	var skills []Skill
	for _, listed := range listedSkills {
		if listed.Enabled {
			skills = append(skills, listed.Skill)
		}
	}

	skillTools := e.skillClient.GetSkillTools(in.Namespace, runContext, skills)
	names := make(map[string]bool, len(skillTools))
	for _, tool := range skillTools {
		name := functionName(tool)
		if name == "" || names[name] {
			return nil, nil, "", fmt.Errorf("skill client returned an unnamed or duplicate tool %q", name)
		}
		names[name] = true
	}
	for _, tool := range tools {
		if name := functionName(tool); names[name] {
			return nil, nil, "", fmt.Errorf("%s is reserved when using skills", name)
		}
	}

	return append(slices.Clone(tools), skillTools...), skills, e.skillClient.GetSkillHint(), nil
}
