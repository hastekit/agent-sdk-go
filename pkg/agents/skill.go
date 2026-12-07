package agents

// SkillFileName is the file a skill folder must contain. read_skill can read
// any other file in the folder by path; SKILL.md is what points the model at
// the ones worth reading.
const SkillFileName = "SKILL.md"

type Skill struct {
	// AlwaysOn marks a skill no run can turn off: SkillSelection.Disable
	// ignores it. Set by the skill store, never read from a skill's
	// frontmatter. skills.FSStore leaves it unset.
	AlwaysOn    bool   `json:"always_on,omitempty"`
	Name        string `json:"name"`        // Skill name from SKILL.md frontmatter
	Description string `json:"description"` // Skill description from SKILL.md frontmatter

	// FileLocation is the path of the skill's SKILL.md as the agent's own
	// tools would open it, such as bash in an attached sandbox, so the agent
	// can read the skill and its files without read_skill. It is listed in the
	// prompt. skills.FSStore sets it only when given skills.WithMountPath.
	FileLocation string `json:"file_location,omitempty"`
}
