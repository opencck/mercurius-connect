package audio

import (
	"context"
	"os"
	"testing"
	"time"
)

// The real devices of this machine: only when asked, nothing is kept, only the level is printed.
func TestRealLiveSound(t *testing.T) {
	if os.Getenv("MERCURIUS_REAL_AUDIO") == "" {
		t.Skip("set MERCURIUS_REAL_AUDIO to listen to this machine")
	}
	l := OpenLive()
	for _, s := range l.Sources() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		var pcm []byte
		err := l.Listen(ctx, s, func(b []byte) { pcm = append(pcm, b...) })
		cancel()
		peak, rms := Level(pcm)
		t.Logf("%s: %d bytes, peak %.0f, rms %.0f, err %v", s, len(pcm), peak, rms, err)
		if err != nil || len(pcm) < 2*BytesPerSecond {
			t.Errorf("%s gave too little", s)
		}
	}
}

func TestSilenceComesWhileNothingPlays(t *testing.T) {
	l := Live{Taps: map[string]Tap{System: func(ctx context.Context, _ func([]byte)) error { <-ctx.Done(); return nil }}}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	n := 0
	if err := l.Listen(ctx, System, func(b []byte) { n += len(b) }); err != nil {
		t.Fatal(err)
	}
	if n == 0 || n > BytesPerSecond {
		t.Fatalf("%d bytes", n)
	}
	if err := l.Listen(ctx, Mic, nil); err != ErrNoSource {
		t.Fatalf("got %v", err)
	}
}
