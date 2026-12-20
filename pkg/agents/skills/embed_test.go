package skills

import (
	"embed"
	"io/fs"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/stretchr/testify/require"
)

//go:embed testdata/embedded
var embedded embed.FS

func TestStoreReadsEmbedFS(t *testing.T) {
	files, err := fs.Sub(embedded, "testdata/embedded")
	require.NoError(t, err)
	store, err := NewFSStore(files, WithMountPath("/skills"))
	require.NoError(t, err)
	listed, err := store.ListSkills(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "tenant"}})
	require.NoError(t, err)
	require.Equal(t, []agents.Skill{{Name: "greet", Description: "Greet the user.", FileLocation: "/skills/greet/SKILL.md"}}, listed)
	instructions, err := store.ReadSkill(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: ""}}, "greet", "")
	require.NoError(t, err)
	require.Equal(t, "Say hello.\n", instructions)
	ref, err := store.ReadSkill(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: ""}}, "greet", "refs/french.md")
	require.NoError(t, err)
	require.Equal(t, "Hello in French: bonjour.\n", ref)
	_, err = store.ReadSkill(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: ""}}, "greet", "refs")
	require.ErrorIs(t, err, ErrFileNotFound)
}
