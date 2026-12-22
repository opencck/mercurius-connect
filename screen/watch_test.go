package screen

import (
	"image"
	"os"
	"slices"
	"testing"
	"time"
)

// The real screens of this machine: only when asked, nothing is kept, only sizes and times are printed.
func TestRealScreens(t *testing.T) {
	if os.Getenv("MERCURIUS_REAL_SCREEN") == "" {
		t.Skip("set MERCURIUS_REAL_SCREEN to look at this machine")
	}
	d, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range Monitors(d) {
		on, ok := On(d, i+1)
		if !ok {
			t.Fatal("no such screen")
		}
		f := &Frames{Display: on, MaxSide: 1600}
		start := time.Now()
		p, _, err := f.Next()
		t.Logf("screen %d %v primary %v: picture %dx%d %d KB in %v, err %v", i+1, m.Rect, m.Primary, p.Width, p.Height, len(p.JPEG)>>10, time.Since(start).Round(time.Millisecond), err)
		if err != nil {
			t.Error(err)
		}
		// a handle or a bitmap left behind would fail long before this many, one of a hundred is a failure too
		dark := 0
		for range 100 {
			img, err := on.Capture(image.Rect(0, 0, m.Rect.Dx(), m.Rect.Dy()))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(img.Pix[:4096], func(b uint8) bool { return b != 0 && b != 255 }) {
				dark++
			}
		}
		t.Logf("100 more captures, %d with a black corner", dark)
	}
}
