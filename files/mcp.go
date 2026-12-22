package files

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

// MCPFile is the file of MCP entries in the working folder and in a folder of a project, as Claude Code keeps it.
const MCPFile = ".mcp.json"

// MCP limits: the file, the entries named, and the parts of one entry.
const (
	MCPFileMax  = 256 << 10
	MCPEntries  = 32
	mcpArgs     = 64
	mcpArgBytes = 4096
	mcpVars     = 64
)

var (
	mcpName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	varName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	// a header the entry sends: its name only goes to the server
	headerName = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
)

// MCPEntry is what the server is told of an entry: never a value of its environment or of its headers, and of its
// address only the scheme, the host and the port. Print is an HMAC of the whole entry with a key that never leaves the
// machine, so the server cannot try values against it; it tells one version of the entry from another.
//
// spec: brief/skills-mcp.md#согласие-и-что-видит-сервер
type MCPEntry struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Command  string   `json:"command,omitempty"`
	Args     []string `json:"args,omitempty"`
	Env      []string `json:"env,omitempty"`
	Headers  []string `json:"headers,omitempty"`
	URL      string   `json:"url,omitempty"`
	Disabled bool     `json:"disabled,omitempty"`
	Print    string   `json:"sha256"`
}

// MCPRun is an entry as the client runs it: the values stay here.
type MCPRun struct {
	MCPEntry
	EnvValues map[string]string
	HeaderSet map[string]string
	Address   string
}

type rawEntry struct {
	Type     string            `json:"type"`
	Command  string            `json:"command"`
	Args     []string          `json:"args"`
	Env      map[string]string `json:"env"`
	URL      string            `json:"url"`
	Headers  map[string]string `json:"headers"`
	Disabled bool              `json:"disabled"`
}

// ReadMCP reads the entries of .mcp.json in dir: a plain file (no link on the way), at most MCPFileMax, at most
// MCPEntries entries in the order of their names. An entry that cannot run (no command, a bad address, too big) is
// left out; cut says some were. No file — no entries.
func ReadMCP(dir string, key []byte) (entries []MCPRun, cut bool, err error) {
	path := filepath.Join(dir, MCPFile)
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !st.Mode().IsRegular() {
		return nil, false, refused(".mcp.json is not a plain file")
	}
	if st.Size() > MCPFileMax {
		return nil, false, refused(".mcp.json is too big")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MCPFileMax+1))
	if err != nil {
		return nil, false, err
	}
	var doc struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, false, refused(".mcp.json is not JSON with mcpServers")
	}
	names := slices.Sorted(func(yield func(string) bool) {
		for n := range doc.Servers {
			if !yield(n) {
				return
			}
		}
	})
	for _, name := range names {
		if len(entries) >= MCPEntries {
			cut = true
			break
		}
		var r rawEntry
		if !mcpName.MatchString(name) || json.Unmarshal(doc.Servers[name], &r) != nil {
			cut = true
			continue
		}
		e, ok := entryOf(name, r, key)
		if !ok {
			cut = true
			continue
		}
		entries = append(entries, e)
	}
	return entries, cut, nil
}

func entryOf(name string, r rawEntry, key []byte) (MCPRun, bool) {
	e := MCPRun{MCPEntry: MCPEntry{Name: name, Disabled: r.Disabled}}
	switch {
	case r.URL != "" && r.Command == "":
		u, err := url.Parse(r.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || len(r.Headers) > mcpVars {
			return e, false
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"https": "443", "http": "80"}[u.Scheme]
		}
		e.Kind = "url"
		e.URL = u.Scheme + "://" + net.JoinHostPort(u.Hostname(), port)
		e.Address = r.URL
		e.HeaderSet = map[string]string{}
		for k, v := range r.Headers {
			if !headerName.MatchString(k) || strings.ContainsAny(v, "\r\n") {
				return e, false
			}
			e.Headers = append(e.Headers, k)
			e.HeaderSet[k] = v
		}
		slices.Sort(e.Headers)
	case r.Command != "" && r.URL == "" && (r.Type == "" || r.Type == "stdio"):
		if len(r.Command) > mcpArgBytes || len(r.Args) > mcpArgs || len(r.Env) > mcpVars || strings.ContainsRune(r.Command, 0) {
			return e, false
		}
		for _, a := range r.Args {
			if len(a) > mcpArgBytes || strings.ContainsRune(a, 0) {
				return e, false
			}
		}
		e.Kind = "stdio"
		e.Command = r.Command
		e.Args = append([]string{}, r.Args...)
		e.EnvValues = map[string]string{}
		for k, v := range r.Env {
			if !varName.MatchString(k) || len(v) > mcpArgBytes || strings.ContainsRune(v, 0) {
				return e, false
			}
			e.Env = append(e.Env, k)
			e.EnvValues[k] = v
		}
		slices.Sort(e.Env)
	default:
		return e, false
	}
	e.Print = printOf(name, r, key)
	return e, true
}

// printOf is the HMAC of the entry as written, without disabled: turning an entry off and on is the same entry.
func printOf(name string, r rawEntry, key []byte) string {
	r.Disabled = false
	b, _ := json.Marshal(struct {
		Name  string   `json:"name"`
		Entry rawEntry `json:"entry"`
	}{name, r})
	m := hmac.New(sha256.New, key)
	m.Write(b)
	return hex.EncodeToString(m.Sum(nil))
}

// SameFolder compares two folders by their real paths; Windows does not tell the case apart.
func SameFolder(a, b string) bool {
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

// MCPPrint is a cheap print of the file of a folder for the watcher: its size and time, or nothing.
func MCPPrint(dir string) string {
	st, err := os.Lstat(filepath.Join(dir, MCPFile))
	if err != nil {
		return ""
	}
	return st.ModTime().UTC().Format("20060102150405.000000000") + "/" + strings.TrimSpace(st.Mode().String()) + "/" + itoa(st.Size())
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
