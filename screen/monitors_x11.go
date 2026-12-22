//go:build linux

package screen

import (
	"image"

	"github.com/jezek/xgb/xinerama"
)

// Monitors are the screens of the X server; without the Xinerama extension there is one, the whole desktop.
func (d *x11) Monitors() []Monitor {
	if xinerama.Init(d.c) != nil {
		return nil
	}
	reply, err := xinerama.QueryScreens(d.c).Reply()
	if err != nil {
		return nil
	}
	var out []Monitor
	for i, s := range reply.ScreenInfo {
		x, y := int(s.XOrg), int(s.YOrg)
		out = append(out, Monitor{Rect: image.Rect(x, y, x+int(s.Width), y+int(s.Height)), Primary: i == 0})
	}
	return out
}
