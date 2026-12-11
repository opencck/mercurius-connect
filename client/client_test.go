package client

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/opencck/mercurius-connect/device"
	"github.com/opencck/mercurius-connect/protocol"
)

func TestBackoff(t *testing.T) {
	zero := func() float64 { return 0 }
	one := func() float64 { return 1 }
	cases := []struct {
		attempt int
		rnd     func() float64
		want    time.Duration
	}{
		{0, zero, time.Second},
		{1, zero, 2 * time.Second},
		{8, zero, 256 * time.Second},
		{20, zero, 300 * time.Second},
		{0, one, 1200 * time.Millisecond},
		{20, one, 360 * time.Second},
	}
	for _, c := range cases {
		if got := Backoff(c.attempt, c.rnd); got != c.want {
			t.Errorf("Backoff(%d) = %v, want %v", c.attempt, got, c.want)
		}
	}
}

func TestEndpoint(t *testing.T) {
	cases := map[string]string{
		"https://agent.example":       "wss://agent.example/connect/ws",
		"https://agent.example/":      "wss://agent.example/connect/ws",
		"http://127.0.0.1:8080/base/": "ws://127.0.0.1:8080/base/connect/ws",
	}
	for in, want := range cases {
		got, err := Endpoint(in)
		if err != nil || got != want {
			t.Errorf("Endpoint(%q) = %q %v, want %q", in, got, err, want)
		}
	}
	if _, err := Endpoint("ftp://x"); err == nil {
		t.Error("ftp accepted")
	}
}

// testServer is the server side of the protocol, enough to prove the client: handshake, then a ping request.
type testServer struct {
	key         *device.Key
	noSubproto  bool
	deny        string
	dropAfter   bool
	connections atomic.Int32
	pings       atomic.Int32
	enrolls     chan string
	closes      chan websocket.StatusCode
}

func (s *testServer) handler(t *testing.T, audience *string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		opts := &websocket.AcceptOptions{}
		if !s.noSubproto {
			opts.Subprotocols = []string{device.Subprotocol}
		}
		c, err := websocket.Accept(w, r, opts)
		if err != nil {
			return
		}
		s.connections.Add(1)
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		_, raw, err := c.Read(ctx)
		if err != nil {
			return
		}
		var h device.Hello
		_ = json.Unmarshal(raw, &h)
		if s.enrolls != nil {
			s.enrolls <- h.Enroll
		}
		if s.deny != "" {
			b, _ := json.Marshal(device.Denied{Type: "denied", Code: s.deny, Message: "no"})
			_ = c.Write(ctx, websocket.MessageText, b)
			_ = c.Close(protocol.CloseDenied, s.deny)
			return
		}
		clientFP, _ := device.FingerprintOf(h.Key)
		nonce := base64.StdEncoding.EncodeToString(make([]byte, 32))
		sig, _ := s.key.Sign(device.ServerData(*audience, h.Nonce, nonce, clientFP))
		b, _ := json.Marshal(device.Challenge{Type: "challenge", Protocol: 1, Key: s.key.PublicPEM(), Nonce: nonce, Signature: sig, Policy: protocol.DefaultPolicy()})
		_ = c.Write(ctx, websocket.MessageText, b)
		_, raw, err = c.Read(ctx)
		if err != nil {
			return
		}
		var a device.Auth
		_ = json.Unmarshal(raw, &a)
		if !device.Verify(h.Key, device.ClientData(*audience, nonce, h.Nonce, s.key.Fingerprint()), a.Signature) {
			t.Error("client signature does not verify")
			return
		}
		b, _ = json.Marshal(device.Ready{Type: "ready", Device: "d1", Name: "test"})
		_ = c.Write(ctx, websocket.MessageText, b)
		sess := protocol.NewSession(WrapConn(c), protocol.DefaultPolicy(), func(context.Context, *protocol.Session, string, json.RawMessage) (any, error) {
			return nil, protocol.ErrMethodNotFound
		})
		go func() {
			err := sess.Run(context.Background())
			if s.closes != nil {
				s.closes <- websocket.CloseStatus(err)
			}
		}()
		var res map[string]bool
		if err := sess.Request(ctx, "ping", nil, &res); err == nil && res["pong"] {
			s.pings.Add(1)
		}
		if s.dropAfter {
			sess.Close()
			return
		}
		<-sess.Done()
	}
}

func startServer(t *testing.T, s *testServer) string {
	t.Helper()
	var audience string
	srv := httptest.NewServer(s.handler(t, &audience))
	t.Cleanup(srv.Close)
	audience = device.Audience(srv.URL)
	return srv.URL
}

