package skills

import (
	"testing"
	"testing/fstest"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/stretchr/testify/require"
)

// Instructions read the same whatever line endings or byte-order mark the
// author's editor left.
func TestReadSkillStripsFrontmatter(t *testing.T) {
	for _, document := range []string{
		"---\nname: review\ndescription: Review changes\n---\n\nInstructions\n",
		"\ufeff---\r\nname: review\r\ndescription: Review changes\r\n---\r\n\r\nInstructions\r\n",
	} {
		store, err := NewFSStore(fstest.MapFS{"review/SKILL.md": {Data: []byte(document)}})
		require.NoError(t, err)
		instructions, err := store.ReadSkill(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: ""}}, "review", "")
		require.NoError(t, err)
		require.Equal(t, "Instructions\n", instructions)
		raw, err := store.ReadSkill(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: ""}}, "review", "SKILL.md")
		require.NoError(t, err)
		require.Equal(t, document, raw)
	}
}
