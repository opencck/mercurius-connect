// Package client keeps a device connected to its Mercurius server: dial out, prove the keys, serve the server's
// requests, and come back after every drop.
//
// spec: brief/connections.md#связь-и-разрывы
package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/opencck/mercurius-connect/device"
	"github.com/opencck/mercurius-connect/protocol"
)

// stepTimeout bounds the dial and the whole handshake.
//
// ref: references/chisel/client/client_connect.go@5ee6c74:L90 — 45 s for the WebSocket handshake; ours also
// covers the key handshake, which is one exchange
const stepTimeout = 30 * time.Second

// stableAfter: a connection that lived longer than this resets the pause before the next attempt.
//
// ref: references/chisel/client/client_connect.go@5ee6c74:L142 — the same 5 s
const stableAfter = 5 * time.Second

// Config is what the client needs to connect.
type Config struct {
	// Server is the address of the agent, e.g. https://agent.example.
	Server string
	// InstanceKey is the fingerprint of the instance key from the connect command.
	InstanceKey string
	Key         *device.Key
	// Hello describes the device; Enroll is sent only until the first successful handshake.
	Hello device.Hello
	// Proxy for the outbound connection; empty — HTTPS_PROXY and the like from the environment.
	Proxy string
	// OnReady is told about each successful handshake.
	OnReady func(device.Ready)
	// OnSession runs beside each session after ready, until the session ends; nil — nothing runs.
	OnSession func(ctx context.Context, s *protocol.Session)
	// OnState is told how the link goes: connecting, online, pending, offline (detail — why), refused (detail — the
	// code of the server's denial or the reason); nil — nobody listens.
	OnState func(state, detail string)

	backoff func(attempt int) time.Duration
}

// Backoff is the pause before attempt n: 1 s doubling to 5 minutes, plus up to 20 % at random so clients do not
// all come back at once after a server restart.
//
// ref: references/chisel/client/client.go@5ee6c74:L107-L113 — 1 s to 5 min; chisel has no jitter
func Backoff(attempt int, rnd func() float64) time.Duration {
	base := math.Min(math.Pow(2, float64(attempt)), 300)
	return time.Duration(base * (1 + 0.2*rnd()) * float64(time.Second))
}

// Endpoint turns the agent's address into the address of its device endpoint.
func Endpoint(server string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(server))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("server address %q is not a URL", server)
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "wss":
		u.Scheme = "wss"
	case "http", "ws":
		u.Scheme = "ws"
	default:
		return "", fmt.Errorf("server address %q: only https or http", server)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/connect/ws"
	u.RawQuery, u.Fragment = "", ""
	return u.String(), nil
}

// Handler is the closed list of methods this client serves (Б8). Anything else is "method not found"; exec is there
// only when the client runs commands (ex not nil).
func Handler(ex *Exec) protocol.Handler {
	return func(ctx context.Context, s *protocol.Session, method string, params json.RawMessage) (any, error) {
		switch method {
		case "ping":
			return map[string]bool{"pong": true}, nil
		case "exec":
			if ex != nil {
				return ex.run(ctx, params)
			}
		case "file.list":
			if ex != nil {
				return ex.fileList(params)
			}
		case "file.read":
			if ex != nil {
				return ex.fileRead(ctx, s, params)
			}
		case "file.write":
			if ex != nil {
				return ex.fileWrite(ctx, s, params)
			}
		case "net.dial":
			if ex != nil {
				return ex.netDial(ctx, s, params)
			}
		case "screen.shot":
			if ex != nil {
				return ex.screenShot(ctx, s, params)
			}
		case "screen.act":
			if ex != nil {
				return ex.screenAct(params)
			}
		case "audio.record":
			if ex != nil {
				return ex.audioRecord(ctx, s, params)
			}
		case "watch.displays":
			if ex != nil {
				return ex.watchDisplays(params)
			}
		case "watch.screen":
			if ex != nil {
				return ex.watchScreen(ctx, s, params)
			}
		case "watch.audio":
			if ex != nil {
				return ex.watchAudio(ctx, s, params)
			}
		case "skills.list":
			if ex != nil {
				return ex.skillsList(ctx, params)
			}
		case "settings.read":
			if ex != nil {
				return ex.settingsRead(params)
			}
		case "mcp.list":
			if ex != nil {
				return ex.mcpList(params)
			}
		case "mcp.open":
			if ex != nil {
				return ex.mcpOpen(ctx, s, params)
			}
		case "mcp.request":
			if ex != nil {
				return ex.mcpRequest(ctx, s, params)
			}
		}
		return nil, protocol.ErrMethodNotFound
	}
}

// final errors end Run: retrying cannot fix them, and a person has to look.
func final(err error) bool {
	var d *device.Denied
	return errors.As(err, &d) || errors.Is(err, device.ErrVersion) || errors.Is(err, device.ErrInstanceKey) ||
		errors.Is(err, device.ErrServerSignature)
}

