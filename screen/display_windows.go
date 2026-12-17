//go:build windows

package screen

import (
	"errors"
	"fmt"
	"image"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// The display of Windows through user32 and gdi32 by syscall: no cgo. The process asks to be aware of the scale of each
// monitor, so sizes, the capture and SetCursorPos all speak physical pixels and 150 % lands where 100 % does.
//
// ref: references/hermes-agent/website/docs/user-guide/features/computer-use.md@e96221fa:L27-L31 — Windows input by
// SendInput; the capture here is GDI BitBlt of the primary screen (no UIAutomation tree)

var (
	user32 = syscall.NewLazyDLL("user32.dll")
	gdi32  = syscall.NewLazyDLL("gdi32.dll")

	pSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	pSetProcessDPIAware            = user32.NewProc("SetProcessDPIAware")
	pGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	pGetDC                         = user32.NewProc("GetDC")
	pReleaseDC                     = user32.NewProc("ReleaseDC")
	pSetCursorPos                  = user32.NewProc("SetCursorPos")
	pSendInput                     = user32.NewProc("SendInput")

	pCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	pCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	pSelectObject           = gdi32.NewProc("SelectObject")
	pBitBlt                 = gdi32.NewProc("BitBlt")
	pGetDIBits              = gdi32.NewProc("GetDIBits")
	pDeleteObject           = gdi32.NewProc("DeleteObject")
	pDeleteDC               = gdi32.NewProc("DeleteDC")
)

const (
	srcCopy     = 0x00CC0020
	captureBlt  = 0x40000000
	dibRGB      = 0
	inputMouse  = 0
	inputKey    = 1
	keyUp       = 0x0002
	keyUnicode  = 0x0004
	keyExtended = 0x0001
	wheel       = 0x0800
	hwheel      = 0x1000
)

type mouseInput struct {
	dx, dy    int32
	mouseData uint32
	flags     uint32
	time      uint32
	extra     uintptr
}

type keybdInput struct {
	vk, scan uint16
	flags    uint32
	time     uint32
	extra    uintptr
}

// input is INPUT: the union is as big as MOUSEINPUT, the largest member; a key event is written over it.
type input struct {
	typ uint32
	mi  mouseInput
}

type bitmapInfoHeader struct {
	size          uint32
	width, height int32
	planes, bits  uint16
	compression   uint32
	sizeImage     uint32
	xppm, yppm    int32
	clrUsed       uint32
	clrImportant  uint32
}

type windows struct{}

// Open returns the display of this machine.
func Open() (Display, error) {
	if pSetProcessDpiAwarenessContext.Find() == nil {
		// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2
		pSetProcessDpiAwarenessContext.Call(^uintptr(3))
	} else if pSetProcessDPIAware.Find() == nil {
		pSetProcessDPIAware.Call()
	}
	return windows{}, nil
}

func (windows) Size() (int, int) {
	w, _, _ := pGetSystemMetrics.Call(0)
	h, _, _ := pGetSystemMetrics.Call(1)
	return int(w), int(h)
}

func (windows) Capture(r image.Rectangle) (*image.RGBA, error) {
	w, h := r.Dx(), r.Dy()
	screen, _, _ := pGetDC.Call(0)
	if screen == 0 {
		return nil, errors.New("no screen device context")
	}
	defer pReleaseDC.Call(0, screen)
	mem, _, _ := pCreateCompatibleDC.Call(screen)
	if mem == 0 {
		return nil, errors.New("no memory device context")
	}
	defer pDeleteDC.Call(mem)
	bmp, _, _ := pCreateCompatibleBitmap.Call(screen, uintptr(w), uintptr(h))
	if bmp == 0 {
		return nil, errors.New("no bitmap")
	}
	defer pDeleteObject.Call(bmp)
	old, _, _ := pSelectObject.Call(mem, bmp)
	ok, _, err := pBitBlt.Call(mem, 0, 0, uintptr(w), uintptr(h), screen, uintptr(r.Min.X), uintptr(r.Min.Y), srcCopy|captureBlt)
	// GetDIBits must not read a bitmap still selected into a device context: done so, it failed now and then
	pSelectObject.Call(mem, old)
	if ok == 0 {
		return nil, fmt.Errorf("the screen was not copied (is the screen locked or the remote desktop window minimized?): %v", err)
	}
	hdr := bitmapInfoHeader{width: int32(w), height: -int32(h), planes: 1, bits: 32, compression: dibRGB}
	hdr.size = uint32(unsafe.Sizeof(hdr))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if n, _, _ := pGetDIBits.Call(screen, bmp, 0, uintptr(h), uintptr(unsafe.Pointer(&img.Pix[0])), uintptr(unsafe.Pointer(&hdr)), dibRGB); n == 0 {
		return nil, errors.New("the pixels were not read (is the screen locked or the remote desktop window minimized?)")
	}
	for i := 0; i < len(img.Pix); i += 4 { // BGRA → RGBA
		img.Pix[i], img.Pix[i+2], img.Pix[i+3] = img.Pix[i+2], img.Pix[i], 255
	}
	return img, nil
}

func (windows) Move(x, y int) error {
	if ok, _, err := pSetCursorPos.Call(uintptr(x), uintptr(y)); ok == 0 {
		return fmt.Errorf("the pointer did not move: %v", err)
	}
	return nil
}

func send(in []input) error {
	if len(in) == 0 {
		return nil
	}
	n, _, err := pSendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
	if int(n) != len(in) {
		return fmt.Errorf("the input was blocked: %v", err)
	}
	return nil
}

func mouse(flags uint32, data int32) input {
	return input{typ: inputMouse, mi: mouseInput{flags: flags, mouseData: uint32(data)}}
}

func key(vk, scan uint16, flags uint32) input {
	in := input{typ: inputKey}
	*(*keybdInput)(unsafe.Pointer(&in.mi)) = keybdInput{vk: vk, scan: scan, flags: flags}
	return in
}

func (windows) Button(b string, down bool) error {
	flags := map[string][2]uint32{"left": {0x0002, 0x0004}, "right": {0x0008, 0x0010}, "middle": {0x0020, 0x0040}}[b]
	if flags[0] == 0 {
		return fmt.Errorf("unknown button %q", b)
	}
	f := flags[1]
	if down {
		f = flags[0]
	}
	return send([]input{mouse(f, 0)})
}

// Scroll: dy > 0 scrolls down, dx > 0 to the right, in notches.
func (windows) Scroll(dx, dy int) error {
	var in []input
	if dy != 0 {
		in = append(in, mouse(wheel, int32(-dy*120)))
	}
	if dx != 0 {
		in = append(in, mouse(hwheel, int32(dx*120)))
	}
	return send(in)
}

// Type sends the text as Unicode key events: any language, whatever the layout.
func (windows) Type(text string) error {
	var in []input
	for _, r := range text {
		if r == '\n' {
			in = append(in, key(0x0D, 0, 0), key(0x0D, 0, keyUp))
			continue
		}
		for _, u := range utf16.Encode([]rune{r}) {
			in = append(in, key(0, u, keyUnicode), key(0, u, keyUnicode|keyUp))
		}
	}
	return send(in)
}

var vkNames = map[string]uint16{
	"enter": 0x0D, "tab": 0x09, "escape": 0x1B, "backspace": 0x08, "delete": 0x2E, "insert": 0x2D, "home": 0x24,
	"end": 0x23, "pageup": 0x21, "pagedown": 0x22, "left": 0x25, "up": 0x26, "right": 0x27, "down": 0x28,
	"space": 0x20, "ctrl": 0x11, "shift": 0x10, "option": 0x12, "win": 0x5B, "cmd": 0x5B, "capslock": 0x14,
	"printscreen": 0x2C,
}

var extended = map[uint16]bool{0x2E: true, 0x2D: true, 0x24: true, 0x23: true, 0x21: true, 0x22: true, 0x25: true, 0x26: true, 0x27: true, 0x28: true, 0x5B: true}

func vk(name string) (uint16, error) {
	if v, ok := vkNames[name]; ok {
		return v, nil
	}
	if len(name) == 1 && (name[0] >= 'a' && name[0] <= 'z' || name[0] >= '0' && name[0] <= '9') {
		return uint16(strings_upper(name[0])), nil
	}
	var n int
	if _, err := fmt.Sscanf(name, "f%d", &n); err == nil && n >= 1 && n <= 24 {
		return uint16(0x70 + n - 1), nil
	}
	return 0, fmt.Errorf("unknown key %q", name)
}

func strings_upper(c byte) byte {
	if c >= 'a' && c <= 'z' {
		return c - 32
	}
	return c
}

// Keys presses the keys in order and releases them in reverse: ctrl+shift+t.
func (windows) Keys(keys []string) error {
	codes := make([]uint16, 0, len(keys))
	for _, k := range keys {
		v, err := vk(k)
		if err != nil {
			return err
		}
		codes = append(codes, v)
	}
	var in []input
	for _, c := range codes {
		in = append(in, key(c, 0, flagsOf(c)))
	}
	for i := len(codes) - 1; i >= 0; i-- {
		in = append(in, key(codes[i], 0, flagsOf(codes[i])|keyUp))
	}
	return send(in)
}

func flagsOf(c uint16) uint32 {
	if extended[c] {
		return keyExtended
	}
	return 0
}

func (windows) Close() {}
