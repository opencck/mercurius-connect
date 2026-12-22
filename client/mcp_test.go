package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/files"
	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

// TestMCPHelper is the process of an entry in the tests: it answers every line with the line and the variables it got.
func TestMCPHelper(t *testing.T) {
	if os.Getenv("MCP_HELPER") != "1" {
		t.Skip("the process of an entry")
	}
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		fmt.Printf("%s|%s|%s\n", in.Text(), os.Getenv("MCP_TOKEN"), os.Getenv("SECRET_OF_THE_CLIENT"))
	}
	fmt.Fprintln(os.Stderr, "bye")
	os.Exit(3)
}

func mcpSessions(t *testing.T, ex *Exec) (*protocol.Session, chan map[string]any) {
	t.Helper()
	a, b := pipes()
	pol := protocol.Policy{Ping: 25, Pong: 10, Frame: 16 << 10, Window: 64 << 10, Streams: 8}
	exits := make(chan map[string]any, 4)
	server := protocol.NewSession(a, pol, func(_ context.Context, _ *protocol.Session, method string, params json.RawMessage) (any, error) {
		if method == MCPExited {
			var v map[string]any
			_ = json.Unmarshal(params, &v)
			exits <- v
		}
		return nil, protocol.ErrMethodNotFound
	})
	machine := protocol.NewSession(b, pol, Handler(ex))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = server.Run(ctx) }()
	go func() { _ = machine.Run(ctx) }()
	return server, exits
}

func mcpWork(t *testing.T, entries string) (*Exec, string) {
	t.Helper()
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, files.MCPFile), []byte(entries), 0o600); err != nil {
		t.Fatal(err)
	}
	ex := NewExec(shell.Policy{Files: []string{work}}, nil)
	ex.Work = work
	ex.MCPKey = []byte("0123456789abcdef0123456789abcdef")
	return ex, work
}

func listMCP(t *testing.T, ctx context.Context, server *protocol.Session, dir string) ([]files.MCPEntry, error) {
	var got struct {
		Servers []files.MCPEntry `json:"servers"`
	}
	err := server.Request(ctx, "mcp.list", map[string]any{"dir": dir}, &got)
	return got.Servers, err
}

// spec: brief/skills-mcp.md#процессы-и-вызовы — the process of an entry carries its lines through a stream
func TestAnEntryRunsWithItsOwnVariablesAndNotTheClients(t *testing.T) {
	t.Setenv("SECRET_OF_THE_CLIENT", "leaked")
	self, _ := os.Executable()
	entries, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"echo": map[string]any{
		"command": self, "args": []string{"-test.run=^TestMCPHelper$"}, "env": map[string]string{"MCP_HELPER": "1", "MCP_TOKEN": "t0k"},
	}}})
	ex, work := mcpWork(t, string(entries))
	server, exits := mcpSessions(t, ex)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	list, err := listMCP(t, ctx, server, work)
	if err != nil || len(list) != 1 {
		t.Fatalf("%v %v", list, err)
	}
	st, err := server.OpenStream(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Request(ctx, "mcp.open", map[string]any{"dir": work, "name": "echo", "sha256": "0" + list[0].Print[1:], "stream": 1}, nil); err == nil {
		t.Fatal("an entry with another print was started")
	}
	st, _ = server.OpenStream(3)
	if err := server.Request(ctx, "mcp.open", map[string]any{"dir": work, "name": "echo", "sha256": list[0].Print, "stream": 3}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Write(ctx, []byte("{\"id\":1}\n")); err != nil {
		t.Fatal(err)
	}
	_ = st.CloseWrite(ctx)
	var got []byte
	for {
		chunk, err := st.Read(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, chunk...)
	}
	if !strings.HasPrefix(string(got), "{\"id\":1}|t0k|\n") {
		t.Fatalf("got %q", got)
	}
	select {
	case exit := <-exits:
		if exit["exit"] != float64(3) || !strings.Contains(fmt.Sprint(exit["stderr"]), "bye") {
			t.Fatalf("%v", exit)
		}
	case <-ctx.Done():
		t.Fatal("the end of the process was not told")
	}
}

func TestMCPTurnedOffOrElsewhereIsRefused(t *testing.T) {
	ex, work := mcpWork(t, `{"mcpServers":{"x":{"command":"x"}}}`)
	server, _ := mcpSessions(t, ex)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var rpc *protocol.RPCError
	if _, err := listMCP(t, ctx, server, t.TempDir()); !errors.As(err, &rpc) || rpc.Code != CodeRefused {
		t.Fatalf("another folder was listed: %v", err)
	}
	ex.NoMCP = true
	if _, err := listMCP(t, ctx, server, work); !errors.As(err, &rpc) || rpc.Code != CodeRefused {
		t.Fatalf("listed while turned off: %v", err)
	}
	for _, c := range ex.Capabilities() {
		if c == "mcp" {
			t.Fatal("mcp named while turned off")
		}
	}
}

// spec: brief/skills-mcp.md#процессы-и-вызовы — an entry with an address reaches only a direction of the network list
func TestAnEntryWithAnAddressNeedsTheDirection(t *testing.T) {
	ex, work := mcpWork(t, `{"mcpServers":{"web":{"url":"http://127.0.0.1:1/mcp"}}}`)
	server, _ := mcpSessions(t, ex)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	list, err := listMCP(t, ctx, server, work)
	if err != nil || len(list) != 1 || list[0].Kind != "url" {
		t.Fatalf("%v %v", list, err)
	}
	_, _ = server.OpenStream(1)
	var rpc *protocol.RPCError
	err = server.Request(ctx, "mcp.request", map[string]any{"dir": work, "name": "web", "sha256": list[0].Print, "stream": 1, "method": "POST", "body": "{}"}, nil)
	if !errors.As(err, &rpc) || rpc.Code != CodeRefused {
		t.Fatalf("a direction outside the list was asked: %v", err)
	}
}
