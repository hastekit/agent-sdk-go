package sdk

import (
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/skills"
)

// Skill is one folder of instructions the agent can pull in on demand — see
// agents.Skill.
type Skill = agents.Skill

// SkillStore lists skills and reads them — see skills.Store.
type SkillStore = skills.Store

// SkillClient is how an agent reaches its skills — see agents.SkillClient.
type SkillClient = agents.SkillClient
type SkillSelection = agents.SkillSelection
type ListedSkill = agents.ListedSkill

// NewSkillClient reads skills from a store, for AgentConfig.SkillClient — see
// skills.NewClient.
var NewSkillClient = skills.NewClient

// NewSkillStore reads skills from any fs.FS, such as an embed.FS — see
// skills.NewFSStore.
var NewSkillStore = skills.NewFSStore

// NewDirSkillStore reads skills from a folder — see skills.NewDirStore.
var NewDirSkillStore = skills.NewDirStore

// WithSkillMountPath lists each skill at its path in the agent's sandbox —
// see skills.WithMountPath.
var WithSkillMountPath = skills.WithMountPath
