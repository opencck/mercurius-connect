package files

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/opencck/mercurius-connect/shell"
)

func stand(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func reasonOf(err error) string {
	var refused *shell.Refused
	if errors.As(err, &refused) {
		return refused.Reason
	}
	return ""
}

// alone: nothing but the file itself is in its folder.
func alone(t *testing.T, path, text string) {
	t.Helper()
	if got, _ := os.ReadFile(path); string(got) != text {
		t.Fatalf("the file is %q", got)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Fatalf("leftovers: %v", entries)
	}
}

func TestAWriteWithTheSumOfTheFileReplacesIt(t *testing.T) {
	p, root := policy(t)
	path := filepath.Join(root, "a.txt")
	stand(t, path, "before", 0o644)
	in, err := Prepare(p, path, 5, sum([]byte("after")), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := in.Expect(strings.ToUpper(sum([]byte("before")))); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Receive(context.Background(), strings.NewReader("after")); err != nil {
		t.Fatal(err)
	}
	alone(t, path, "after")
}

func TestAWriteWithAnotherSumLeavesTheFile(t *testing.T) {
	p, root := policy(t)
	path := filepath.Join(root, "a.txt")
	stand(t, path, "of a person", 0o644)
	in, err := Prepare(p, path, 5, sum([]byte("after")), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := in.Expect(sum([]byte("before"))); reasonOf(err) != ChangedReason {
		t.Fatalf("%v", err)
	}
	alone(t, path, "of a person")
}

// meanwhile changes the target after the last byte was asked for.
type meanwhile struct {
	r  io.Reader
	do func()
}

func (m *meanwhile) Read(b []byte) (int, error) {
	n, err := m.r.Read(b)
	if m.do != nil {
		m.do()
		m.do = nil
	}
	return n, err
}

func TestAFileChangedWhileTheBytesCameIsNotReplaced(t *testing.T) {
	p, root := policy(t)
	path := filepath.Join(root, "a.txt")
	stand(t, path, "before", 0o644)
	in, err := Prepare(p, path, 5, sum([]byte("after")), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := in.Expect(sum([]byte("before"))); err != nil {
		t.Fatal(err)
	}
	_, err = in.Receive(context.Background(), &meanwhile{strings.NewReader("after"), func() { stand(t, path, "of a person", 0o644) }})
	if reasonOf(err) != ChangedReason {
		t.Fatalf("%v", err)
	}
	alone(t, path, "of a person")
}

func TestExpectNeedsOverwriteAndAnExistingFile(t *testing.T) {
	p, root := policy(t)
	path := filepath.Join(root, "a.txt")
	for _, c := range []struct {
		sum       string
		overwrite bool
	}{{sum(nil), true}, {sum(nil), false}, {"abc", true}, {strings.Repeat("z", 64), true}} {
		in, err := Prepare(p, path, 1, sum([]byte("x")), c.overwrite)
		if err != nil {
			t.Fatal(err)
		}
		if err := in.Expect(c.sum); reasonOf(err) == "" {
			t.Errorf("%+v was taken: %v", c, err)
		}
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("leftovers: %v", entries)
	}
}

func TestAReplacedFileKeepsItsModeAndANewOneTakesTheUmask(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the rights of Windows are of the folder")
	}
	p, root := policy(t)
	old := umask
	umask = 0o022
	defer func() { umask = old }()
	write := func(name string, overwrite bool) os.FileMode {
		path := filepath.Join(root, name)
		if _, err := Write(context.Background(), p, path, 1, sum([]byte("x")), overwrite, strings.NewReader("x")); err != nil {
			t.Fatal(name, err)
		}
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return st.Mode().Perm()
	}
	stand(t, filepath.Join(root, "run.sh"), "#!", 0o755)
	stand(t, filepath.Join(root, "own"), "s", 0o600)
	for _, c := range []struct {
		name      string
		overwrite bool
		want      os.FileMode
	}{{"run.sh", true, 0o755}, {"own", true, 0o600}, {"new.txt", false, 0o644}, {".env.local", false, 0o600}} {
		if got := write(c.name, c.overwrite); got != c.want {
			t.Errorf("%s: %o, want %o", c.name, got, c.want)
		}
	}
}

func TestAFileThatAppearedMeanwhileIsNotOverwritten(t *testing.T) {
	p, root := policy(t)
	path := filepath.Join(root, "a.txt")
	in, err := Prepare(p, path, 5, sum([]byte("after")), false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = in.Receive(context.Background(), &meanwhile{strings.NewReader("after"), func() { stand(t, path, "of a person", 0o644) }})
	if reasonOf(err) != existsReason {
		t.Fatalf("%v", err)
	}
	alone(t, path, "of a person")
}

func TestAReadOnlyFileIsNotReplaced(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anything")
	}
	p, root := policy(t)
	path := filepath.Join(root, "a.txt")
	stand(t, path, "kept", 0o444)
	defer func() { _ = os.Chmod(path, 0o644) }()
	if _, err := Prepare(p, path, 1, sum([]byte("x")), true); reasonOf(err) != "the file cannot be written" {
		t.Fatalf("%v", err)
	}
	alone(t, path, "kept")
}

func TestAResumedWriteChecksTheSumAgain(t *testing.T) {
	p, root := policy(t)
	path := filepath.Join(root, "a.bin")
	stand(t, path, "before", 0o644)
	lost := errors.New("lost")
	ps := &Parts{Lost: func(err error) bool { return errors.Is(err, lost) }}
	data := bytes.Repeat([]byte("x"), 1000)
	prepare := func() *Incoming {
		in, err := ps.Prepare(context.Background(), p, path, "", 1000, sum(data), true)
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	in := prepare()
	if err := in.Expect(sum([]byte("before"))); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Receive(context.Background(), io.MultiReader(bytes.NewReader(data[:400]), broken{lost})); !errors.Is(err, lost) {
		t.Fatalf("%v", err)
	}
	stand(t, path, "of a person", 0o644)
	in = prepare()
	if in.Offset() != 400 {
		t.Fatalf("offset %d", in.Offset())
	}
	if err := in.Expect(sum([]byte("before"))); reasonOf(err) != ChangedReason {
		t.Fatalf("%v", err)
	}
	alone(t, path, "of a person")
}

type broken struct{ err error }

func (b broken) Read([]byte) (int, error) { return 0, b.err }

func TestATildePathIsRefused(t *testing.T) {
	p, _ := policy(t)
	for _, path := range []string{"~/a", "~user/a", `~\a`} {
		if _, err := Prepare(p, path, 1, sum([]byte("x")), false); reasonOf(err) != "the path must be absolute" {
			t.Errorf("%s: %v", path, err)
		}
	}
}
