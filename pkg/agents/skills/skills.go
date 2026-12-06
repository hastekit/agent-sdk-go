// Package skills holds an agent's skills: the Store interface hosts
// implement, NewClient, which turns a Store into the agent's
// agents.SkillClient, and FSStore, which serves a folder or any fs.FS such as
// an embed.FS.
//
// A skill is a folder holding a SKILL.md, whose frontmatter names and
// describes it, and any other files its instructions point to. An FSStore
// reads one folder of skills:
//
//	<root>/<name>/SKILL.md
//
// FSStore is a static catalog: every namespace sees the same skills. A host
// that keeps skills per namespace, or anywhere but a folder, implements Store
// itself; ParseMetadata and Instructions read SKILL.md the way FSStore does.
package skills

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"unicode/utf8"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
)

var (
	// ErrNotFound reports a skill that does not exist.
	ErrNotFound = errors.New("skill not found")
	// ErrFileNotFound reports a skill that exists but has no file at the path
	// asked for. It wraps ErrNotFound.
	ErrFileNotFound = fmt.Errorf("%w: no such file in the skill", ErrNotFound)
	// ErrInvalid reports a malformed skill or store setting.
	ErrInvalid = errors.New("invalid skill")
)

// Metadata is what a listing says about a skill: what the model sees before it
// decides to read it.
type Metadata struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// ParseMetadata reads a SKILL.md's name and description from its frontmatter.
// Both are required, and the name must be usable as a folder name.
func ParseMetadata(skillFile []byte) (Metadata, error) {
	if !utf8.Valid(skillFile) {
		return Metadata{}, fmt.Errorf("%w: %s must be UTF-8", ErrInvalid, agents.SkillFileName)
	}
	fm, _, err := parseSkillFrontmatter(skillFile)
	if err != nil {
		return Metadata{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	description := strings.TrimSpace(fm.Description)
	if !ValidName(fm.Name) || description == "" || len(description) > 8192 {
		return Metadata{}, fmt.Errorf("%w: frontmatter needs a name and a description", ErrInvalid)
	}
	return Metadata{Name: fm.Name, Description: description}, nil
}

// ValidName reports whether s can name a skill: one path element, no
// surrounding space.
func ValidName(s string) bool {
	return s != "" && len(s) <= 128 && s == strings.TrimSpace(s) && s != "." && s != ".." &&
		!strings.ContainsAny(s, "/\\\x00")
}

// validFilePath reports whether p can name a file inside a skill folder.
func validFilePath(p string) bool {
	return len(p) <= 1024 && fs.ValidPath(p) && p != "." && !strings.ContainsAny(p, "\\\x00")
}
