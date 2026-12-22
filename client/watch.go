package client

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opencck/mercurius-connect/audio"
	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/screen"
)

const (
	// MaxWatch views of the screen, and as many of the sound, at once
	MaxWatch = 3
	// MaxFPS pictures a second of a live view, MaxWatchSide the longest side of one
	MaxFPS       = 5
	MaxWatchSide = 1920
	// MaxWatchTime ends a view whatever the server thinks: it asks again, and the person is told again
	MaxWatchTime = 31 * time.Minute
)

// WatchEnded tells the server a view ended on this side, with why.
const WatchEnded = "watch.ended"

// watchState is the screen and the sound of this machine shown live to people the server lets: only with --watch and
// --listen, apart from what the agent may do. Every view is printed with who watches when it starts and when it ends.
//
// spec: brief/connections.md#живой-экран-и-звук
type watchState struct {
	display screen.Display
	live    audio.Live
	sounds  []string
	off     atomic.Bool

	mu    sync.Mutex
	next  int
	views map[int]view
}

type view struct {
	kind string
	end  context.CancelCauseFunc
}

func (e *Exec) watching() *watchState {
	if e.watch == nil {
		e.watch = &watchState{views: map[int]view{}}
	}
	return e.watch
}

// EnableWatch shows the screen to people through d; only main calls it, for --watch.
func (e *Exec) EnableWatch(d screen.Display) { e.watching().display = d }

// EnableListen lets people hear the sounds of l named here; only main calls it, for --listen.
func (e *Exec) EnableListen(l audio.Live, sounds []string) {
	w := e.watching()
	w.live, w.sounds = l, sounds
}

// StopWatch ends every live view and shows nothing more until the client is started again.
func (e *Exec) StopWatch() bool {
	if e.watch == nil || (e.watch.display == nil && len(e.watch.sounds) == 0) || e.watch.off.Swap(true) {
		return false
	}
	e.watch.endAll(errors.New("stopped by the person on this machine"))
	e.tell(Event{Done: true, Line: "WATCH: the live screen and sound are turned off; start the client again to share them"})
	e.notify("watch", map[string]any{"phase": "off"})
	return true
}

// EndWatch ends every live view: the link went, or the person paused the client.
func (e *Exec) EndWatch(why string) {
	if e.watch != nil {
		e.watch.endAll(errors.New(why))
	}
}

func (w *watchState) endAll(why error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, v := range w.views {
		v.end(why)
	}
}

func (w *watchState) add(kind string, end context.CancelCauseFunc) (int, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, v := range w.views {
		if v.kind == kind {
			n++
		}
	}
	if n >= MaxWatch {
		return 0, false
	}
	w.next++
	w.views[w.next] = view{kind, end}
	return w.next, true
}

func (w *watchState) remove(id int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.views, id)
}

// viewer is the name of who watches as this machine shows it: one line, short.
func viewer(name string) string {
	r := []rune(strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return -1
		}
		return r
	}, name)))
	if len(r) > 64 {
		r = r[:64]
	}
	if len(r) == 0 {
		return "?"
	}
	return string(r)
}

// watchDisplays answers the screens of this machine, counted from 1.
func (e *Exec) watchDisplays(params json.RawMessage) (any, error) {
	if err := decode(params, &struct{}{}); err != nil {
		return nil, err
	}
	if err := e.held("watch"); err != nil {
		return nil, err
	}
	var d screen.Display
	if e.watch != nil && !e.watch.off.Load() {
		d = e.watch.display
	}
	if d == nil && e.screen != nil && !e.screen.off.Load() {
		d = e.screen.display
	}
	if d == nil {
		return nil, e.refuse("watch", "the screen is not shared here")
	}
	out := []map[string]any{}
	for i, m := range screen.Monitors(d) {
		out = append(out, map[string]any{"n": i + 1, "w": m.Rect.Dx(), "h": m.Rect.Dy(), "primary": m.Primary})
	}
	return map[string]any{"displays": out}, nil
}

// begin counts a view and tells the person; done ends all of it.
func (e *Exec) begin(ctx context.Context, s *protocol.Session, st *protocol.Stream, kind, source, who string) (context.Context, func(error), error) {
	stream := st.ID()
	limit, stop := context.WithTimeout(context.WithoutCancel(ctx), MaxWatchTime)
	run, end := context.WithCancelCause(limit)
	id, ok := e.watch.add(kind, end)
	if !ok {
		end(nil)
		stop()
		_ = st.Reset(ctx, "busy")
		return nil, nil, &protocol.RPCError{Code: CodeBusy, Message: fmt.Sprintf("%d people already watch here", MaxWatch)}
	}
	// turned off or paused while the first picture was taken: that end did not see this view
	if e.watch.off.Load() || e.paused.Load() {
		end(nil)
		stop()
		e.watch.remove(id)
		_ = st.Reset(ctx, "refused")
		return nil, nil, e.refuse("watch", "the person on this machine stopped it")
	}
	name := viewer(who)
	what := map[string]string{"screen": "the screen", "audio": "the sound"}[kind]
	if source != "" {
		what += " (" + source + ")"
	}
	e.tell(Event{Line: "WATCH: " + name + " sees or hears " + what + " of this machine live — type watch-off and Enter to end it"})
	e.notify("watch", map[string]any{"phase": "start", "id": id, "kind": kind, "source": source, "viewer": name})
	go func() { // the server writes nothing here: the end of its side is the end of the view
		for {
			if _, err := st.Read(run); err != nil {
				end(errors.New("closed"))
				return
			}
		}
	}()
	go func() {
		select {
		case <-s.Done():
			end(errors.New("the link ended"))
		case <-run.Done():
		}
	}()
	done := func(failed error) {
		why := context.Cause(run)
		if failed != nil {
			why = failed
		}
		end(nil)
		stop()
		e.watch.remove(id)
		_ = st.Reset(context.WithoutCancel(ctx), "ended")
		e.tell(Event{Done: true, Line: "WATCH: " + name + " no longer sees or hears " + what})
		e.notify("watch", map[string]any{"phase": "end", "id": id, "kind": kind, "source": source, "viewer": name})
		text := ""
		if why != nil {
			text = why.Error()
		}
		_ = s.Notify(context.WithoutCancel(ctx), WatchEnded, map[string]any{"stream": stream, "why": text})
	}
	return run, done, nil
}

