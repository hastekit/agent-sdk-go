package skills

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"syscall"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
)

// FSStore is an agent's skills, read from one folder of skill folders. Every
// namespace sees the same skills, and a run may turn any of them off
// (agents.SkillSelection). It reads the folder on every call, so a skill added
// to a folder on disk appears on the next run, and it is safe to share across
// agents.
//
//	store, err := skills.NewDirStore("./skills")
//	agent := agents.NewAgent(&agents.AgentOptions{SkillClient: skills.NewClient(store)})
type FSStore struct {
	files     fs.FS
	mounted   bool
	mountPath string
}

var _ Store = (*FSStore)(nil)

// Option configures an FSStore.
type Option func(*FSStore)

// WithMountPath tells the store where the agent's sandbox has the same
// folder, so each skill is listed at mountPath/<name>/SKILL.md and the prompt
// shows that path as its <location>; the agent can then open skills with its
// own tools, such as bash. Putting the files there is up to the host: bake
// them into the sandbox image or mount the folder. mountPath must be absolute.
// Without the option, skills have no location and the agent reads them with
// read_skill alone.
func WithMountPath(mountPath string) Option {
	return func(s *FSStore) { s.mounted, s.mountPath = true, mountPath }
}

// NewFSStore reads skills from files, whose top-level folders are the skills.
// For an embed.FS, pass the embedded skills folder:
//
//	//go:embed skills
//	var embedded embed.FS
//
//	files, _ := fs.Sub(embedded, "skills")
//	store, err := skills.NewFSStore(files)
func NewFSStore(files fs.FS, options ...Option) (*FSStore, error) {
	if files == nil {
		return nil, fmt.Errorf("%w: skill files required", ErrInvalid)
	}
	store := &FSStore{files: files}
	for _, option := range options {
		if option != nil {
			option(store)
		}
	}
	if store.mounted {
		if !path.IsAbs(store.mountPath) {
			return nil, fmt.Errorf("%w: mount path %q is not absolute", ErrInvalid, store.mountPath)
		}
		store.mountPath = path.Clean(store.mountPath)
	}
	return store, nil
}

// NewDirStore reads skills from dir, an existing folder. Reads cannot leave
// it, symlinks included.
func NewDirStore(dir string, options ...Option) (*FSStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("%w: skills folder required", ErrInvalid)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("skills folder: %w", err)
	}
	return NewFSStore(root.FS(), options...)
}

// ListSkills lists every skill, ordered by name, whatever the namespace. Each
// folder not starting with "." must hold a SKILL.md naming it, or the listing
// fails: the folder is the developer's, so a broken skill is a bug to fix.
func (s *FSStore) ListSkills(ctx context.Context, _ string, _ map[string]any) ([]agents.Skill, error) {
	entries, err := fs.ReadDir(s.files, ".")
	if err != nil {
		return nil, fmt.Errorf("list skills: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	listed := []agents.Skill{}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := entry.Name()
		if !entry.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		m, err := s.metadata(name)
		if err != nil {
			return nil, fmt.Errorf("skill folder %s: %w", name, err)
		}
		skill := agents.Skill{Name: m.Name, Description: m.Description}
		if s.mounted {
			skill.FileLocation = path.Join(s.mountPath, m.Name, agents.SkillFileName)
		}
		listed = append(listed, skill)
	}
	return listed, nil
}

func (s *FSStore) metadata(name string) (Metadata, error) {
	data, err := s.readFile(name, agents.SkillFileName)
	if err != nil {
		return Metadata{}, err
	}
	m, err := ParseMetadata(data)
	if err != nil {
		return Metadata{}, err
	}
	if m.Name != name {
		return Metadata{}, fmt.Errorf("%w: folder %q holds skill %q", ErrInvalid, name, m.Name)
	}
	return m, nil
}

// ReadSkill reads a file of the named skill, whatever the namespace. An empty
// file reads the instructions, SKILL.md without its frontmatter; any other
// path reads that file as stored. It returns ErrNotFound when there is no such
// skill and ErrFileNotFound when the skill lacks the file.
func (s *FSStore) ReadSkill(ctx context.Context, _ string, _ map[string]any, name, file string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	filePath := file
	if filePath == "" {
		filePath = agents.SkillFileName
	}
	data, err := s.readFile(name, filePath)
	if err != nil {
		return "", err
	}
	if file == "" {
		return Instructions(data)
	}
	return string(data), nil
}

// readFile reads filePath of the skill in the folder name, which is a skill
// only when it holds a SKILL.md.
func (s *FSStore) readFile(name, filePath string) ([]byte, error) {
	if !ValidName(name) {
		return nil, ErrNotFound
	}
	info, err := fs.Stat(s.files, path.Join(name, agents.SkillFileName))
	if err != nil {
		if notAFile(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrNotFound
	}
	if !validFilePath(filePath) {
		return nil, ErrFileNotFound
	}
	full := path.Join(name, filePath)
	// Each fs.FS fails its own way on reading a folder, so check first.
	if info, err := fs.Stat(s.files, full); err != nil || !info.Mode().IsRegular() {
		if err == nil || notAFile(err) {
			return nil, ErrFileNotFound
		}
		return nil, err
	}
	data, err := fs.ReadFile(s.files, full)
	if err != nil && notAFile(err) {
		return nil, ErrFileNotFound
	}
	return data, err
}

// notAFile reports a read error that means there is no file at that path:
// nothing there, a folder, or a symlink os.Root will not follow out of its
// folder. Neither of the last two has a portable sentinel, so they are also
// matched by their text.
func notAFile(err error) bool {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EISDIR) || errors.Is(err, syscall.ENOTDIR) {
		return true
	}
	msg := err.Error()
	return strings.HasSuffix(msg, "is a directory") || strings.HasSuffix(msg, "path escapes from parent")
}
