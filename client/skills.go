package client

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/opencck/mercurius-connect/files"
)

// SkillsChanged is the notification of the client: the skills of a folder changed, the server asks the list again.
const SkillsChanged = "skills.changed"

// SkillsOffReason is the refusal of the skills while the person turned them off on this machine.
const SkillsOffReason = "the skills of this machine are turned off by the person on it"

// skillsEvery is how often the folders of skills are looked at; at most one notification per folder this often.
const skillsEvery = 15 * time.Second

// skillFolders are the folders the server may ask the skills of: the working folder and the folders of projects.
func (e *Exec) skillFolders() []string {
	out := []string{}
	if e.Work != "" {
		out = append(out, e.Work)
	}
	for _, id := range slices.Sorted(maps.Keys(e.Policy.Projects)) {
		out = append(out, e.Policy.Projects[id])
	}
	return out
}

// sameFolder compares two folders by their real paths; Windows does not tell the case apart.
func sameFolder(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	if err1 != nil || err2 != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(ra), filepath.Clean(rb))
	}
	return filepath.Clean(ra) == filepath.Clean(rb)
}

// skillsList answers the skills of the working folder or of a folder of a project; any other folder is refused, so the
// server cannot make the client look elsewhere.
//
// spec: brief/skills-mcp.md#раскрытие-по-проводу
func (e *Exec) skillsList(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Dir string `json:"dir"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if err := e.held("skills"); err != nil {
		return nil, err
	}
	if e.NoSkills {
		return nil, e.refuse("skills", SkillsOffReason)
	}
	known := false
	for _, f := range e.skillFolders() {
		if sameFolder(f, p.Dir) {
			known = true
			break
		}
	}
	if !known {
		e.tell(Event{Done: true, Line: "skills of " + visible(p.Dir) + " refused: not the working folder or a folder of a project"})
		return nil, e.refuse("skills", "not the working folder or a folder of a project")
	}
	list, cut, err := files.Skills(ctx, e.Policy, p.Dir)
	if err != nil {
		return nil, e.failure("skills", "skills", p.Dir, err)
	}
	e.tell(Event{Done: true, Line: fmt.Sprintf("skills of %s: %d", visible(p.Dir), len(list))})
	e.notify("skills", map[string]any{"dir": p.Dir, "count": len(list), "cut": cut})
	return map[string]any{"skills": list, "cut": cut}, nil
}

// WatchSkills looks at the folders of skills every skillsEvery and calls changed with a folder whose skills came, went
// or were edited, until ctx ends. While the person holds the client paused it says nothing; the change is told after.
func (e *Exec) WatchSkills(ctx context.Context, changed func(dir string)) {
	e.watchSkills(ctx, skillsEvery, changed)
}

func (e *Exec) watchSkills(ctx context.Context, every time.Duration, changed func(dir string)) {
	if e.NoSkills {
		return
	}
	seen := map[string]string{}
	for _, dir := range e.skillFolders() {
		seen[dir] = files.SkillsPrint(dir)
	}
	t := time.NewTicker(every)
	defer t.Stop()
	held := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if e.paused.Load() {
				held = true
				continue
			}
			// a list asked while paused was refused: every folder is told once the pause ends
			resumed := held
			held = false
			for _, dir := range e.skillFolders() {
				now := files.SkillsPrint(dir)
				if old, ok := seen[dir]; ok && old == now && !resumed {
					continue
				}
				seen[dir] = now
				changed(dir)
			}
		}
	}
}