// watchScreen sends the pictures of a monitor into the stream until the server closes it: each is four bytes of its
// length, two of its width, two of its height and a JPEG. Nothing is sent while nothing on the screen changes; a slow
// reader gets fewer pictures, never late ones.
func (e *Exec) watchScreen(ctx context.Context, s *protocol.Session, params json.RawMessage) (any, error) {
	var p struct {
		Stream  uint32 `json:"stream"`
		Display int    `json:"display"`
		Side    int    `json:"side"`
		FPS     int    `json:"fps"`
		Viewer  string `json:"viewer"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	st, err := s.OpenStream(p.Stream)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad stream"}
	}
	fail := func(err error) (any, error) {
		_ = st.Reset(ctx, "refused")
		return nil, err
	}
	w := e.watch
	if w == nil || w.display == nil || w.off.Load() {
		return fail(e.refuse("watch", "the screen is not shown to people here: the person on this machine turned it off"))
	}
	if err := e.held("watch"); err != nil {
		return fail(err)
	}
	d, ok := screen.On(w.display, max(p.Display, 1))
	if !ok {
		return fail(e.refuse("watch", "no such screen on this machine"))
	}
	frames := &screen.Frames{Display: d, MaxSide: min(max(p.Side, 320), MaxWatchSide)}
	first, _, err := frames.Next()
	if err != nil {
		return fail(e.refuse("watch", "the screen was not captured: "+err.Error()))
	}
	source := ""
	if len(screen.Monitors(w.display)) > 1 {
		source = fmt.Sprintf("%d", max(p.Display, 1))
	}
	run, done, err := e.begin(ctx, s, st, "screen", source, p.Viewer)
	if err != nil {
		return nil, err
	}
	pause := time.Second / time.Duration(min(max(p.FPS, 1), MaxFPS))
	go func() {
		defer done(nil)
		send := func(f screen.Frame) bool {
			b := make([]byte, 8, 8+len(f.JPEG))
			binary.BigEndian.PutUint32(b, uint32(4+len(f.JPEG)))
			binary.BigEndian.PutUint16(b[4:], uint16(f.Width))
			binary.BigEndian.PutUint16(b[6:], uint16(f.Height))
			_, err := st.Write(run, append(b, f.JPEG...))
			return err == nil
		}
		if !send(first) {
			return
		}
		t := time.NewTicker(pause)
		defer t.Stop()
		for {
			select {
			case <-run.Done():
				return
			case <-t.C:
			}
			// a locked screen gives no picture for a while: the view waits for it
			if f, ok, err := frames.Next(); err == nil && ok && !send(f) {
				return
			}
		}
	}()
	return map[string]any{"width": first.Width, "height": first.Height}, nil
}

// watchAudio sends the live sound of a source into the stream until the server closes it: s16le, mono, 16 kHz. A slow
// reader loses pieces, the sound does not lag.
func (e *Exec) watchAudio(ctx context.Context, s *protocol.Session, params json.RawMessage) (any, error) {
	var p struct {
		Stream uint32 `json:"stream"`
		Source string `json:"source"`
		Viewer string `json:"viewer"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	st, err := s.OpenStream(p.Stream)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad stream"}
	}
	fail := func(err error) (any, error) {
		_ = st.Reset(ctx, "refused")
		return nil, err
	}
	w := e.watch
	if w == nil || len(w.sounds) == 0 || w.off.Load() {
		return fail(e.refuse("watch", "the sound is not given to people here: the person on this machine turned it off"))
	}
	if err := e.held("watch"); err != nil {
		return fail(err)
	}
	known := false
	for _, x := range w.sounds {
		known = known || x == p.Source
	}
	if !known {
		return fail(e.refuse("watch", "this sound is not shared on this machine"))
	}
	run, done, err := e.begin(ctx, s, st, "audio", p.Source, p.Viewer)
	if err != nil {
		return nil, err
	}
	go func() {
		pieces := make(chan []byte, 10)
		ended := make(chan error, 1)
		go func() {
			ended <- w.live.Listen(run, p.Source, func(pcm []byte) {
				select {
				case pieces <- pcm:
				default:
				}
			})
		}()
		for {
			select {
			case <-run.Done():
				done(nil)
				return
			case err := <-ended:
				done(err)
				return
			case pcm := <-pieces:
				if _, err := st.Write(run, pcm); err != nil {
					done(nil)
					return
				}
			}
		}
	}()
	return map[string]any{}, nil
}
