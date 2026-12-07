package skills

import (
	"context"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
)

// Store holds skills: it lists them and reads their files. FSStore serves one
// folder (or embed.FS) to every namespace; a host that keeps skills per
// namespace implements Store over its own storage. An agent reaches a store
// through NewClient.
//
// ListSkills returns every skill visible to the namespace, with unique names;
// mark the ones runs may not turn off AlwaysOn. ReadSkill reads one file of a
// listed skill: an empty file asks for the instructions, SKILL.md without its
// frontmatter; any other path is relative to the skill's folder. Return
// ErrNotFound and ErrFileNotFound for missing skills and files. Namespace is
// authoritative and passed explicitly; RunContext is application data.
// Implementations must be safe for concurrent use.
type Store interface {
	ListSkills(ctx context.Context, namespace string, runContext map[string]any) ([]agents.Skill, error)
	ReadSkill(ctx context.Context, namespace string, runContext map[string]any, name, file string) (string, error)
}

// NewClient reads skills from store, for AgentOptions.SkillClient. Durable
// runtimes wrap the client it returns, as they wrap an MCP client.
func NewClient(store Store) agents.SkillClient {
	return client{store: store}
}

type client struct{ store Store }

func (c client) ListSkills(ctx context.Context, namespace string, runContext map[string]any) ([]agents.Skill, error) {
	return c.store.ListSkills(ctx, namespace, runContext)
}

// GetSkillTools returns the run's skill tools, read_skill, limited to skills.
func (c client) GetSkillTools(namespace string, runContext map[string]any, skills []agents.Skill) []agents.Tool {
	return []agents.Tool{newReadTool(c.store, namespace, runContext, skills)}
}

// GetSkillHint tells the model to read skills with read_skill.
func (c client) GetSkillHint() string { return skillHint }
