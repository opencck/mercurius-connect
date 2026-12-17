package audio

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// A program that prints raw samples of the default microphone (s16le, mono, 16 kHz) to its output: Linux and macOS
// have no microphone API reachable without cgo, but usually one of these.
type tool struct {
	name string
	args func(seconds int) []string
}

var linuxTools = []tool{
	{"arecord", func(s int) []string {
		return []string{"-q", "-t", "raw", "-f", "S16_LE", "-r", "16000", "-c", "1", "-d", strconv.Itoa(s)}
	}},
	// parecord has no length: the client stops it when the bytes of the seconds came
	{"parecord", func(int) []string {
		return []string{"--raw", "--format=s16le", "--rate=16000", "--channels=1"}
	}},
}

var macTools = []tool{
	{"ffmpeg", func(s int) []string {
		return []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-f", "avfoundation", "-i", ":default",
			"-t", strconv.Itoa(s), "-ac", "1", "-ar", "16000", "-f", "s16le", "-"}
	}},
	{"rec", func(s int) []string {
		return []string{"-q", "-t", "raw", "-b", "16", "-e", "signed-integer", "-c", "1", "-r", "16000", "-", "trim", "0", strconv.Itoa(s)}
	}},
}

type commandRecorder struct {
	name string
	args func(seconds int) []string
	run  func(ctx context.Context, argv []string, limit int) ([]byte, error)
}

func (r *commandRecorder) Name() string { return r.name }

func (r *commandRecorder) Record(ctx context.Context, seconds int) ([]byte, error) {
	n, err := Bytes(seconds)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds+15)*time.Second)
	defer cancel()
	out, err := r.run(ctx, r.args(seconds), n)
	if err != nil {
		return nil, err
	}
	if len(out) < n {
		return nil, fmt.Errorf("%s gave %.1f of %d seconds", filepath.Base(r.name), float64(len(out))/BytesPerSecond, seconds)
	}
	return out[:n], nil
}

// pick is the first tool found; look is exec.LookPath with the folders a desktop app does not have on its path.
func pick(look func(string) (string, error), tools []tool) Recorder {
	for _, t := range tools {
		if path, err := look(t.name); err == nil {
			t := t
			return &commandRecorder{name: t.name, args: func(s int) []string { return append([]string{path}, t.args(s)...) }, run: runTool}
		}
	}
	return nil
}

// lookPath finds a program on the path and, for an app started from the desktop of macOS whose path is only the
// system folders, in the folders of Homebrew.
func lookPath(name string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	for _, dir := range []string{"/opt/homebrew/bin", "/usr/local/bin"} {
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}

// runTool reads the output of the program up to limit bytes, then stops it; the end of what it said to stderr explains
// a failure.
func runTool(ctx context.Context, argv []string, limit int) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stderr bytes.Buffer
	cmd.Stderr = &tail{&stderr}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	buf := make([]byte, limit)
	got, readErr := io.ReadFull(out, buf)
	cancel()
	_ = cmd.Wait()
	if got == limit {
		return buf, nil
	}
	why := strings.TrimSpace(stderr.String())
	if why == "" && readErr != nil {
		why = readErr.Error()
	}
	return buf[:got], fmt.Errorf("%s: %s", filepath.Base(argv[0]), why)
}

// tail keeps the last 300 bytes written to it.
type tail struct{ b *bytes.Buffer }

func (t *tail) Write(p []byte) (int, error) {
	t.b.Write(p)
	if t.b.Len() > 300 {
		rest := append([]byte(nil), t.b.Bytes()[t.b.Len()-300:]...)
		t.b.Reset()
		t.b.Write(rest)
	}
	return len(p), nil
}
