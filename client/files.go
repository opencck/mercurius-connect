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

// fileEvent tells a program about a file: op list, read or write; size nil when not known.
func (e *Exec) fileEvent(phase, op, path string, size any, ok bool) {
	e.notify("file", map[string]any{"phase": phase, "op": op, "path": path, "size": size, "ok": ok})
}

// failure turns an error of the files package into the answer the server reads.
func (e *Exec) failure(what, op, path string, err error) error {
	e.fileEvent("end", op, path, nil, false)
	var refused *shell.Refused
	if errors.As(err, &refused) {
		e.tell(Event{Done: true, Line: what + " refused: " + refused.Reason})
		return e.refuse("file", refused.Reason)
	}
	// refused already, and the person was told
	var answered *protocol.RPCError
	if errors.As(err, &answered) {
		return answered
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
	if err := e.held("file"); err != nil {
		return nil, err
	}
	e.tell(Event{Line: "list " + visible(p.Path)})
	e.fileEvent("start", "list", p.Path, nil, true)
	entries, cut, err := files.List(e.Policy, p.Path)
	if err != nil {
		return nil, e.failure("list", "list", p.Path, err)
	}
	e.tell(Event{Done: true, Line: fmt.Sprintf("list: %d entries", len(entries))})
	e.fileEvent("end", "list", p.Path, nil, true)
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
		// Plain refuses a path with a link anywhere on the way (the files of a skill)
		Plain bool `json:"plain"`
		// Window of the stream; 0 — that of the link
		Window int `json:"window"`
		// Offset and Expect: the server has so much of the file with this sum already
		Offset int64  `json:"offset"`
		Expect string `json:"expect"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if p.Offset < 0 || (p.Plain && p.Offset > 0) {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad params"}
	}
	return e.sendFile(ctx, s, p.Stream, p.Window, p.Path, func(ctx context.Context) (*files.Outgoing, error) {
		if p.Plain {
			return files.OpenPlain(ctx, e.Policy, p.Path, p.Max)
		}
		return files.OpenAt(ctx, e.Policy, p.Path, p.Max, p.Offset, p.Expect)
	})
}

// sendFile answers with the size and the sum of the file open gives and sends it into the stream of the server; path is
// what the person at the machine is told.
func (e *Exec) sendFile(ctx context.Context, s *protocol.Session, stream uint32, window int, path string, open func(context.Context) (*files.Outgoing, error)) (any, error) {
	st, err := s.OpenStreamWindow(stream, window)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad stream"}
	}
	if err := e.held("file"); err != nil {
		_ = st.Reset(ctx, "refused")
		return nil, err
	}
	release, err := e.slot()
	if err != nil {
		_ = st.Reset(ctx, "busy")
		return nil, err
	}
	e.tell(Event{Line: "send file " + visible(path)})
	e.fileEvent("start", "read", path, nil, true)
	out, err := open(ctx)
	if err != nil {
		release()
		_ = st.Reset(ctx, "refused")
		return nil, e.failure("send", "read", path, err)
	}
	// the request ends with the answer; the bytes go on under the session, until sent or the server resets the stream
	bg := context.WithoutCancel(ctx)
	go func() {
		defer release()
		if err := out.Send(bg, streamWriter{bg, st}); err != nil {
			_ = st.Reset(bg, "failed")
			e.tell(Event{Done: true, Line: "send failed"})
			e.fileEvent("end", "read", path, nil, false)
			return
		}
		_ = st.CloseWrite(bg)
		e.tell(Event{Done: true, Line: fmt.Sprintf("sent %d bytes", out.Size)})
		e.fileEvent("end", "read", path, out.Size, true)
	}()
	answer := map[string]any{"size": out.Size, "sha256": out.Sum}
	if out.Offset > 0 {
		answer["offset"] = out.Offset
	}
	return answer, nil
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
		// Dirs makes the missing folders on the way (a new skill folder)
		Dirs bool `json:"dirs"`
		// Root is the folder the file must land in by its real path (a grant of the folder of a project)
		Root string `json:"root"`
		// Window of the stream; 0 — that of the link
		Window int `json:"window"`
		// Resume: what a lost link broke is kept for a while, and this write may go on from it
		Resume bool `json:"resume"`
		// Expect is the sum of the file this write replaces: another file there is not replaced
		Expect string `json:"expect"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if p.Expect != "" && !p.Overwrite {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad params"}
	}
	st, err := s.OpenStreamWindow(p.Stream, p.Window)
	if err != nil {
		return nil, &protocol.RPCError{Code: protocol.CodeInvalidParams, Message: "bad stream"}
	}
	if err := e.held("file"); err != nil {
		_ = st.Reset(ctx, "refused")
		return nil, err
	}
	release, err := e.slot()
	if err != nil {
		_ = st.Reset(ctx, "busy")
		return nil, err
	}
	e.tell(Event{Line: fmt.Sprintf("receive file %s (%d bytes)", visible(p.Path), p.Size)})
	e.fileEvent("start", "write", p.Path, p.Size, true)
	var in *files.Incoming
	if p.Resume {
		in, err = e.unfinished.Prepare(ctx, e.Policy, p.Path, p.Root, p.Size, p.Sha256, p.Overwrite, p.Dirs)
	} else {
		in, err = files.PrepareIn(e.Policy, p.Path, p.Root, p.Size, p.Sha256, p.Overwrite, p.Dirs)
	}
	if err == nil {
		err = in.Expect(p.Expect)
	}
	if err != nil {
		release()
		_ = st.Reset(ctx, "refused")
		return nil, e.failure("receive", "write", p.Path, err)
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
			e.fileEvent("end", "write", p.Path, nil, false)
			if errors.As(err, &refusedErr) {
				e.notify("refused", map[string]any{"what": "file", "reason": refusedErr.Reason})
			}
			return
		}
		b, _ := json.Marshal(map[string]int64{"size": n})
		if _, err := st.Write(bg, b); err == nil {
			_ = st.CloseWrite(bg)
		}
		e.tell(Event{Done: true, Line: fmt.Sprintf("received %d bytes", n)})
		e.fileEvent("end", "write", p.Path, n, true)
	}()
	if p.Resume {
		return map[string]any{"offset": in.Offset()}, nil
	}
	return map[string]any{}, nil
}

// fileWhere says whether a file written at a path would land in a folder; nothing of the machine is changed.
func (e *Exec) fileWhere(params json.RawMessage) (any, error) {
	var p struct {
		Path string `json:"path"`
		Root string `json:"root"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if err := e.held("file"); err != nil {
		return nil, err
	}
	in, err := files.Where(e.Policy, p.Path, p.Root)
	return map[string]any{"inside": err == nil && in}, nil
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
