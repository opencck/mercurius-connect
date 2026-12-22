package client

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/audio"
	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/screen"
	"github.com/opencck/mercurius-connect/shell"
)

// twoScreens is a display of two monitors, the second to the left of the first; each capture may show a new colour.
type twoScreens struct {
	fakeDisplay
	mu    sync.Mutex
	shade uint8
	asked []image.Rectangle
}

func (d *twoScreens) Monitors() []screen.Monitor {
	return []screen.Monitor{{Rect: image.Rect(-800, 0, 0, 600)}, {Rect: image.Rect(0, 0, 1000, 500), Primary: true}}
}

func (d *twoScreens) Capture(r image.Rectangle) (*image.RGBA, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asked = append(d.asked, r)
	img := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	img.Set(0, 0, color.RGBA{d.shade, 0, 0, 255})
	return img, nil
}

func (d *twoScreens) paint() { d.mu.Lock(); d.shade++; d.mu.Unlock() }

type watched struct {
	server *protocol.Session
	ex     *Exec
	mu     sync.Mutex
	events []map[string]any
	ended  chan string
}

// why is the reason the client told of the end of a view.
func (w *watched) why(t *testing.T) string {
	t.Helper()
	select {
	case s := <-w.ended:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("the end of the view was not told")
		return ""
	}
}

func (w *watched) phases() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := []string{}
	for _, e := range w.events {
		v, _ := e["viewer"].(string)
		out = append(out, e["phase"].(string)+":"+v)
	}
	return out
}

func watchSessions(t *testing.T, set func(*Exec)) *watched {
	t.Helper()
	w := &watched{ended: make(chan string, 8)}
	a, b := pipes()
	pol := protocol.DefaultPolicy()
	w.server = protocol.NewSession(a, pol, func(_ context.Context, _ *protocol.Session, method string, params json.RawMessage) (any, error) {
		if method == WatchEnded {
			var p struct{ Why string }
			_ = json.Unmarshal(params, &p)
			w.ended <- p.Why
		}
		return nil, protocol.ErrMethodNotFound
	})
	w.ex = NewExec(shell.Policy{}, nil)
	w.ex.OnEvent(func(name string, f map[string]any) {
		if name == "watch" {
			w.mu.Lock()
			w.events = append(w.events, f)
			w.mu.Unlock()
		}
	})
	set(w.ex)
	machine := protocol.NewSession(b, pol, Handler(w.ex))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = w.server.Run(ctx) }()
	go func() { _ = machine.Run(ctx) }()
	return w
}

