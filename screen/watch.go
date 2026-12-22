package screen

import (
	"bytes"
	"image"
	"image/jpeg"
)

// Monitor is one screen of this machine, in the coordinates of the whole desktop.
type Monitor struct {
	Rect    image.Rectangle
	Primary bool
}

// Monitors are the screens of a display, the primary one first; a display that does not tell them has one.
//
// spec: brief/connections.md#живой-экран-и-звук
func Monitors(d Display) []Monitor {
	if m, ok := d.(interface{ Monitors() []Monitor }); ok {
		if list := m.Monitors(); len(list) > 0 {
			for i, x := range list {
				if x.Primary && i > 0 {
					list[0], list[i] = list[i], list[0]
				}
			}
			return list
		}
	}
	w, h := d.Size()
	return []Monitor{{Rect: image.Rect(0, 0, w, h), Primary: true}}
}

// on is a display narrowed to one of its monitors: its size, its corner at 0,0.
type on struct {
	Display
	rect image.Rectangle
}

func (o on) Size() (int, int) { return o.rect.Dx(), o.rect.Dy() }
func (o on) Capture(r image.Rectangle) (*image.RGBA, error) {
	return o.Display.Capture(r.Add(o.rect.Min))
}
func (o on) Move(x, y int) error { return o.Display.Move(x+o.rect.Min.X, y+o.rect.Min.Y) }

// On is the display of the monitor n, counted from 1 as Monitors lists them; 0 — the display as it is.
func On(d Display, n int) (Display, bool) {
	if n == 0 {
		return d, true
	}
	list := Monitors(d)
	if n < 0 || n > len(list) {
		return nil, false
	}
	return on{d, list[n-1].Rect}, true
}

// jpegQuality keeps text readable at a fifth of the size of a PNG.
const jpegQuality = 60

// Frames makes the pictures of a live view: a frame that shows nothing new is left out.
type Frames struct {
	Display Display
	MaxSide int
	last    []byte
}

// Frame is one picture of a live view.
type Frame struct {
	JPEG          []byte
	Width, Height int
}

// Next takes the next picture; ok is false when nothing on the screen changed since the last one.
func (f *Frames) Next() (Frame, bool, error) {
	w, h := f.Display.Size()
	img, err := f.Display.Capture(image.Rect(0, 0, w, h))
	if err != nil {
		return Frame{}, false, err
	}
	if f.last != nil && bytes.Equal(f.last, img.Pix) {
		return Frame{}, false, nil
	}
	f.last = img.Pix
	fw, fh := fit(w, h, f.MaxSide)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, scale(img, fw, fh), &jpeg.Options{Quality: jpegQuality}); err != nil {
		return Frame{}, false, err
	}
	return Frame{JPEG: buf.Bytes(), Width: fw, Height: fh}, true, nil
}
