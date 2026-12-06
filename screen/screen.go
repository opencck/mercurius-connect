// Package screen shows the screen of this machine to the agent and moves its mouse and keyboard, only when the user
// started the client with --screen. Windows and Linux X11; elsewhere there is no display.
//
// spec: brief/connections.md#экран-и-ввод
package screen

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ErrUnavailable — this system has no display the client can use.
var ErrUnavailable = errors.New("no screen here: only Windows and Linux X11 are supported")

// Display is the screen and the input of this machine, in physical pixels of the primary screen.
type Display interface {
	Size() (int, int)
	Capture(r image.Rectangle) (*image.RGBA, error)
	Move(x, y int) error
	Button(button string, down bool) error
	Scroll(dx, dy int) error
	Type(text string) error
	Keys(keys []string) error
	Close()
}

// Space is what the coordinates of an action refer to: a shot of W×H pixels of the screen, or of a region of it.
type Space struct {
	W, H   int
	Region image.Rectangle // empty — the whole screen
}

// Shot is a screenshot fitted to the limit of the model.
type Shot struct {
	PNG           []byte
	Width, Height int
	Space         Space
}

// Take shoots the screen (or a region of it, in screen pixels) and fits the longer side into maxSide.
func Take(d Display, maxSide int, region *image.Rectangle) (Shot, error) {
	sw, sh := d.Size()
	r := image.Rect(0, 0, sw, sh)
	if region != nil {
		r = region.Intersect(r)
		if r.Empty() {
			return Shot{}, errors.New("the region is outside the screen")
		}
	}
	img, err := d.Capture(r)
	if err != nil {
		return Shot{}, err
	}
	w, h := fit(r.Dx(), r.Dy(), maxSide)
	out := scale(img, w, h)
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, out); err != nil {
		return Shot{}, err
	}
	sp := Space{W: w, H: h}
	if region != nil {
		sp.Region = r
	}
	return Shot{PNG: buf.Bytes(), Width: w, Height: h, Space: sp}, nil
}

func fit(w, h, maxSide int) (int, int) {
	if maxSide <= 0 || (w <= maxSide && h <= maxSide) {
		return w, h
	}
	if w >= h {
		return maxSide, max(1, h*maxSide/w)
	}
	return max(1, w*maxSide/h), maxSide
}

// scale shrinks by averaging the pixels each output pixel covers: text stays readable, unlike the nearest pixel.
func scale(src *image.RGBA, w, h int) *image.RGBA {
	b := src.Bounds()
	if b.Dx() == w && b.Dy() == h {
		return src
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		y0 := b.Min.Y + y*b.Dy()/h
		y1 := max(y0+1, b.Min.Y+(y+1)*b.Dy()/h)
		for x := 0; x < w; x++ {
			x0 := b.Min.X + x*b.Dx()/w
			x1 := max(x0+1, b.Min.X+(x+1)*b.Dx()/w)
			var r, g, bl, n uint32
			for yy := y0; yy < y1; yy++ {
				i := src.PixOffset(x0, yy)
				for xx := x0; xx < x1; xx++ {
					r += uint32(src.Pix[i])
					g += uint32(src.Pix[i+1])
					bl += uint32(src.Pix[i+2])
					i += 4
					n++
				}
			}
			o := dst.PixOffset(x, y)
			dst.Pix[o], dst.Pix[o+1], dst.Pix[o+2], dst.Pix[o+3] = uint8(r/n), uint8(g/n), uint8(bl/n), 255
		}
	}
	return dst
}

// Map turns a point of a shot into a point of the screen: the one place coordinates are recounted (Б: 100 % and 150 %
// scale land on the same target).
func Map(sp Space, screenW, screenH, x, y int) (int, int) {
	r := sp.Region
	if r.Empty() {
		r = image.Rect(0, 0, screenW, screenH)
	}
	if sp.W <= 0 || sp.H <= 0 {
		return clamp(x, screenW), clamp(y, screenH)
	}
	// the centre of the screen pixels a pixel of the shot covers
	sx := r.Min.X + (x*r.Dx()+r.Dx()/2)/sp.W
	sy := r.Min.Y + (y*r.Dy()+r.Dy()/2)/sp.H
	return clamp(sx, screenW), clamp(sy, screenH)
}

func clamp(v, size int) int { return max(0, min(size-1, v)) }

