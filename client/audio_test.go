package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/audio"
	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

type fakeMic struct{ asked []int }

func (f *fakeMic) Name() string { return "fake" }
func (f *fakeMic) Record(_ context.Context, seconds int) ([]byte, error) {
	f.asked = append(f.asked, seconds)
	n, err := audio.Bytes(seconds)
	if err != nil {
		return nil, err
	}
	pcm := make([]byte, n)
	for i := range pcm {
		pcm[i] = byte(i)
	}
	return pcm, nil
}

func audioSessions(t *testing.T, mic audio.Recorder, off bool) (*protocol.Session, *Exec) {
	t.Helper()
	a, b := pipes()
	pol := protocol.DefaultPolicy()
	server := protocol.NewSession(a, pol, func(context.Context, *protocol.Session, string, json.RawMessage) (any, error) {
		return nil, protocol.ErrMethodNotFound
	})
	ex := NewExec(shell.Policy{}, nil)
	if mic != nil {
		ex.EnableAudio(mic)
		if off {
			ex.StopAudio()
		}
	}
	machine := protocol.NewSession(b, pol, Handler(ex))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = server.Run(ctx) }()
	go func() { _ = machine.Run(ctx) }()
	return server, ex
}

func TestARecordingComesThroughAStreamAsWAV(t *testing.T) {
	mic := &fakeMic{}
	server, ex := audioSessions(t, mic, false)
	if !slices.Contains(ex.Capabilities(), "audio") {
		t.Fatalf("hello without audio: %v", ex.Capabilities())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, err := server.OpenStream(1)
	if err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Seconds int    `json:"seconds"`
		Size    int    `json:"size"`
		SHA256  string `json:"sha256"`
	}
	if err := server.Request(ctx, "audio.record", map[string]any{"stream": 1, "seconds": 2}, &answer); err != nil {
		t.Fatal(err)
	}
	var wav []byte
	for {
		chunk, err := st.Read(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		wav = append(wav, chunk...)
	}
	sum := sha256.Sum256(wav)
	if answer.Seconds != 2 || answer.Size != len(wav) || len(wav) != audio.HeaderSize+2*audio.BytesPerSecond || answer.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("answer %+v, %d bytes", answer, len(wav))
	}
	if string(wav[:4]) != "RIFF" || len(mic.asked) != 1 || mic.asked[0] != 2 {
		t.Fatalf("not a wav of 2 s: %q %v", wav[:4], mic.asked)
	}
}

func TestNoRecordingWithoutTheFlagOrAfterStop(t *testing.T) {
	for name, tc := range map[string]struct {
		mic audio.Recorder
		off bool
	}{"no flag": {nil, false}, "stopped": {&fakeMic{}, true}} {
		server, ex := audioSessions(t, tc.mic, tc.off)
		if slices.Contains(ex.Capabilities(), "audio") {
			t.Fatalf("%s: hello names audio", name)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if _, err := server.OpenStream(1); err != nil {
			t.Fatal(err)
		}
		err := server.Request(ctx, "audio.record", map[string]any{"stream": 1, "seconds": 2}, nil)
		cancel()
		var rpc *protocol.RPCError
		if !errors.As(err, &rpc) || rpc.Code != CodeRefused {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestTooLongARecordingIsRefused(t *testing.T) {
	mic := &fakeMic{}
	server, _ := audioSessions(t, mic, false)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := server.OpenStream(1); err != nil {
		t.Fatal(err)
	}
	err := server.Request(ctx, "audio.record", map[string]any{"stream": 1, "seconds": audio.MaxSeconds + 1}, nil)
	var rpc *protocol.RPCError
	if !errors.As(err, &rpc) || rpc.Code != protocol.CodeInvalidParams || len(mic.asked) != 0 {
		t.Fatalf("%v %v", err, mic.asked)
	}
}
