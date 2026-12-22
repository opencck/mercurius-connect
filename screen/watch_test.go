package screen

import (
	"os"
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
	}
}
