package skills

import (
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/stretchr/testify/require"
)

func skillFile(name, body string) []byte {
	return []byte("---\nname: " + name + "\ndescription: About " + name + "\n---\n" + body)
}

// writeSkill writes a skill folder by hand, as a developer ships one.
func writeSkill(t *testing.T, dir, name string, files map[string]string) {
	t.Helper()
	files["SKILL.md"] = string(skillFile(name, "Instructions for "+name))
	for p, data := range files {
		full := filepath.Join(dir, name, filepath.FromSlash(p))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(data), 0o644))
	}
}

func names(listed []agents.Skill) []string {
	out := make([]string, 0, len(listed))
	for _, skill := range listed {
		out = append(out, skill.Name)
	}
	return out
}

// An fs.FS store, as an embed.FS gives one, lists and reads the same way as a
// folder on disk, whatever the namespace.
func TestStoreReadsAnyFS(t *testing.T) {
	ctx := t.Context()
	store, err := NewFSStore(fstest.MapFS{
		"review/SKILL.md":      {Data: skillFile("review", "Review it")},
		"review/refs/check.md": {Data: []byte("check")},
		"deploy/SKILL.md":      {Data: skillFile("deploy", "Ship it")},
		"README.md":            {Data: []byte("not a skill")},
		".git/HEAD":            {Data: []byte("ref")},
		".hidden/SKILL.md":     {Data: []byte("not listed")},
	})
	require.NoError(t, err)
	for _, namespace := range []string{"", "alice", "bob"} {
		listed, err := store.ListSkills(ctx, agents.Scope{Principal: agents.Principal{Namespace: namespace}})
		require.NoError(t, err)
		require.Equal(t, []agents.Skill{
			{Name: "deploy", Description: "About deploy"},
			{Name: "review", Description: "About review"},
		}, listed, "every namespace sees the same skills, none always on")
	}

	instructions, err := store.ReadSkill(ctx, agents.Scope{Principal: agents.Principal{Namespace: ""}}, "review", "")
	require.NoError(t, err)
	require.Equal(t, "Review it", instructions)
	ref, err := store.ReadSkill(ctx, agents.Scope{Principal: agents.Principal{Namespace: ""}}, "review", "refs/check.md")
	require.NoError(t, err)
	require.Equal(t, "check", ref)

	_, err = store.ReadSkill(ctx, agents.Scope{Principal: agents.Principal{Namespace: ""}}, "missing", "")
	require.ErrorIs(t, err, ErrNotFound)
	require.NotErrorIs(t, err, ErrFileNotFound)
	for _, file := range []string{"nope.md", "refs", "../deploy/SKILL.md", "/etc/passwd", `refs\check.md`} {
		_, err = store.ReadSkill(ctx, agents.Scope{Principal: agents.Principal{Namespace: ""}}, "review", file)
		require.ErrorIs(t, err, ErrFileNotFound, file)
	}
	for _, name := range []string{"", ".", "..", "a/b", ".hidden/.."} {
		_, err = store.ReadSkill(ctx, agents.Scope{Principal: agents.Principal{Namespace: ""}}, name, "")
		require.ErrorIs(t, err, ErrNotFound, name)
	}
}

func TestDirStoreSeesChangesAndStaysInsideItsFolder(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret.md"), []byte("secret"), 0o644))
	writeSkill(t, dir, "review", map[string]string{})
	require.NoError(t, os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(dir, "review", "leak.md")))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "escaped")))

	store, err := NewDirStore(dir)
	require.NoError(t, err)
	listed, err := store.ListSkills(ctx, agents.Scope{Principal: agents.Principal{Namespace: ""}})
	require.NoError(t, err)
	require.Equal(t, []string{"review"}, names(listed), "a symlink out of the folder is no skill")
	_, err = store.ReadSkill(ctx, agents.Scope{Principal: agents.Principal{Namespace: ""}}, "review", "leak.md")
	require.ErrorIs(t, err, ErrFileNotFound, "a symlink out of the folder is never read")
	_, err = store.ReadSkill(ctx, agents.Scope{Principal: agents.Principal{Namespace: ""}}, "escaped", "secret.md")
	require.ErrorIs(t, err, ErrNotFound)

	writeSkill(t, dir, "deploy", map[string]string{})
	listed, err = store.ListSkills(ctx, agents.Scope{Principal: agents.Principal{Namespace: ""}})
	require.NoError(t, err)
	require.Equal(t, []string{"deploy", "review"}, names(listed), "a skill added on disk appears on the next listing")

	_, err = NewDirStore(filepath.Join(dir, "missing"))
	require.Error(t, err)
	_, err = NewDirStore(" ")
	require.ErrorIs(t, err, ErrInvalid)
	_, err = NewFSStore(nil)
	require.ErrorIs(t, err, ErrInvalid)
}

// The folder is the developer's, so a broken skill fails the listing rather
// than vanishing.
func TestBrokenSkillFailsTheListing(t *testing.T) {
	for name, files := range map[string]fstest.MapFS{
		"no SKILL.md":     {"review/notes.md": {Data: []byte("x")}},
		"wrong name":      {"review/SKILL.md": {Data: skillFile("other", "x")}},
		"no description":  {"review/SKILL.md": {Data: []byte("---\nname: review\n---\nx")}},
		"bad frontmatter": {"review/SKILL.md": {Data: []byte("---\nname: [review\n---\nx")}},
		"unclosed":        {"review/SKILL.md": {Data: []byte("---\nname: review\n")}},
		"SKILL.md folder": {"review/SKILL.md/x": {Data: []byte("x")}},
	} {
		store, err := NewFSStore(files)
		require.NoError(t, err)
		_, err = store.ListSkills(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: ""}})
		require.Error(t, err, name)
	}
}

func TestMountPathSetsLocations(t *testing.T) {
	files := fstest.MapFS{"review/SKILL.md": {Data: skillFile("review", "x")}}
	for mountPath, want := range map[string]string{
		"/skills":      "/skills/review/SKILL.md",
		"/opt/skills/": "/opt/skills/review/SKILL.md",
		"/mnt/a/../b":  "/mnt/b/review/SKILL.md",
	} {
		store, err := NewFSStore(files, WithMountPath(mountPath))
		require.NoError(t, err)
		listed, err := store.ListSkills(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: ""}})
		require.NoError(t, err)
		require.Equal(t, want, listed[0].FileLocation, mountPath)
	}
	for _, bad := range []string{"", "skills", "./skills"} {
		_, err := NewFSStore(files, WithMountPath(bad))
		require.ErrorIs(t, err, ErrInvalid, "mount path %q", bad)
	}
	store, err := NewFSStore(files)
	require.NoError(t, err)
	listed, err := store.ListSkills(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: ""}})
	require.NoError(t, err)
	require.Empty(t, listed[0].FileLocation, "no location without a mount path")
}

func TestParseMetadata(t *testing.T) {
	m, err := ParseMetadata(skillFile("review", "x"))
	require.NoError(t, err)
	require.Equal(t, Metadata{Name: "review", Description: "About review"}, m)
	for _, bad := range []string{"no frontmatter", "---\nname: a/b\ndescription: d\n---\n", "\xff"} {
		_, err := ParseMetadata([]byte(bad))
		require.ErrorIs(t, err, ErrInvalid, bad)
	}
	require.True(t, ValidName("release-notes"))
	require.False(t, ValidName(" x"))
}
