package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/screen"
)

// MaxShotSide is the longest side of a screenshot the server may ask for.
const MaxShotSide = 2576

// screenState is the screen of this machine, shared only when the client started with --screen: one action at a time,
// each printed, and the person at the machine stops the sharing by typing "stop".
//
// spec: brief/connections.md#экран-и-ввод
type screenState struct {
	display screen.Display
	mu      sync.Mutex
	off     atomic.Bool
	told    atomic.Bool
}

// EnableScreen shares the screen through d; only main calls it, for --screen.
func (e *Exec) EnableScreen(d screen.Display) {
	e.screen = &screenState{display: d}
}

// StopScreen ends the sharing of the screen until the client is started again: the person at the machine typed stop
// (or screen-off). False when the screen was not shared or is already off.
func (e *Exec) StopScreen() bool {
	if e.screen == nil || e.screen.off.Swap(true) {
		return false
	}
	e.tell(Event{Done: true, Line: "SCREEN: sharing stopped by the user; start the client with --screen to share again"})
	e.notify("screen", map[string]any{"phase": "stop", "action": "stop"})
	return true
}

// NoInput says, when the screen is shared, that the terminal gives no input: in a service or under nohup stop cannot
// be typed, only stopping the client ends the sharing.
func (e *Exec) NoInput() {
	if e.screen != nil && !e.screen.off.Load() {
		e.tell(Event{Done: true, Line: "SCREEN: this terminal gives no input — typing stop is not possible; stop the client to end the sharing"})
	}
}

type spaceParams struct {
	W      int   `json:"w"`
	H      int   `json:"h"`
	Region []int `json:"region,omitempty"`
}

func (s spaceParams) space() (screen.Space, error) {
	sp := screen.Space{W: s.W, H: s.H}
	switch len(s.Region) {
	case 0:
	case 4:
		sp.Region = image.Rect(s.Region[0], s.Region[1], s.Region[2], s.Region[3])
	default:
		return sp, fmt.Errorf("a region is four numbers")
	}
	if s.W < 1 || s.H < 1 || s.W > 20000 || s.H > 20000 {
		return sp, fmt.Errorf("a bad space")
	}
	return sp, nil
}

func region(r image.Rectangle) []int {
	if r.Empty() {
		return nil
	}
	return []int{r.Min.X, r.Min.Y, r.Max.X, r.Max.Y}
}

func (e *Exec) screenReady(action string) (*screenState, error) {
	st := e.screen
	switch {
	case st == nil:
		return nil, e.refuse("screen", "the screen is not shared: the client was started without --screen")
	case st.off.Load():
		return nil, e.refuse("screen", "the user stopped sharing the screen")
	}
	if err := e.held("screen"); err != nil {
		return nil, err
	}
	if !st.told.Swap(true) {
		e.tell(Event{Line: "SCREEN: the agent is using the screen of this machine — type stop and Enter to end it"})
		e.notify("screen", map[string]any{"phase": "start", "action": action})
	}
	return st, nil
}

