package shell

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

// Policy is the client local policy, what the user of the machine allows: shells and the folders a command may start
// in. The server does not change it and cannot pass it: the client refuses by itself.
//
// Cwd limits only the folder a command starts in, not what the command reads (Б23): `type C:\Users\…` reads anywhere
// the user of the client may.
//
// spec: brief/connections.md#видимость-и-локальная-политика
type Policy struct {
	// Shells allowed; empty — every shell this machine has.
	Shells []string `json:"shells,omitempty"`
	// Cwd — folders a command may start in (and anything inside them); empty — any.
	Cwd []string `json:"cwd,omitempty"`
	// Files — folders whose files the agent may list, read and write; empty — the home folder of the user.
	Files []string `json:"files,omitempty"`
	// Network — directions host:port the agent may connect to through this machine; empty — none.
	Network []string `json:"network,omitempty"`
	// Projects — the folder of a project on this machine, by the number of the project: chosen by the person here
	// (the server does not change it). Each is a starting folder and a files folder of this run.
	//
	// spec: brief/connections.md#рабочий-каталог-машины
	Projects map[string]string `json:"projects,omitempty"`
}

// MaxProjects in policy.json; more are dropped (the server takes as many in hello).
const MaxProjects = 100

// MaxPath is the longest folder the client names to the server.
const MaxPath = 1024

var projectID = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

// CheckDir takes a folder of this machine: absolute, existing, a folder, not on another machine (refused by its
// spelling, as a starting folder is). It returns the real path.
func CheckDir(path string) (string, error) {
	switch {
	case path == "" || len(path) > MaxPath || strings.ContainsRune(path, 0):
		return "", &Refused{"a bad path"}
	case remote(path):
		return "", &Refused{"a folder on another machine or a device path"}
	case !filepath.IsAbs(path):
		return "", &Refused{"the path must be absolute"}
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", &Refused{"the folder does not exist"}
	}
	// a link or junction may lead to another machine: the real path is checked too
	if remote(real) {
		return "", &Refused{"a folder on another machine or a device path"}
	}
	if st, err := os.Stat(real); err != nil || !st.IsDir() {
		return "", &Refused{"not a folder"}
	}
	return real, nil
}

// CleanProjects drops the entries of projects that are not a number and a folder of this machine, and those over
// MaxProjects (by number), and says why for each.
func (p *Policy) CleanProjects() []string {
	ids := make([]string, 0, len(p.Projects))
	for id := range p.Projects {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var notes []string
	kept := map[string]string{}
	for _, id := range ids {
		path := p.Projects[id]
		switch _, err := CheckDir(path); {
		case !projectID.MatchString(id):
			notes = append(notes, fmt.Sprintf("policy.json: project %q dropped: the key is not the number of a project", id))
		case err != nil:
			var r *Refused
			reason := err.Error()
			if errors.As(err, &r) {
				reason = r.Reason
			}
			notes = append(notes, fmt.Sprintf("policy.json: project %s dropped: %s", id, reason))
		case len(kept) >= MaxProjects:
			notes = append(notes, fmt.Sprintf("policy.json: project %s dropped: more than %d projects", id, MaxProjects))
		default:
			kept[id] = filepath.Clean(path)
		}
	}
	p.Projects = nil
	if len(kept) > 0 {
		p.Projects = kept
	}
	return notes
}

// Effective is the policy of this run: the folders of the projects become starting folders (when the starting folders
// are limited at all) and files folders, and the working folder a files folder when it is outside them. The policy
// read from the file is not changed; notes say what was added for the person at the machine.
//
// spec: brief/connections.md#рабочий-каталог-машины
func (p Policy) Effective(dir string) (Policy, []string) {
	out := p
	out.Cwd = slices.Clone(p.Cwd)
	out.Files = slices.Clone(p.Files)
	if len(out.Files) == 0 {
		// the default files folder is the home; it stays one when other folders join it
		if home, err := os.UserHomeDir(); err == nil {
			out.Files = []string{home}
		}
	}
	ids := make([]string, 0, len(p.Projects))
	for id := range p.Projects {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		path := p.Projects[id]
		if len(out.Cwd) > 0 && !within(out.Cwd, path) {
			out.Cwd = append(out.Cwd, path)
		}
		if !within(out.Files, path) {
			out.Files = append(out.Files, path)
		}
	}
	var notes []string
	if dir != "" && !within(out.Files, dir) {
		out.Files = append(out.Files, dir)
		notes = append(notes, fmt.Sprintf("The working folder %s is outside the folders for files in policy.json; it is allowed for files in this run.", dir))
	}
	if len(p.Files) == 0 && len(out.Files) == 1 {
		out.Files = nil // only the home: the default as it was
	}
	return out, notes
}

// within: the real path lies inside one of the roots (by their real paths too).
func within(roots []string, path string) bool {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	for _, root := range roots {
		if r, err := filepath.EvalSymlinks(root); err == nil && inside(real, r) {
			return true
		}
	}
	return false
}

// LoadPolicy reads policy.json from the folder of the client; no file — the default policy.
func LoadPolicy(dir string) (Policy, error) {
	var p Policy
	b, err := os.ReadFile(filepath.Join(dir, "policy.json"))
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return p, errors.New("policy.json: " + err.Error())
	}
	for _, s := range p.Shells {
		if s != "bash" && s != "cmd" && s != "powershell" {
			return p, errors.New("policy.json: unknown shell " + s)
		}
	}
	return p, nil
}

// AllowsShell — the policy lets this shell run.
func (p Policy) AllowsShell(s string) bool {
	return len(p.Shells) == 0 || slices.Contains(p.Shells, s)
}

// Available are the shells this machine has and its policy allows: what the client tells the server.
func (p Policy) Available() []string {
	var out []string
	for _, s := range []string{"bash", "cmd", "powershell"} {
		if !p.AllowsShell(s) {
			continue
		}
		if _, err := program(s); err == nil {
			out = append(out, s)
		}
	}
	return out
}

// folder is where the command starts: the asked folder if the policy allows it (by its real path), else the home.
func (p Policy) folder(asked *string) (string, error) {
	dir := ""
	if asked != nil {
		dir = *asked
	} else if home, err := os.UserHomeDir(); err == nil {
		dir = home
	}
	// a folder on another machine is refused by its spelling: resolving it would already reach that machine and send
	// the user's credentials there
	if remote(dir) {
		return "", &Refused{"a folder on another machine or a device path"}
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", &Refused{"the folder does not exist"}
	}
	if st, err := os.Stat(real); err != nil || !st.IsDir() {
		return "", &Refused{"not a folder"}
	}
	if len(p.Cwd) == 0 {
		return real, nil
	}
	for _, root := range p.Cwd {
		r, err := filepath.EvalSymlinks(root)
		if err == nil && inside(real, r) {
			return real, nil
		}
	}
	return "", &Refused{"the folder is outside the folders this machine allows"}
}

func remote(dir string) bool {
	return len(dir) >= 2 && (dir[0] == '\\' || dir[0] == '/') && (dir[1] == '\\' || dir[1] == '/')
}

func inside(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		rel = strings.ToLower(rel)
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}
