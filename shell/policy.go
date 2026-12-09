package shell

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
