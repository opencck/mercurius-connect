package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/opencck/mercurius-connect/files"
	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

// MaxTransfers at once on one machine; more — busy.
const MaxTransfers = 4

// decode reads params strictly: an unknown field is a bad request.
func decode(params json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(params))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad params"}
	}
	return nil
}

// failure turns an error of the files package into the answer the server reads.
func (e *Exec) failure(what string, err error) error {
	var refused *shell.Refused
	if errors.As(err, &refused) {
		e.tell(Event{Done: true, Line: what + " refused: " + refused.Reason})
		return &protocol.RPCError{Code: CodeRefused, Message: refused.Reason}
	}
	e.tell(Event{Done: true, Line: what + " failed"})
	return &protocol.RPCError{Code: CodeCancelled, Message: "the transfer did not finish"}
}

func (e *Exec) slot() (func(), error) {
	select {
	case e.transfers <- struct{}{}:
		return func() { <-e.transfers }, nil
	default:
		return nil, &protocol.RPCError{Code: CodeBusy, Message: fmt.Sprintf("%d transfers already run here", MaxTransfers)}
	}
}

func (e *Exec) fileList(params json.RawMessage) (any, error) {
	var p struct {
		Path string `json:"path"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	e.tell(Event{Line: "list " + visible(p.Path)})
	entries, cut, err := files.List(e.Policy, p.Path)
	if err != nil {
		return nil, e.failure("list", err)
	}
	e.tell(Event{Done: true, Line: fmt.Sprintf("list: %d entries", len(entries))})
	if entries == nil {
		entries = []files.Entry{}
	}
	return map[string]any{"entries": entries, "cut": cut}, nil
}

// fileRead answers with the size and the sum of a file, then sends it into the stream the server opened before it
// asked (data goes after the answer). A refusal resets the stream, so the server stops waiting.
func (e *Exec) fileRead(ctx context.Context, s *protocol.Session, params json.RawMessage) (any, error) {
	var p struct {
		Path   string `json:"path"`
		Stream uint32 `json:"stream"`
		Max    int64  `json:"max"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	st, err := s.OpenStream(p.Stream)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad stream"}
	}
	release, err := e.slot()
	if err != nil {
		_ = st.Reset(ctx, "busy")
		return nil, err
	}
	e.tell(Event{Line: "send file " + visible(p.Path)})
	out, err := files.Open(ctx, e.Policy, p.Path, p.Max)
	if err != nil {
		release()
		_ = st.Reset(ctx, "refused")
		return nil, e.failure("send", err)
	}
	// the request ends with the answer; the bytes go on under the session, until sent or the server resets the stream
	bg := context.WithoutCancel(ctx)
	go func() {
		defer release()
		if err := out.Send(bg, streamWriter{bg, st}); err != nil {
			_ = st.Reset(bg, "failed")
			e.tell(Event{Done: true, Line: "send failed"})
			return
		}
		_ = st.CloseWrite(bg)
		e.tell(Event{Done: true, Line: fmt.Sprintf("sent %d bytes", out.Size)})
	}()
	return map[string]any{"size": out.Size, "sha256": out.Sum}, nil
}

// fileWrite checks where a file goes and opens the stream, answers, then takes the bytes the server sends after the
// answer; the outcome comes back on the same stream — {"size": n} and FIN, or a reset with the reason.
func (e *Exec) fileWrite(ctx context.Context, s *protocol.Session, params json.RawMessage) (any, error) {
	var p struct {
		Path      string `json:"path"`
		Stream    uint32 `json:"stream"`
		Size      int64  `json:"size"`
		Sha256    string `json:"sha256"`
		Overwrite bool   `json:"overwrite"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	st, err := s.OpenStream(p.Stream)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad stream"}
	}
	release, err := e.slot()
	if err != nil {
		_ = st.Reset(ctx, "busy")
		return nil, err
	}
	e.tell(Event{Line: fmt.Sprintf("receive file %s (%d bytes)", visible(p.Path), p.Size)})
	in, err := files.Prepare(e.Policy, p.Path, p.Size, p.Sha256, p.Overwrite)
	if err != nil {
		release()
		_ = st.Reset(ctx, "refused")
		return nil, e.failure("receive", err)
	}
	bg := context.WithoutCancel(ctx)
	go func() {
		defer release()
		n, err := in.Receive(bg, &streamReader{ctx: bg, st: st})
		if err != nil {
			reason := "failed"
			var refusedErr *shell.Refused
			if errors.As(err, &refusedErr) {
				// a reset carries at most 64 printable bytes
				reason = refusedErr.Reason[:min(len(refusedErr.Reason), 64)]
			}
			_ = st.Reset(bg, reason)
			e.tell(Event{Done: true, Line: "receive refused: " + reason})
			return
		}
		b, _ := json.Marshal(map[string]int64{"size": n})
		if _, err := st.Write(bg, b); err == nil {
			_ = st.CloseWrite(bg)
		}
		e.tell(Event{Done: true, Line: fmt.Sprintf("received %d bytes", n)})
	}()
	return map[string]any{}, nil
}

type streamWriter struct {
	ctx context.Context
	st  *protocol.Stream
}

func (w streamWriter) Write(b []byte) (int, error) { return w.st.Write(w.ctx, b) }

type streamReader struct {
	ctx  context.Context
	st   *protocol.Stream
	rest []byte
}

func (r *streamReader) Read(b []byte) (int, error) {
	for len(r.rest) == 0 {
		chunk, err := r.st.Read(r.ctx)
		if errors.Is(err, io.EOF) {
			return 0, io.EOF
		}
		if err != nil {
			return 0, err
		}
		r.rest = chunk
	}
	n := copy(b, r.rest)
	r.rest = r.rest[n:]
	return n, nil
}
