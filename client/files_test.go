package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

type msg struct {
	binary bool
	b      []byte
}

// pipe is one end of an in-memory connection between two sessions.
type pipe struct {
	in, out chan msg
	closed  chan struct{}
	once    *sync.Once
}

func pipes() (*pipe, *pipe) {
	a, b := make(chan msg, 4096), make(chan msg, 4096)
	closed, once := make(chan struct{}), &sync.Once{}
	return &pipe{a, b, closed, once}, &pipe{b, a, closed, once}
}

func (p *pipe) send(ctx context.Context, m msg) error {
	select {
	case p.out <- m:
		return nil
	case <-p.closed:
		return io.ErrClosedPipe
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (p *pipe) WriteText(ctx context.Context, b []byte) error   { return p.send(ctx, msg{false, b}) }
func (p *pipe) WriteBinary(ctx context.Context, b []byte) error { return p.send(ctx, msg{true, b}) }
func (p *pipe) Read(ctx context.Context) (bool, []byte, error) {
	select {
	case m := <-p.in:
		return m.binary, m.b, nil
	case <-p.closed:
		return false, nil, io.EOF
	case <-ctx.Done():
		return false, nil, ctx.Err()
	}
}
func (p *pipe) Close(int, string) error { p.once.Do(func() { close(p.closed) }); return nil }

// sessions: a "server" session and a machine session serving the methods of the client.
func sessions(t *testing.T, policy shell.Policy) *protocol.Session {
	t.Helper()
	a, b := pipes()
	pol := protocol.Policy{Ping: 25, Pong: 10, Frame: 16 << 10, Window: 64 << 10, Streams: 8}
	server := protocol.NewSession(a, pol, func(context.Context, *protocol.Session, string, json.RawMessage) (any, error) {
		return nil, protocol.ErrMethodNotFound
	})
	machine := protocol.NewSession(b, pol, Handler(NewExec(policy, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = server.Run(ctx) }()
	go func() { _ = machine.Run(ctx) }()
	return server
}

func TestAFileGoesBothWaysThroughAStream(t *testing.T) {
	root := t.TempDir()
	server := sessions(t, shell.Policy{Files: []string{root}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	data := bytes.Repeat([]byte("0123456789"), 50_000) // several windows
	sum := sha256.Sum256(data)

	// server → machine: the machine answers, then the bytes go, then the outcome comes back on the stream
	up, err := server.OpenStream(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Request(ctx, "file.write", map[string]any{"path": filepath.Join(root, "up.bin"), "stream": 1, "size": len(data), "sha256": hex.EncodeToString(sum[:]), "overwrite": false}, nil); err != nil {
		t.Fatal(err)
	}
	for off := 0; off < len(data); off += 8192 {
		if _, err := up.Write(ctx, data[off:min(off+8192, len(data))]); err != nil {
			t.Fatal(err)
		}
	}
	_ = up.CloseWrite(ctx)
	var outcome bytes.Buffer
	for {
		chunk, err := up.Read(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		outcome.Write(chunk)
	}
	if outcome.String() != `{"size":500000}` {
		t.Fatalf("outcome %q", outcome.String())
	}
	if got, _ := os.ReadFile(filepath.Join(root, "up.bin")); !bytes.Equal(got, data) {
		t.Fatal("the file on the machine differs")
	}

	// machine → server: the size and the sum come in the answer, the bytes after it
	down, err := server.OpenStream(3)
	if err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Size   int64  `json:"size"`
		Sha256 string `json:"sha256"`
	}
	if err := server.Request(ctx, "file.read", map[string]any{"path": filepath.Join(root, "up.bin"), "stream": 3, "max": 1 << 20}, &answer); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	for {
		chunk, err := down.Read(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got.Write(chunk)
	}
	if !bytes.Equal(got.Bytes(), data) || answer.Sha256 != hex.EncodeToString(sum[:]) || answer.Size != int64(len(data)) {
		t.Fatalf("%d %s", got.Len(), answer.Sha256)
	}
}

func TestARefusedReadResetsTheStream(t *testing.T) {
	root := t.TempDir()
	server := sessions(t, shell.Policy{Files: []string{root}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	down, _ := server.OpenStream(5)
	err := server.Request(ctx, "file.read", map[string]any{"path": filepath.Join(t.TempDir(), "x"), "stream": 5, "max": 10}, nil)
	var rpc *protocol.RPCError
	if !errors.As(err, &rpc) || rpc.Code != CodeRefused {
		t.Fatalf("%v", err)
	}
	if _, err := down.Read(ctx); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the stream was left open: %v", err)
	}
}

// spec: brief/connections.md#разрешение-на-папку-машины
func TestTheClientSaysWhereAFileLands(t *testing.T) {
	all := t.TempDir()
	root := filepath.Join(all, "game")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	h := Handler(NewExec(shell.Policy{Files: []string{all}}, nil))
	for path, want := range map[string]string{filepath.Join(root, "a"): `{"inside":true}`, filepath.Join(all, "a"): `{"inside":false}`, "relative": `{"inside":false}`} {
		got, err := h(context.Background(), nil, "file.where", json.RawMessage(`{"path":`+quote(path)+`,"root":`+quote(root)+`}`))
		if b, _ := json.Marshal(got); err != nil || string(b) != want {
			t.Errorf("%s: %s %v", path, b, err)
		}
	}
}

// spec: brief/connections.md#докачка — both sides through the stream: the link breaks, the second request finishes it
func TestAFileBrokenHalfWayIsFinishedInASecondRequest(t *testing.T) {
	root := t.TempDir()
	ex := NewExec(shell.Policy{Files: []string{root}}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	link := func() (*protocol.Session, *pipe) {
		a, b := pipes()
		pol := protocol.Policy{Ping: 25, Pong: 10, Frame: 16 << 10, Window: 64 << 10, Streams: 8}
		server := protocol.NewSession(a, pol, func(context.Context, *protocol.Session, string, json.RawMessage) (any, error) {
			return nil, protocol.ErrMethodNotFound
		})
		machine := protocol.NewSession(b, pol, Handler(ex))
		go func() { _ = server.Run(ctx) }()
		go func() { _ = machine.Run(ctx) }()
		return server, a
	}
	data := bytes.Repeat([]byte("0123456789"), 100_000)
	sum := sha256.Sum256(data)
	path := filepath.Join(root, "a.bin")
	params := map[string]any{"path": path, "stream": 1, "size": len(data), "sha256": hex.EncodeToString(sum[:]), "overwrite": true, "window": 1 << 20, "resume": true}
	offset := func(s *protocol.Session, method string, params map[string]any) int {
		t.Helper()
		var a struct {
			Offset int `json:"offset"`
		}
		if err := s.Request(ctx, method, params, &a); err != nil {
			t.Fatal(err)
		}
		return a.Offset
	}

	server, wire := link()
	up, err := server.OpenStreamWindow(1, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if got := offset(server, "file.write", params); got != 0 {
		t.Fatalf("offset %d", got)
	}
	if _, err := up.Write(ctx, data[:400_000]); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	_ = wire.Close(1006, "")
	time.Sleep(300 * time.Millisecond)

	server, _ = link()
	up, err = server.OpenStreamWindow(1, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	from := offset(server, "file.write", params)
	if from != 400_000 {
		t.Fatalf("offset %d", from)
	}
	if _, err := up.Write(ctx, data[from:]); err != nil {
		t.Fatal(err)
	}
	_ = up.CloseWrite(ctx)
	if out, err := up.Read(ctx); err != nil || string(out) != `{"size":1000000}` {
		t.Fatalf("%q %v", out, err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, data) {
		t.Fatal("the file is not whole")
	}

	// the other way: the server has the beginning of the same file
	down, err := server.OpenStream(3)
	if err != nil {
		t.Fatal(err)
	}
	read := map[string]any{"path": path, "stream": 3, "max": 0, "offset": 999_990, "expect": hex.EncodeToString(sum[:])}
	if got := offset(server, "file.read", read); got != 999_990 {
		t.Fatalf("offset %d", got)
	}
	if rest, err := down.Read(ctx); err != nil || string(rest) != "0123456789" {
		t.Fatalf("%q %v", rest, err)
	}
	if err := server.Request(ctx, "file.read", map[string]any{"path": path, "stream": 5, "max": 0, "plain": true, "offset": 5}, nil); err == nil {
		t.Error("a file of a skill was taken by a part")
	}
	if err := server.Request(ctx, "file.read", map[string]any{"path": path, "stream": 7, "max": 0, "window": 32 << 20}, nil); err == nil {
		t.Error("a window over the cap was taken")
	}
}

// The sum of the file to be replaced goes with the request; without overwrite there is nothing to replace.
func TestFileWriteTakesExpect(t *testing.T) {
	root := t.TempDir()
	server := sessions(t, shell.Policy{Files: []string{root}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	path := filepath.Join(root, "a.txt")
	if err := os.WriteFile(path, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	hexOf := func(text string) string {
		h := sha256.Sum256([]byte(text))
		return hex.EncodeToString(h[:])
	}
	for i, c := range []struct {
		expect    string
		overwrite bool
		code      int
	}{{hexOf("other"), true, CodeRefused}, {hexOf("before"), false, protocol.CodeInvalidParams}, {hexOf("before"), true, 0}} {
		id := uint32(1 + 2*i)
		st, err := server.OpenStream(id)
		if err != nil {
			t.Fatal(err)
		}
		err = server.Request(ctx, "file.write", map[string]any{"path": path, "stream": id, "size": 5, "sha256": hexOf("after"), "overwrite": c.overwrite, "expect": c.expect}, nil)
		var rpc *protocol.RPCError
		if c.code != 0 {
			if !errors.As(err, &rpc) || rpc.Code != c.code {
				t.Fatalf("%+v: %v", c, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Write(ctx, []byte("after")); err != nil {
			t.Fatal(err)
		}
		_ = st.CloseWrite(ctx)
		for err == nil {
			_, err = st.Read(ctx)
		}
		if !errors.Is(err, io.EOF) {
			t.Fatal(err)
		}
	}
	if got, _ := os.ReadFile(path); string(got) != "after" {
		t.Fatalf("%q", got)
	}
}
