package client

import (
	"context"
	"net"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/device"
)

// freezer is a TCP relay whose connections can be frozen: they stay open and carry nothing, as a dead path does.
type freezer struct {
	ln     net.Listener
	mu     sync.Mutex
	frozen []*atomic.Bool
}

func (f *freezer) freezeAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range f.frozen {
		b.Store(true)
	}
}

func startFreezer(t *testing.T, target string) *freezer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &freezer{ln: ln}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			a, err := ln.Accept()
			if err != nil {
				return
			}
			b, err := net.Dial("tcp", target)
			if err != nil {
				_ = a.Close()
				return
			}
			dead := &atomic.Bool{}
			f.mu.Lock()
			f.frozen = append(f.frozen, dead)
			f.mu.Unlock()
			relay := func(to, from net.Conn) {
				buf := make([]byte, 32<<10)
				for {
					n, err := from.Read(buf)
					if err != nil {
						_ = to.Close()
						return
					}
					if !dead.Load() {
						_, _ = to.Write(buf[:n])
					}
				}
			}
			go relay(a, b)
			go relay(b, a)
		}
	}()
	return f
}

// While a command runs a frozen link is noticed in seconds, dropped without waiting for a goodbye, and made anew.
func TestAFrozenLinkIsMadeAnewQuicklyWhileBusy(t *testing.T) {
	instanceKey, _ := device.GenerateKey()
	s := &testServer{key: instanceKey}
	var audience string
	srv := httptest.NewServer(s.handler(t, &audience))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	f := startFreezer(t, u.Host)
	address := "http://" + f.ln.Addr().String()
	audience = device.Audience(address)
	cfg := testConfig(t, address, instanceKey)
	cfg.backoff = func(int) time.Duration { return 10 * time.Millisecond }
	cfg.Busy = func() bool { return true }
	cfg.quickPing, cfg.quickPong = 50*time.Millisecond, 200*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, Handler(nil), quiet()) }()
	wait := func(n int32) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for s.pings.Load() < n && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if s.pings.Load() < n {
			t.Fatalf("%d sessions of %d", s.pings.Load(), n)
		}
	}
	wait(1)
	f.freezeAll()
	wait(2)
	cancel()
	<-done
}

// After a loss the pause does not grow to minutes: the agent waits for this machine.
func TestThePauseAfterALossIsShort(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		lost time.Time
		wait time.Duration
		want time.Duration
	}{
		{now.Add(-time.Minute), 200 * time.Second, soonPause},
		{now.Add(-time.Minute), time.Second, time.Second},
		{now.Add(-time.Hour), 200 * time.Second, 200 * time.Second},
		{time.Time{}, 200 * time.Second, 200 * time.Second},
	} {
		if got := afterLoss(c.wait, c.lost, now); got != c.want {
			t.Errorf("%v %v: %v", c.lost, c.wait, got)
		}
	}
}

// Right after a loss "already connected" is our own link the server has not let go yet; without one it is another client.
func TestAlreadyConnectedAfterALossIsNotFinal(t *testing.T) {
	now := time.Now()
	linked, revoked := &device.Denied{Code: "linked"}, &device.Denied{Code: "revoked"}
	if !stale(linked, now.Add(-time.Minute), now) {
		t.Error("our own lost link ends the client")
	}
	if stale(linked, time.Time{}, now) || stale(linked, now.Add(-shakyFor-time.Second), now) {
		t.Error("another client with this key is retried")
	}
	if stale(revoked, now.Add(-time.Minute), now) {
		t.Error("a refusal of the agent is retried")
	}
}