func short(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// frame reads one picture: the size named before it and the JPEG.
func frame(t *testing.T, ctx context.Context, st *protocol.Stream, buf *[]byte) (int, int) {
	t.Helper()
	for {
		if len(*buf) >= 4 {
			if n := int(binary.BigEndian.Uint32(*buf)); len(*buf) >= 4+n {
				f := (*buf)[4 : 4+n]
				*buf = (*buf)[4+n:]
				if f[4] != 0xff || f[5] != 0xd8 {
					t.Fatal("not a JPEG")
				}
				return int(binary.BigEndian.Uint16(f)), int(binary.BigEndian.Uint16(f[2:]))
			}
		}
		b, err := st.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		*buf = append(*buf, b...)
	}
}

func TestTheChosenScreenIsShownLiveAndTold(t *testing.T) {
	d := &twoScreens{}
	w := watchSessions(t, func(e *Exec) { e.EnableWatch(d) })
	ctx := short(t)
	var list struct {
		Displays []struct {
			N, W, H int
			Primary bool
		}
	}
	if err := w.server.Request(ctx, "watch.displays", map[string]any{}, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Displays) != 2 || !list.Displays[0].Primary || list.Displays[1].W != 800 {
		t.Fatalf("screens %+v", list.Displays)
	}
	st, _ := w.server.OpenStream(1)
	if err := w.server.Request(ctx, "watch.screen", map[string]any{"stream": 1, "display": 2, "side": 400, "fps": 5, "viewer": "Vera\x1b[2J\u202e"}, nil); err != nil {
		t.Fatal(err)
	}
	var buf []byte
	if fw, fh := frame(t, ctx, st, &buf); fw != 400 || fh != 300 {
		t.Fatalf("picture %dx%d", fw, fh)
	}
	d.mu.Lock()
	first := d.asked[0]
	d.mu.Unlock()
	if first != image.Rect(-800, 0, 0, 600) {
		t.Fatalf("captured %v", first)
	}
	time.Sleep(500 * time.Millisecond) // nothing changes: nothing is sent
	d.paint()
	frame(t, ctx, st, &buf)
	if len(buf) != 0 {
		t.Fatal("a picture of a screen that did not change was sent")
	}
	if got := w.phases(); len(got) != 1 || got[0] != "start:Vera[2J" {
		t.Fatalf("told %v", got)
	}
	_ = st.Reset(ctx, "closed")
	if why := w.why(t); why == "" {
		t.Fatal("the end has no reason")
	}
	if got := w.phases(); got[len(got)-1] != "end:Vera[2J" {
		t.Fatalf("told %v", got)
	}
}

func TestThePersonEndsEveryViewAndNoMoreStart(t *testing.T) {
	w := watchSessions(t, func(e *Exec) { e.EnableWatch(&twoScreens{}) })
	ctx := short(t)
	for i := range MaxWatch {
		if _, err := w.server.OpenStream(uint32(2*i + 1)); err != nil {
			t.Fatal(err)
		}
		if err := w.server.Request(ctx, "watch.screen", map[string]any{"stream": 2*i + 1, "side": 400, "fps": 1, "viewer": "V"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = w.server.OpenStream(21)
	if err := w.server.Request(ctx, "watch.screen", map[string]any{"stream": 21, "side": 400, "fps": 1, "viewer": "V"}, nil); err == nil {
		t.Fatal("more people watch than allowed")
	}
	if !w.ex.StopWatch() {
		t.Fatal("nothing was turned off")
	}
	for range MaxWatch {
		if why := w.why(t); !strings.Contains(why, "person") {
			t.Fatalf("ended: %q", why)
		}
	}
	_, _ = w.server.OpenStream(23)
	if err := w.server.Request(ctx, "watch.screen", map[string]any{"stream": 23, "side": 400, "fps": 1, "viewer": "V"}, nil); err == nil {
		t.Fatal("shown after watch-off")
	}
	if slices.Contains(w.ex.Capabilities(), "watch") {
		t.Fatal("watch is still named")
	}
}

// stopping is a display whose capture lets the person turn the sharing off meanwhile.
type stopping struct {
	twoScreens
	stop func()
}

func (d *stopping) Capture(r image.Rectangle) (*image.RGBA, error) {
	d.stop()
	return d.twoScreens.Capture(r)
}

func TestTurnedOffWhileTheFirstPictureIsTaken(t *testing.T) {
	d := &stopping{}
	w := watchSessions(t, func(e *Exec) {
		d.stop = func() { e.StopWatch() }
		e.EnableWatch(d)
	})
	ctx := short(t)
	_, _ = w.server.OpenStream(1)
	if err := w.server.Request(ctx, "watch.screen", map[string]any{"stream": 1, "side": 400, "fps": 1, "viewer": "V"}, nil); err == nil {
		t.Fatal("shown after the person turned it off")
	}
}

func TestAPauseEndsTheViews(t *testing.T) {
	w := watchSessions(t, func(e *Exec) { e.EnableWatch(&twoScreens{}) })
	ctx := short(t)
	_, _ = w.server.OpenStream(1)
	if err := w.server.Request(ctx, "watch.screen", map[string]any{"stream": 1, "side": 400, "fps": 1, "viewer": "V"}, nil); err != nil {
		t.Fatal(err)
	}
	w.ex.SetPaused(true)
	if why := w.why(t); why != PausedReason {
		t.Fatalf("ended: %q", why)
	}
}

func TestWhatIsNotSharedWithPeopleIsRefused(t *testing.T) {
	// the screen for the agent (--screen) is not the screen for people (--watch)
	w := watchSessions(t, func(e *Exec) {
		e.EnableScreen(&twoScreens{})
		e.EnableListen(audio.Live{Taps: map[string]audio.Tap{audio.Mic: func(ctx context.Context, _ func([]byte)) error { <-ctx.Done(); return nil }}}, []string{audio.Mic})
	})
	ctx := short(t)
	_, _ = w.server.OpenStream(1)
	if err := w.server.Request(ctx, "watch.screen", map[string]any{"stream": 1, "viewer": "V"}, nil); err == nil {
		t.Fatal("the screen was shown without --watch")
	}
	_, _ = w.server.OpenStream(3)
	if err := w.server.Request(ctx, "watch.audio", map[string]any{"stream": 3, "source": "system", "viewer": "V"}, nil); err == nil {
		t.Fatal("a sound not shared was given")
	}
	if got := w.ex.Capabilities(); !slices.Contains(got, "listen:mic") || slices.Contains(got, "watch") {
		t.Fatalf("capabilities %v", got)
	}
}

func TestTheLiveSoundComesByTheClock(t *testing.T) {
	loud := func(ctx context.Context, push func([]byte)) error {
		b := make([]byte, 3200)
		for i := 0; i < len(b); i += 2 {
			binary.LittleEndian.PutUint16(b[i:], 1000)
		}
		for ctx.Err() == nil {
			push(b)
			time.Sleep(100 * time.Millisecond)
		}
		return nil
	}
	w := watchSessions(t, func(e *Exec) {
		e.EnableListen(audio.Live{Taps: map[string]audio.Tap{audio.Mic: loud, audio.System: loud}}, []string{audio.Both})
	})
	ctx := short(t)
	st, _ := w.server.OpenStream(1)
	if err := w.server.Request(ctx, "watch.audio", map[string]any{"stream": 1, "source": "both", "viewer": "V"}, nil); err != nil {
		t.Fatal(err)
	}
	var got []byte
	for len(got) < 16000 {
		b, err := st.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, b...)
	}
	mixed := false
	for i := 0; i+1 < len(got); i += 2 {
		mixed = mixed || binary.LittleEndian.Uint16(got[i:]) == 2000
	}
	if !mixed {
		t.Fatal("the two sounds are not together")
	}
}