// Run keeps the device connected until ctx ends (nil) or the server refuses it for good (the error).
func Run(ctx context.Context, cfg Config, h protocol.Handler, log *slog.Logger) error {
	endpoint, err := Endpoint(cfg.Server)
	if err != nil {
		return err
	}
	pause := cfg.backoff
	if pause == nil {
		pause = func(n int) time.Duration { return Backoff(n, rand.Float64) }
	}
	state := cfg.OnState
	if state == nil {
		state = func(string, string) {}
	}
	attempt := 0
	for {
		start := time.Now()
		state("connecting", "")
		err := once(ctx, cfg, endpoint, h, log, func(r device.Ready) {
			cfg.Hello.Enroll = ""
			if r.Status == "pending" {
				state("pending", "")
			} else {
				state("online", "")
			}
		})
		if ctx.Err() != nil {
			return nil
		}
		if final(err) {
			var d *device.Denied
			if errors.As(err, &d) {
				state("refused", d.Code)
			} else {
				state("refused", err.Error())
			}
			return err
		}
		detail := "the connection ended"
		if err != nil {
			detail = err.Error()
		}
		state("offline", detail)
		if time.Since(start) > stableAfter {
			attempt = 0
		}
		wait := pause(attempt)
		attempt++
		log.Warn("connection lost", "error", err, "retry_in", wait.Round(time.Second))
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return nil
		}
	}
}

// HTTPClient is the client of the connection, also for downloading an update through the same proxy.
func HTTPClient(proxy string) (*http.Client, error) { return httpClient(proxy) }

func httpClient(proxy string) (*http.Client, error) {
	t := http.DefaultTransport.(*http.Transport).Clone()
	if proxy != "" {
		u, err := url.Parse(proxy)
		if err != nil {
			return nil, fmt.Errorf("proxy: %w", err)
		}
		t.Proxy = http.ProxyURL(u)
	}
	return &http.Client{Transport: t}, nil
}

func once(ctx context.Context, cfg Config, endpoint string, h protocol.Handler, log *slog.Logger, spent func(device.Ready)) error {
	hc, err := httpClient(cfg.Proxy)
	if err != nil {
		return err
	}
	dialCtx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	c, _, err := websocket.Dial(dialCtx, endpoint, &websocket.DialOptions{HTTPClient: hc, Subprotocols: []string{device.Subprotocol}})
	if err != nil {
		return err
	}
	defer c.CloseNow()
	if c.Subprotocol() != device.Subprotocol {
		_ = c.Close(protocol.CloseVersion, "subprotocol")
		return device.ErrVersion
	}
	c.SetReadLimit(device.MaxHandshakeMessage)
	conn := WrapConn(c)
	ready, pol, err := device.ClientHandshake(dialCtx, conn.(device.TextConn), cfg.Key, cfg.Hello, device.Audience(cfg.Server), cfg.InstanceKey)
	if err != nil {
		var d *device.Denied
		if errors.As(err, &d) {
			_ = c.Close(protocol.CloseDenied, d.Code)
		}
		return err
	}
	spent(ready)
	if cfg.OnReady != nil {
		cfg.OnReady(ready)
	}
	log.Info("connected", "server", cfg.Server, "device", ready.Device, "name", ready.Name)
	c.SetReadLimit(int64(max(protocol.MaxText, protocol.HeaderSize+pol.Frame)))
	sess := protocol.NewSession(conn, pol, h)
	go keepAlive(ctx, c, sess, pol, log)
	if cfg.OnSession != nil {
		sctx, stop := context.WithCancel(ctx)
		defer stop()
		go func() {
			select {
			case <-sess.Done():
				stop()
			case <-sctx.Done():
			}
		}()
		go cfg.OnSession(sctx, sess)
	}
	return sess.Run(ctx)
}

// keepAlive pings the server; no answer in time means a dead connection (a laptop woke up, a NAT forgot us).
//
// ref: references/chisel/share/tunnel/tunnel.go@5ee6c74:L189-L234 (keepAliveLoop) — a ping with a deadline
func keepAlive(ctx context.Context, c *websocket.Conn, sess *protocol.Session, pol protocol.Policy, log *slog.Logger) {
	t := time.NewTicker(time.Duration(pol.Ping) * time.Second)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, time.Duration(pol.Pong)*time.Second)
			err := c.Ping(pctx)
			cancel()
			if err != nil {
				log.Warn("server does not answer pings", "error", err)
				sess.Close()
				return
			}
		case <-sess.Done():
			return
		case <-ctx.Done():
			return
		}
	}
}

// Confirm shows a person where the machine is about to connect and what will be allowed, and waits for "y": a
// connect command can be posted in a group chat by anyone, and the address is what tells a fake one apart.
//
// spec: brief/connections.md#регистрация-машины — the person confirms the server before the first connection
func Confirm(in io.Reader, out io.Writer, server, instanceKey string, capabilities []string) bool {
	allowed := "nothing yet"
	if len(capabilities) > 0 {
		allowed = strings.Join(capabilities, ", ")
	}
	fmt.Fprintf(out, "Connect this machine to the agent at %s\n  server key: %s\n  allowed:    %s\nCheck the address. Connect? [y/N] ", server, instanceKey, allowed)
	line, _ := bufio.NewReader(in).ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes"
}
