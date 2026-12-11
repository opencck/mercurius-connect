package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

// MaxConns through the network of this machine at once; more — busy.
const MaxConns = 16

// IdleTimeout closes a connection that carried nothing either way for this long.
const IdleTimeout = 15 * time.Minute

// netDial connects to host:port when policy.json lists the direction, answers, then carries bytes both ways between
// the connection and the stream the server opened before it asked. FIN closes one half; an error resets the stream.
//
// spec: brief/connections.md#сеть-через-машину
// ref: references/chisel/share/cio/pipe.go@5ee6c74:L19-L60 (Pipe) — two copies, one per direction, each closing its half; the
// list of directions on the client and the idle timeout are ours
func (e *Exec) netDial(ctx context.Context, s *protocol.Session, params json.RawMessage) (any, error) {
	var p struct {
		Host   string `json:"host"`
		Port   int    `json:"port"`
		Stream uint32 `json:"stream"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	st, err := s.OpenStream(p.Stream)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad stream"}
	}
	target := net.JoinHostPort(visible(p.Host), fmt.Sprint(p.Port))
	if err := e.held("net"); err != nil {
		_ = st.Reset(ctx, "refused")
		return nil, err
	}
	if e.rulesErr != nil {
		_ = st.Reset(ctx, "refused")
		e.tell(Event{Done: true, Line: "connect " + target + " refused: policy.json network is broken"})
		return nil, e.refuse("net", "policy.json network is broken: "+e.rulesErr.Error())
	}
	select {
	case e.conns <- struct{}{}:
	default:
		_ = st.Reset(ctx, "busy")
		return nil, &protocol.RPCError{Code: CodeBusy, Message: fmt.Sprintf("%d connections already open here", MaxConns)}
	}
	release := func() { <-e.conns }
	e.tell(Event{Line: "connect " + target})
	conn, err := e.rules.Dial(ctx, p.Host, p.Port)
	if err != nil {
		release()
		_ = st.Reset(ctx, "refused")
		var refused *shell.Refused
		if errors.As(err, &refused) {
			e.tell(Event{Done: true, Line: "connect " + target + " refused: " + refused.Reason})
			return nil, e.refuse("net", refused.Reason)
		}
		e.tell(Event{Done: true, Line: "connect " + target + " failed"})
		return nil, e.refuse("net", "the connection did not open")
	}
	e.notify("net", map[string]any{"phase": "open", "host": p.Host, "port": p.Port, "bytes": nil})
	bg := context.WithoutCancel(ctx)
	go func() {
		defer release()
		up, down := carry(bg, conn, st)
		e.tell(Event{Done: true, Line: fmt.Sprintf("closed %s: %d bytes out, %d in", target, up, down)})
		e.notify("net", map[string]any{"phase": "close", "host": p.Host, "port": p.Port, "bytes": up + down})
	}()
	return map[string]any{}, nil
}

// carry carries bytes until both halves end; returns the bytes sent to the target and received from it.
func carry(ctx context.Context, conn net.Conn, st *protocol.Stream) (up, down int64) {
	var wg sync.WaitGroup
	var once sync.Once
	fail := func() {
		once.Do(func() {
			_ = st.Reset(ctx, "failed")
			_ = conn.Close()
		})
	}
	touch := func() { _ = conn.SetDeadline(time.Now().Add(IdleTimeout)) }
	touch()
	wg.Add(2)
	go func() { // stream → target
		defer wg.Done()
		r := &streamReader{ctx: ctx, st: st}
		buf := make([]byte, 32<<10)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				touch()
				if _, werr := conn.Write(buf[:n]); werr != nil {
					fail()
					return
				}
				up += int64(n)
			}
			if errors.Is(err, io.EOF) {
				if tc, ok := conn.(*net.TCPConn); ok {
					_ = tc.CloseWrite()
				}
				return
			}
			if err != nil {
				fail()
				return
			}
		}
	}()
	go func() { // target → stream
		defer wg.Done()
		buf := make([]byte, 32<<10)
		for {
			n, err := conn.Read(buf)
			if n > 0 {
				touch()
				if _, werr := st.Write(ctx, buf[:n]); werr != nil {
					fail()
					return
				}
				down += int64(n)
			}
			if errors.Is(err, io.EOF) {
				_ = st.CloseWrite(ctx)
				return
			}
			if err != nil {
				fail()
				return
			}
		}
	}()
	wg.Wait()
	_ = conn.Close()
	return up, down
}
