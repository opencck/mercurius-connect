package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/opencck/mercurius-connect/shell"
)

// Limits of a list of skills: the server takes as many and reads each SKILL.md itself.
const (
	// MaxSkills of one folder; more — cut.
	MaxSkills = 40
	// MaxSkillBytes of a SKILL.md; a bigger one is left out (the server reads no more of it).
	MaxSkillBytes = 256 << 10
	// maxSkillFiles counted in the folder of one skill.
	maxSkillFiles = 200
	// maxSkillEntries read from the folder of skills.
	maxSkillEntries = 1000
	// skillsTime bounds the whole list.
	skillsTime = 3 * time.Second
)

// SkillsDir is where the skills of a folder lie.
var SkillsDir = filepath.Join(".mercurius", "skills")

// skillName is the name of a skill folder, as the server takes it.
var skillName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// skipped folders inside a skill: they are not the skill's files.
//
// ref: references/hermes-agent/agent/skill_utils.py@e96221fa:L28-L32 (EXCLUDED_SKILL_DIRS) — the same service folders
var skipped = map[string]bool{".git": true, ".github": true, "node_modules": true, "__pycache__": true, ".venv": true, "venv": true}

// Skill is one skill of a folder: what the server needs to know whether to read its SKILL.md again.
type Skill struct {
	Name   string `json:"name"`
	Sha256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Files  int    `json:"files"`
}

// Skills names the skills in <dir>/.mercurius/skills: folders by the name pattern with a regular SKILL.md, no links
// anywhere on the way. The text of a skill is not given: the server reads each SKILL.md itself (file.read).
//
// spec: brief/skills-mcp.md#раскрытие-по-проводу
// ref: references/hermes-agent/tools/credential_files.py@e96221fa:L197-L210 (_walk_skill_tree) — regular files only,
//
//	service folders pruned before descending; here the walk only counts the files
func Skills(ctx context.Context, p shell.Policy, dir string) ([]Skill, bool, error) {
	real, err := existing(p, dir)
	if err != nil {
		return nil, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, skillsTime)
	defer cancel()
	out := []Skill{}
	root, ok := plainDir(real, ".mercurius", "skills")
	if !ok {
		return out, false, nil
	}
	names, err := readNames(root, maxSkillEntries)
	if err != nil {
		return out, false, nil
	}
	for _, name := range names {
		if ctx.Err() != nil {
			return out, true, nil
		}
		if !skillName.MatchString(name) {
			continue
		}
		s, ok := oneSkill(filepath.Join(root, name), name)
		if !ok {
			continue
		}
		if len(out) == MaxSkills {
			return out, true, nil
		}
		s.Files = countFiles(ctx, filepath.Join(root, name))
		out = append(out, s)
	}
	return out, false, nil
}

// SkillsPrint is a print of the skills of a folder: the names, sizes and times of their SKILL.md. It changes when a
// skill comes, goes or its SKILL.md is edited; "" — no folder of skills.
func SkillsPrint(dir string) string {
	root, ok := plainDir(dir, ".mercurius", "skills")
	if !ok {
		return ""
	}
	names, err := readNames(root, maxSkillEntries)
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, name := range names {
		if !skillName.MatchString(name) {
			continue
		}
		if st, err := os.Lstat(filepath.Join(root, name, "SKILL.md")); err == nil && st.Mode().IsRegular() {
			fmt.Fprintf(&b, "%s %d %d\n", name, st.Size(), st.ModTime().UnixNano())
		}
	}
	return b.String()
}

// plainDir follows parts below base and answers the path when each is a real folder, not a link.
func plainDir(base string, parts ...string) (string, bool) {
	path := base
	for _, part := range parts {
		path = filepath.Join(path, part)
		st, err := os.Lstat(path)
		if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return "", false
		}
	}
	return path, true
}

// readNames reads at most n names of a folder, sorted.
func readNames(dir string, n int) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(n)
	if err != nil && err != io.EOF {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() && e.Type()&os.ModeSymlink == 0 {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// oneSkill reads the size and the sum of the SKILL.md of a skill folder: a regular file, not a link, within the limit.
func oneSkill(dir, name string) (Skill, bool) {
	if _, ok := plainDir(dir); !ok {
		return Skill{}, false
	}
	path := filepath.Join(dir, "SKILL.md")
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > MaxSkillBytes {
		return Skill{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return Skill{}, false
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, MaxSkillBytes+1))
	if err != nil || n > MaxSkillBytes {
		return Skill{}, false
	}
	return Skill{Name: name, Sha256: hex.EncodeToString(h.Sum(nil)), Size: n}, true
}

// countFiles counts the regular files of a skill folder, three levels down, never through a link.
func countFiles(ctx context.Context, dir string) int {
	count := 0
	var walk func(string, int)
	walk = func(path string, depth int) {
		if depth > 3 || count >= maxSkillFiles || ctx.Err() != nil {
			return
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return
		}
		for _, e := range entries {
			switch {
			case count >= maxSkillFiles:
				return
			case e.Type()&os.ModeSymlink != 0:
			case e.IsDir():
				if !skipped[e.Name()] {
					walk(filepath.Join(path, e.Name()), depth+1)
				}
			case e.Type().IsRegular():
				count++
			}
		}
	}
	walk(dir, 1)
	return count
}
