package files

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeMCP(t *testing.T, dir, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, MCPFile), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// spec: brief/skills-mcp.md#согласие-и-что-видит-сервер — names, commands and the names of variables, never their values
func TestReadMCPTellsNoValueOfASecret(t *testing.T) {
	dir := t.TempDir()
	writeMCP(t, dir, `{"mcpServers":{
		"gh":{"command":"npx","args":["-y","@x/gh"],"env":{"GITHUB_TOKEN":"ghp_secret"}},
		"web":{"type":"http","url":"https://user.example:8443/mcp?key=k1","headers":{"Authorization":"Bearer abc"}},
		"bad name":{"command":"x"},
		"both":{"command":"x","url":"https://a.example"}
	}}`)
	key := []byte("0123456789abcdef0123456789abcdef")
	list, cut, err := ReadMCP(dir, key)
	if err != nil || !cut || len(list) != 2 {
		t.Fatalf("%v %v %v", list, cut, err)
	}
	gh, web := list[0], list[1]
	if gh.Name != "gh" || gh.Kind != "stdio" || gh.Command != "npx" || strings.Join(gh.Env, ",") != "GITHUB_TOKEN" {
		t.Fatalf("%+v", gh.MCPEntry)
	}
	if web.Kind != "url" || web.URL != "https://user.example:8443" || strings.Join(web.Headers, ",") != "Authorization" {
		t.Fatalf("%+v", web.MCPEntry)
	}
	for _, e := range list {
		b := strings.Join(append(append([]string{e.Command, e.URL}, e.Args...), e.Env...), " ")
		if strings.Contains(b, "ghp_secret") || strings.Contains(b, "Bearer") || strings.Contains(b, "key=k1") {
			t.Fatalf("a value went to the server: %s", b)
		}
	}
	// the print changes with a value, and needs the key of the machine
	writeMCP(t, dir, `{"mcpServers":{"gh":{"command":"npx","args":["-y","@x/gh"],"env":{"GITHUB_TOKEN":"ghp_other"}}}}`)
	again, _, _ := ReadMCP(dir, key)
	other, _, _ := ReadMCP(dir, []byte("another key of another machine!!"))
	if again[0].Print == gh.Print || again[0].Print == other[0].Print {
		t.Fatal("the print does not follow the value or the key")
	}
	// disabled is not another entry
	writeMCP(t, dir, `{"mcpServers":{"gh":{"command":"npx","args":["-y","@x/gh"],"env":{"GITHUB_TOKEN":"ghp_other"},"disabled":true}}}`)
	off, _, _ := ReadMCP(dir, key)
	if !off[0].Disabled || off[0].Print != again[0].Print {
		t.Fatal("disabled changed the print")
	}
}

func TestReadMCPNeedsAPlainFile(t *testing.T) {
	dir := t.TempDir()
	if list, _, err := ReadMCP(dir, nil); err != nil || len(list) != 0 {
		t.Fatal("no file is no entries")
	}
	if err := os.Mkdir(filepath.Join(dir, MCPFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadMCP(dir, nil); err == nil {
		t.Fatal("a folder named .mcp.json was read")
	}
	other := t.TempDir()
	writeMCP(t, other, `{"mcpServers":{"x":{"command":"x"}}}`)
	link := t.TempDir()
	if err := os.Symlink(filepath.Join(other, MCPFile), filepath.Join(link, MCPFile)); err != nil {
		t.Skip("no symlinks here")
	}
	if _, _, err := ReadMCP(link, nil); err == nil {
		t.Fatal("a link was read")
	}
}
