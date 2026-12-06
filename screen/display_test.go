package screen

import (
	"image"
	"strings"
	"testing"
)

// The display of this system: a small region is captured in memory; skipped where there is no display.
func TestTheDisplayCapturesARegion(t *testing.T) {
	d, err := Open()
	if err != nil {
		t.Skip(err)
	}
	defer d.Close()
	w, h := d.Size()
	if w < 16 || h < 16 {
		t.Skipf("a screen of %dx%d", w, h)
	}
	img, err := d.Capture(image.Rect(0, 0, 16, 16))
	if err != nil && strings.Contains(err.Error(), "Access is denied") {
		t.Skip("the session is locked: Windows shows the secure desktop, which no program may copy")
	}
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != 16 || img.Bounds().Dy() != 16 {
		t.Fatalf("got %v", img.Bounds())
	}
}