func testConfig(t *testing.T, url string, instanceKey *device.Key) Config {
	k, _ := device.GenerateKey()
	return Config{Server: url, InstanceKey: instanceKey.Fingerprint(), Key: k,
		Hello: device.Hello{Role: "machine", Client: "mercurius-connect/test"}}
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestRunAgainstTestServer(t *testing.T) {
	instanceKey, _ := device.GenerateKey()

	t.Run("connects, answers ping, comes back after a drop, sends the code once", func(t *testing.T) {
		s := &testServer{key: instanceKey, dropAfter: true, enrolls: make(chan string, 8)}
		url := startServer(t, s)
		cfg := testConfig(t, url, instanceKey)
		cfg.Hello.Enroll = "CODE"
		cfg.backoff = func(int) time.Duration { return 10 * time.Millisecond }
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- Run(ctx, cfg, Handler(nil), quiet()) }()
		deadline := time.Now().Add(5 * time.Second)
		for s.connections.Load() < 2 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Run: %v", err)
		}
		if s.connections.Load() < 2 || s.pings.Load() < 1 {
			t.Fatalf("connections %d, pings %d", s.connections.Load(), s.pings.Load())
		}
		if first := <-s.enrolls; first != "CODE" {
			t.Fatalf("first hello enroll %q", first)
		}
		if second := <-s.enrolls; second != "" {
			t.Fatalf("the spent code was sent again: %q", second)
		}
	})

	t.Run("denied stops without retries", func(t *testing.T) {
		s := &testServer{key: instanceKey, deny: "revoked"}
		url := startServer(t, s)
		cfg := testConfig(t, url, instanceKey)
		cfg.backoff = func(int) time.Duration { return 10 * time.Millisecond }
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := Run(ctx, cfg, Handler(nil), quiet())
		var d *device.Denied
		if !errors.As(err, &d) || d.Code != "revoked" {
			t.Fatalf("want denied, got %v", err)
		}
		if s.connections.Load() != 1 {
			t.Fatalf("%d attempts after a denial", s.connections.Load())
		}
	})

	t.Run("server without the subprotocol", func(t *testing.T) {
		s := &testServer{key: instanceKey, noSubproto: true}
		url := startServer(t, s)
		cfg := testConfig(t, url, instanceKey)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := Run(ctx, cfg, Handler(nil), quiet()); !errors.Is(err, device.ErrVersion) {
			t.Fatalf("want ErrVersion, got %v", err)
		}
	})

	t.Run("foreign server key", func(t *testing.T) {
		other, _ := device.GenerateKey()
		s := &testServer{key: other}
		url := startServer(t, s)
		cfg := testConfig(t, url, instanceKey)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := Run(ctx, cfg, Handler(nil), quiet()); !errors.Is(err, device.ErrInstanceKey) {
			t.Fatalf("want ErrInstanceKey, got %v", err)
		}
	})
}

func TestRunTellsItsStatesAndClosesNormally(t *testing.T) {
	instanceKey, _ := device.GenerateKey()

	t.Run("connecting, online, then a stop closes with 1000", func(t *testing.T) {
		s := &testServer{key: instanceKey, closes: make(chan websocket.StatusCode, 1)}
		url := startServer(t, s)
		cfg := testConfig(t, url, instanceKey)
		var mu sync.Mutex
		var states []string
		online := make(chan struct{})
		cfg.OnState = func(state, detail string) {
			mu.Lock()
			defer mu.Unlock()
			states = append(states, state)
			if state == "online" {
				close(online)
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- Run(ctx, cfg, Handler(nil), quiet()) }()
		select {
		case <-online:
		case <-time.After(5 * time.Second):
			t.Fatal("not online")
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Run: %v", err)
		}
		select {
		case code := <-s.closes:
			if code != websocket.StatusNormalClosure {
				t.Fatalf("closed with %d", code)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the server saw no close")
		}
		mu.Lock()
		defer mu.Unlock()
		if len(states) != 2 || states[0] != "connecting" || states[1] != "online" {
			t.Fatalf("states %v", states)
		}
	})

	t.Run("a denial is refused with its code", func(t *testing.T) {
		s := &testServer{key: instanceKey, deny: "revoked"}
		url := startServer(t, s)
		cfg := testConfig(t, url, instanceKey)
		var last, detail string
		cfg.OnState = func(st, d string) { last, detail = st, d }
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := Run(ctx, cfg, Handler(nil), quiet()); err == nil {
			t.Fatal("no error")
		}
		if last != "refused" || detail != "revoked" {
			t.Fatalf("%s %s", last, detail)
		}
	})
}

func TestConfirm(t *testing.T) {
	var out strings.Builder
	if !Confirm(strings.NewReader("y\n"), &out, "https://agent.example", "SHA256:ab", []string{"exec"}) {
		t.Fatal("yes refused")
	}
	if !strings.Contains(out.String(), "https://agent.example") || !strings.Contains(out.String(), "SHA256:ab") {
		t.Fatalf("prompt does not show the server: %q", out.String())
	}
	for _, answer := range []string{"\n", "n\n", "yes please\n", ""} {
		if Confirm(strings.NewReader(answer), io.Discard, "https://a", "SHA256:ab", nil) {
			t.Fatalf("%q confirmed", answer)
		}
	}
}
