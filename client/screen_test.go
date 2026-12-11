package client

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/screen"
	"github.com/opencck/mercurius-connect/shell"
)

type fakeDisplay struct{ moved [][2]int }

func (f *fakeDisplay) Size() (int, int) { return 2880, 1620 }
func (f *fakeDisplay) Capture(r image.Rectangle) (*image.RGBA, error) {
	return image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy())), nil
}
func (f *fakeDisplay) Move(x, y int) error       { f.moved = append(f.moved, [2]int{x, y}); return nil }
func (f *fakeDisplay) Button(string, bool) error { return nil }
func (f *fakeDisplay) Scroll(int, int) error     { return nil }
func (f *fakeDisplay) Type(string) error         { return nil }
func (f *fakeDisplay) Keys([]string) error       { return nil }
func (f *fakeDisplay) Close()                    {}

var _ screen.Display = (*fakeDisplay)(nil)

func screenSessions(t *testing.T, d screen.Display, stop io.Reader) *protocol.Session {
	t.Helper()
	a, b := pipes()
	pol := protocol.DefaultPolicy()
	server := protocol.NewSession(a, pol, func(context.Context, *protocol.Session, string, json.RawMessage) (any, error) {
		return nil, protocol.ErrMethodNotFound
	})
	ex := NewExec(shell.Policy{}, nil)
	if d != nil {
		ex.EnableScreen(d)
		if typed, _ := io.ReadAll(stop); strings.TrimSpace(string(typed)) == "stop" {
			ex.StopScreen()
		}
	}
	machine := protocol.NewSession(b, pol, Handler(ex))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = server.Run(ctx) }()
	go func() { _ = machine.Run(ctx) }()
	return server
}

func TestAScreenshotComesThroughAStream(t *testing.T) {
	server := screenSessions(t, &fakeDisplay{}, strings.NewReader(""))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, err := server.OpenStream(1)
	if err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Width, Height, Size int
	}
	if err := server.Request(ctx, "screen.shot", map[string]any{"stream": 1, "max_side": 1280}, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Width != 1280 || answer.Height != 720 {
		t.Fatalf("got %dx%d", answer.Width, answer.Height)
	}
	got := 0
	for {
		chunk, err := st.Read(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got += len(chunk)
	}
	if got != answer.Size {
		t.Fatalf("%d bytes of %d", got, answer.Size)
	}
}

func TestAClickLandsOnTheScaledScreen(t *testing.T) {
	d := &fakeDisplay{}
	server := screenSessions(t, d, strings.NewReader(""))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Request(ctx, "screen.act", map[string]any{"action": "click", "x": 100, "y": 50, "space": map[string]any{"w": 1920, "h": 1080}}, nil); err != nil {
		t.Fatal(err)
	}
	if len(d.moved) != 1 || d.moved[0] != [2]int{150, 75} {
		t.Fatalf("moved %v", d.moved)
	}
	if err := server.Request(ctx, "screen.act", map[string]any{"action": "key", "keys": "ctrl+alt+del", "space": map[string]any{"w": 1, "h": 1}}, nil); err == nil {
		t.Fatal("a blocked combo was pressed")
	}
}

func TestWithoutTheFlagTheScreenIsRefused(t *testing.T) {
	server := screenSessions(t, nil, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Request(ctx, "screen.act", map[string]any{"action": "click", "x": 1, "y": 1, "space": map[string]any{"w": 10, "h": 10}}, nil); err == nil {
		t.Fatal("the screen was used without --screen")
	}
}

func TestStopEndsTheSharing(t *testing.T) {
	server := screenSessions(t, &fakeDisplay{}, strings.NewReader("stop\n"))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	time.Sleep(50 * time.Millisecond)
	if err := server.Request(ctx, "screen.act", map[string]any{"action": "move", "x": 1, "y": 1, "space": map[string]any{"w": 10, "h": 10}}, nil); err == nil {
		t.Fatal("the screen was used after stop")
	}
}