// screenShot answers with the size and sum of a screenshot, then sends the PNG into the stream the server opened.
func (e *Exec) screenShot(ctx context.Context, s *protocol.Session, params json.RawMessage) (any, error) {
	var p struct {
		Stream  uint32 `json:"stream"`
		MaxSide int    `json:"max_side"`
		// Display is a monitor counted from 1; absent — the primary one, as before
		Display int `json:"display,omitempty"`
		Zoom    *struct {
			Space spaceParams `json:"space"`
			Box   []int       `json:"box"`
		} `json:"zoom,omitempty"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	st, err := s.OpenStream(p.Stream)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad stream"}
	}
	sc, err := e.screenReady("shot")
	if err != nil {
		_ = st.Reset(ctx, "refused")
		return nil, err
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	maxSide := min(max(p.MaxSide, 200), MaxShotSide)
	display, ok := screen.On(sc.display, p.Display)
	if !ok {
		_ = st.Reset(ctx, "refused")
		return nil, e.refuse("screen", "no such screen on this machine")
	}
	var r *image.Rectangle
	what := "screenshot"
	if p.Zoom != nil {
		sp, err := p.Zoom.Space.space()
		if err != nil || len(p.Zoom.Box) != 4 {
			_ = st.Reset(ctx, "refused")
			return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad zoom"}
		}
		w, h := display.Size()
		x1, y1 := screen.Map(sp, w, h, p.Zoom.Box[0], p.Zoom.Box[1])
		x2, y2 := screen.Map(sp, w, h, p.Zoom.Box[2], p.Zoom.Box[3])
		rr := image.Rect(x1, y1, x2+1, y2+1)
		r = &rr
		what = fmt.Sprintf("zoom %d,%d-%d,%d", x1, y1, x2, y2)
	}
	shot, err := screen.Take(display, maxSide, r)
	if err != nil {
		_ = st.Reset(ctx, "failed")
		e.tell(Event{Done: true, Line: "SCREEN: " + what + " failed"})
		return nil, e.refuse("screen", "the screen was not captured: "+err.Error())
	}
	e.notify("screen", map[string]any{"phase": "act", "action": "shot"})
	sum := sha256.Sum256(shot.PNG)
	e.tell(Event{Done: true, Line: fmt.Sprintf("SCREEN: %s %dx%d", what, shot.Width, shot.Height)})
	bg := context.WithoutCancel(ctx)
	go func() {
		for off := 0; off < len(shot.PNG); off += 32 << 10 {
			if _, err := st.Write(bg, shot.PNG[off:min(off+32<<10, len(shot.PNG))]); err != nil {
				_ = st.Reset(bg, "failed")
				return
			}
		}
		_ = st.CloseWrite(bg)
	}()
	return map[string]any{
		"width": shot.Width, "height": shot.Height, "size": len(shot.PNG), "sha256": hex.EncodeToString(sum[:]),
		"space": map[string]any{"w": shot.Space.W, "h": shot.Space.H, "region": region(shot.Space.Region)},
	}, nil
}

// screenAct does one thing on the screen; coordinates are in pixels of the shot named by space.
func (e *Exec) screenAct(params json.RawMessage) (any, error) {
	var p struct {
		Action  string      `json:"action"`
		X       int         `json:"x"`
		Y       int         `json:"y"`
		X2      int         `json:"x2"`
		Y2      int         `json:"y2"`
		Button  string      `json:"button"`
		Text    string      `json:"text"`
		Keys    string      `json:"keys"`
		DX      int         `json:"dx"`
		DY      int         `json:"dy"`
		Display int         `json:"display,omitempty"`
		Space   spaceParams `json:"space"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	sc, err := e.screenReady(p.Action)
	if err != nil {
		return nil, err
	}
	if len(p.Text) > 4000 || len(p.Keys) > 100 || p.DX < -50 || p.DX > 50 || p.DY < -50 || p.DY > 50 {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "too much at once"}
	}
	sp, err := p.Space.space()
	if err != nil && p.Action != "type" && p.Action != "key" {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: err.Error()}
	}
	display, ok := screen.On(sc.display, p.Display)
	if !ok {
		return nil, e.refuse("screen", "no such screen on this machine")
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	line := fmt.Sprintf("SCREEN: %s", p.Action)
	switch p.Action {
	case "type":
		// the person at the machine sees what is typed, to stop a harmful text in time
		shown := []rune(visible(p.Text))
		if len(shown) > 200 {
			shown = append(shown[:200], '…')
		}
		line += fmt.Sprintf(" %q", string(shown))
	case "key":
		line += " " + visible(p.Keys)
	default:
		line += fmt.Sprintf(" at %d,%d of %dx%d", p.X, p.Y, sp.W, sp.H)
	}
	e.tell(Event{Line: line})
	a := screen.Action{Kind: p.Action, X: p.X, Y: p.Y, X2: p.X2, Y2: p.Y2, Button: p.Button, Text: p.Text, Keys: p.Keys, DX: p.DX, DY: p.DY, Space: sp}
	if err := screen.Do(display, a); err != nil {
		e.tell(Event{Done: true, Line: line + " refused: " + err.Error()})
		return nil, e.refuse("screen", err.Error())
	}
	e.notify("screen", map[string]any{"phase": "act", "action": p.Action})
	// a moment for the screen to answer before the next shot
	time.Sleep(150 * time.Millisecond)
	e.tell(Event{Done: true, Line: line + " done"})
	return map[string]any{}, nil
}