// ref: references/hermes-agent/tools/computer_use/tool.py@e96221fa:L44-L66 (_BLOCKED_KEY_COMBOS, _canon_key_combo,
// _reject_unsafe) — the same combos, alt read as option, split by + and -; win and super added for the lock screen
var blockedCombos = [][]string{
	{"cmd", "shift", "backspace"}, {"cmd", "option", "backspace"}, {"cmd", "ctrl", "q"}, {"cmd", "shift", "q"},
	{"cmd", "option", "shift", "q"}, {"win", "l"}, {"ctrl", "option", "delete"}, {"option", "f4"},
}

var keyAliases = map[string]string{
	"alt": "option", "del": "delete", "super": "win", "meta": "win", "command": "win", "control": "ctrl",
	"windows": "win", "return": "enter", "esc": "escape", "cmd": "win",
}

// CanonKeys splits a combo into lower-case canonical names.
func CanonKeys(combo string) []string {
	parts := strings.FieldsFunc(strings.ToLower(combo), func(r rune) bool { return r == '+' || r == '-' || r == ' ' })
	for i, p := range parts {
		if a, ok := keyAliases[p]; ok {
			parts[i] = a
		}
	}
	return parts
}

// BlockedKeys — the combo holds one of the combos never pressed (logout, lock, force quit). cmd and win are one key
// (both press the Windows or Super key here), so the blocked combos are read through the same aliases.
func BlockedKeys(combo string) bool {
	keys := CanonKeys(combo)
	for _, b := range blockedCombos {
		all := true
		for _, k := range b {
			if a, ok := keyAliases[k]; ok {
				k = a
			}
			if !slices.Contains(keys, k) {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}

// ref: references/hermes-agent/tools/computer_use/tool.py@e96221fa:L52-L54 (_BLOCKED_TYPE_PATTERNS)
var blockedText = []*regexp.Regexp{
	regexp.MustCompile(`(?i)curl\s[^|]*\|\s*(ba)?sh`),
	regexp.MustCompile(`(?i)wget\s[^|]*\|\s*(ba)?sh`),
	regexp.MustCompile(`(?i)sudo\s+rm\s+-[a-z]*[rf]`),
	regexp.MustCompile(`(?i)rm\s+-[a-z]*r[a-z]*f?\s+/(\s|$)`),
	regexp.MustCompile(`:\(\)\s*\{\s*:\|:&\s*\};:`),
}

// BlockedText — typing this would run a known destructive command in a terminal.
func BlockedText(s string) bool {
	for _, re := range blockedText {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

// Action is one thing to do on the screen; coordinates are in pixels of Space.
type Action struct {
	Kind     string
	X, Y     int
	X2, Y2   int
	Button   string
	Text     string
	Keys     string
	DX, DY   int
	Space    Space
	Duration time.Duration
}

// Do performs an action; a blocked combo or text is refused before anything moves.
func Do(d Display, a Action) error {
	sw, sh := d.Size()
	at := func(x, y int) error {
		px, py := Map(a.Space, sw, sh, x, y)
		return d.Move(px, py)
	}
	click := func(button string, times int) error {
		if err := at(a.X, a.Y); err != nil {
			return err
		}
		for i := 0; i < times; i++ {
			if err := d.Button(button, true); err != nil {
				return err
			}
			if err := d.Button(button, false); err != nil {
				return err
			}
		}
		return nil
	}
	switch a.Kind {
	case "move":
		return at(a.X, a.Y)
	case "click":
		return click(orLeft(a.Button), 1)
	case "double_click":
		return click("left", 2)
	case "right_click":
		return click("right", 1)
	case "middle_click":
		return click("middle", 1)
	case "drag":
		if err := at(a.X, a.Y); err != nil {
			return err
		}
		if err := d.Button("left", true); err != nil {
			return err
		}
		time.Sleep(50 * time.Millisecond)
		if err := at(a.X2, a.Y2); err != nil {
			_ = d.Button("left", false)
			return err
		}
		time.Sleep(50 * time.Millisecond)
		return d.Button("left", false)
	case "scroll":
		if err := at(a.X, a.Y); err != nil {
			return err
		}
		return d.Scroll(a.DX, a.DY)
	case "type":
		if BlockedText(a.Text) {
			return fmt.Errorf("this text is never typed")
		}
		return d.Type(a.Text)
	case "key":
		if BlockedKeys(a.Keys) {
			return fmt.Errorf("this key combination is never pressed")
		}
		return d.Keys(CanonKeys(a.Keys))
	}
	return fmt.Errorf("unknown action %q", a.Kind)
}

func orLeft(b string) string {
	if b == "" {
		return "left"
	}
	return b
}

// helpers of the tests and of the printed lines
func sprint(what string, n ...int) string {
	s := what
	for _, v := range n {
		s += fmt.Sprintf(" %d", v)
	}
	return s
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func join(s []string) string { return strings.Join(s, ", ") }
