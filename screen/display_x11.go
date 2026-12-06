//go:build linux

package screen

import (
	"errors"
	"fmt"
	"image"
	"os"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

// The display of Linux X11 through the X protocol in pure Go (xgb) and the XTEST extension for input: no cgo. Wayland
// is refused — there input needs the compositor's consent.
//
// ref: references/hermes-agent/website/docs/user-guide/features/computer-use.md@e96221fa:L27-L31 — XTest for X11

type x11 struct {
	c        *xgb.Conn
	root     xproto.Window
	w, h     int
	min, max xproto.Keycode
}

// Open returns the display of this machine.
func Open() (Display, error) {
	if os.Getenv("WAYLAND_DISPLAY") != "" && os.Getenv("DISPLAY") == "" {
		return nil, errors.New("Wayland: the screen is not shared there")
	}
	if os.Getenv("DISPLAY") == "" {
		return nil, ErrUnavailable
	}
	c, err := xgb.NewConn()
	if err != nil {
		return nil, fmt.Errorf("X11: %w", err)
	}
	if err := xtest.Init(c); err != nil {
		c.Close()
		return nil, errors.New("X11 has no XTEST extension: input is not possible")
	}
	setup := xproto.Setup(c)
	s := setup.DefaultScreen(c)
	// the capture reads 32-bit pixels, least significant byte first (BGRX): another format would give wrong colours
	if setup.ImageByteOrder != xproto.ImageOrderLSBFirst || bitsPerPixel(setup, s.RootDepth) != 32 {
		c.Close()
		return nil, errors.New("X11: only 24/32-bit screens with LSB first byte order are supported")
	}
	return &x11{c: c, root: s.Root, w: int(s.WidthInPixels), h: int(s.HeightInPixels), min: setup.MinKeycode, max: setup.MaxKeycode}, nil
}

func bitsPerPixel(setup *xproto.SetupInfo, depth byte) byte {
	for _, f := range setup.PixmapFormats {
		if f.Depth == depth {
			return f.BitsPerPixel
		}
	}
	return 0
}

func (d *x11) Size() (int, int) { return d.w, d.h }

func (d *x11) Capture(r image.Rectangle) (*image.RGBA, error) {
	reply, err := xproto.GetImage(d.c, xproto.ImageFormatZPixmap, xproto.Drawable(d.root), int16(r.Min.X), int16(r.Min.Y), uint16(r.Dx()), uint16(r.Dy()), 0xffffffff).Reply()
	if err != nil {
		return nil, fmt.Errorf("X11 capture: %w", err)
	}
	img := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	if len(reply.Data) < len(img.Pix) {
		return nil, fmt.Errorf("X11 capture: %d bits per pixel are not supported", reply.Depth)
	}
	for i := 0; i+3 < len(img.Pix); i += 4 { // BGRX → RGBA
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = reply.Data[i+2], reply.Data[i+1], reply.Data[i], 255
	}
	return img, nil
}

func (d *x11) fake(kind, detail byte, x, y int16) error {
	if err := xtest.FakeInputChecked(d.c, kind, detail, 0, d.root, x, y, 0).Check(); err != nil {
		return err
	}
	_, err := xproto.GetInputFocus(d.c).Reply() // a round trip: the event is applied before the next one
	return err
}

func (d *x11) Move(x, y int) error { return d.fake(xproto.MotionNotify, 0, int16(x), int16(y)) }

func (d *x11) Button(b string, down bool) error {
	n := map[string]byte{"left": 1, "middle": 2, "right": 3}[b]
	if n == 0 {
		return fmt.Errorf("unknown button %q", b)
	}
	kind := byte(xproto.ButtonRelease)
	if down {
		kind = xproto.ButtonPress
	}
	return d.fake(kind, n, 0, 0)
}

// Scroll: dy > 0 scrolls down, dx > 0 to the right, in notches (buttons 4–7).
func (d *x11) Scroll(dx, dy int) error {
	click := func(btn byte, n int) error {
		for i := 0; i < n; i++ {
			if err := d.fake(xproto.ButtonPress, btn, 0, 0); err != nil {
				return err
			}
			if err := d.fake(xproto.ButtonRelease, btn, 0, 0); err != nil {
				return err
			}
		}
		return nil
	}
	switch {
	case dy > 0:
		if err := click(5, dy); err != nil {
			return err
		}
	case dy < 0:
		if err := click(4, -dy); err != nil {
			return err
		}
	}
	switch {
	case dx > 0:
		return click(7, dx)
	case dx < 0:
		return click(6, -dx)
	}
	return nil
}

var keysyms = map[string]xproto.Keysym{
	"enter": 0xff0d, "tab": 0xff09, "escape": 0xff1b, "backspace": 0xff08, "delete": 0xffff, "insert": 0xff63,
	"home": 0xff50, "end": 0xff57, "pageup": 0xff55, "pagedown": 0xff56, "left": 0xff51, "up": 0xff52,
	"right": 0xff53, "down": 0xff54, "space": 0x20, "ctrl": 0xffe3, "shift": 0xffe1, "option": 0xffe9,
	"win": 0xffeb, "cmd": 0xffeb, "capslock": 0xffe5, "printscreen": 0xff61,
}

func keysymOf(name string) (xproto.Keysym, error) {
	if k, ok := keysyms[name]; ok {
		return k, nil
	}
	if len(name) == 1 && (name[0] >= 'a' && name[0] <= 'z' || name[0] >= '0' && name[0] <= '9') {
		return xproto.Keysym(name[0]), nil
	}
	var n int
	if _, err := fmt.Sscanf(name, "f%d", &n); err == nil && n >= 1 && n <= 24 {
		return xproto.Keysym(0xffbe + n - 1), nil
	}
	return 0, fmt.Errorf("unknown key %q", name)
}

// mapping finds the keycode and the shift a keysym is typed with; ok false — the layout has none.
func (d *x11) mapping() (*xproto.GetKeyboardMappingReply, error) {
	return xproto.GetKeyboardMapping(d.c, d.min, byte(d.max-d.min+1)).Reply()
}

func find(m *xproto.GetKeyboardMappingReply, min xproto.Keycode, sym xproto.Keysym) (xproto.Keycode, bool, bool) {
	per := int(m.KeysymsPerKeycode)
	for i := 0; i*per < len(m.Keysyms); i++ {
		for col := 0; col < min2(per, 2); col++ {
			if m.Keysyms[i*per+col] == sym {
				return min + xproto.Keycode(i), col == 1, true
			}
		}
	}
	return 0, false, false
}

func min2(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (d *x11) press(code xproto.Keycode, shift bool, shiftCode xproto.Keycode) error {
	if shift {
		if err := d.fake(xproto.KeyPress, byte(shiftCode), 0, 0); err != nil {
			return err
		}
	}
	err := d.fake(xproto.KeyPress, byte(code), 0, 0)
	if err == nil {
		err = d.fake(xproto.KeyRelease, byte(code), 0, 0)
	}
	if shift {
		if e := d.fake(xproto.KeyRelease, byte(shiftCode), 0, 0); err == nil {
			err = e
		}
	}
	return err
}

// Type types each character with the key that has it; a character the layout lacks is put for a moment on a spare
// keycode (as xdotool does) and the keycode is cleared again.
func (d *x11) Type(text string) error {
	m, err := d.mapping()
	if err != nil {
		return err
	}
	shiftCode, _, _ := find(m, d.min, 0xffe1)
	spare, haveSpare := xproto.Keycode(0), false
	per := int(m.KeysymsPerKeycode)
	for i := len(m.Keysyms)/per - 1; i >= 0; i-- {
		empty := true
		for col := 0; col < per; col++ {
			if m.Keysyms[i*per+col] != 0 {
				empty = false
				break
			}
		}
		if empty {
			spare, haveSpare = d.min+xproto.Keycode(i), true
			break
		}
	}
	for _, r := range text {
		sym := xproto.Keysym(r)
		switch {
		case r == '\n':
			sym = 0xff0d
		case r == '\t':
			sym = 0xff09
		case r >= 0x100:
			sym = xproto.Keysym(0x01000000 | r)
		}
		// a shifted key needs Shift on the keyboard; without it the character goes the spare way
		if code, shift, ok := find(m, d.min, sym); ok && (!shift || shiftCode != 0) {
			if err := d.press(code, shift, shiftCode); err != nil {
				return err
			}
			continue
		}
		if !haveSpare {
			return fmt.Errorf("the character %q cannot be typed with this keyboard layout", r)
		}
		syms := make([]xproto.Keysym, per)
		syms[0], syms[min2(1, per-1)] = sym, sym
		if err := xproto.ChangeKeyboardMappingChecked(d.c, 1, spare, byte(per), syms).Check(); err != nil {
			return err
		}
		time.Sleep(20 * time.Millisecond)
		err := d.press(spare, false, shiftCode)
		_ = xproto.ChangeKeyboardMappingChecked(d.c, 1, spare, byte(per), make([]xproto.Keysym, per)).Check()
		if err != nil {
			return err
		}
	}
	return nil
}

// Keys presses the keys in order and releases them in reverse.
func (d *x11) Keys(keys []string) error {
	m, err := d.mapping()
	if err != nil {
		return err
	}
	codes := make([]xproto.Keycode, 0, len(keys))
	for _, k := range keys {
		sym, err := keysymOf(k)
		if err != nil {
			return err
		}
		code, _, ok := find(m, d.min, sym)
		if !ok {
			return fmt.Errorf("the key %q is not on this keyboard", k)
		}
		codes = append(codes, code)
	}
	for _, c := range codes {
		if err := d.fake(xproto.KeyPress, byte(c), 0, 0); err != nil {
			return err
		}
	}
	for i := len(codes) - 1; i >= 0; i-- {
		if err := d.fake(xproto.KeyRelease, byte(codes[i]), 0, 0); err != nil {
			return err
		}
	}
	return nil
}

func (d *x11) Close() { d.c.Close() }
