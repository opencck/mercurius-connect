package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/opencck/mercurius-connect/client"
)

// linkLogMax is the size link.log is turned over at: one older file stays next to it.
const linkLogMax = 1 << 20

// linkLog is the journal of the link on this machine: why it was lost, when it came back, late answers and sleep. The
// errors are there as they are, with addresses; to the person and to the agent goes one word.
//
// spec: brief/connections.md#причина-потери-связи
// ref: references/chisel/client/client_connect.go@5ee6c74:L20-L75 (connectionLoop) — the number of the attempt is told;
//
//	there every attempt is a line, here the first failed one of a row
type linkLog struct {
	path string
	max  int64
	mu   sync.Mutex
}

func (l *linkLog) write(e client.LinkEvent) {
	line := ""
	switch e.Kind {
	case "lost":
		line = fmt.Sprintf("lost: %s after %s%s: %s", e.Reason, e.Age.Round(time.Second), watched(e.Close), e.Detail)
	case "back":
		line = fmt.Sprintf("back after %s, attempt %d", e.Gap.Round(time.Second), e.Attempt)
	case "attempt":
		if e.Attempt > 1 {
			return
		}
		line = fmt.Sprintf("attempt failed: %s: %s", e.Reason, e.Detail)
	case "sleep":
		line = fmt.Sprintf("the clock jumped by %s: the machine slept", e.Gap.Round(time.Second))
	case "slow":
		line = fmt.Sprintf("a late answer to a ping: %s%s", e.Pong.Round(time.Millisecond), watched(e.Close))
	default:
		return
	}
	line = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, line)
	l.mu.Lock()
	defer l.mu.Unlock()
	if st, err := os.Stat(l.path); err == nil && st.Size()+int64(len(line)) > l.max {
		_ = os.Remove(l.path + ".1")
		_ = os.Rename(l.path, l.path+".1")
	}
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return // the journal is a help, the link goes on without it
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "%s %s\n", time.Now().UTC().Format(time.RFC3339), line)
}

func watched(closely bool) string {
	if closely {
		return " (watched closely)"
	}
	return ""
}
