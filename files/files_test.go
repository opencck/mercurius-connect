package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/shell"
)

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func policy(t *testing.T) (shell.Policy, string) {
	t.Helper()
	root := t.TempDir()
	return shell.Policy{Files: []string{root}}, root
}

func TestReadSendsTheFileAndItsSum(t *testing.T) {
	p, root := policy(t)
	data := bytes.Repeat([]byte("abc"), 100_000)
	path := filepath.Join(root, "a.bin")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	size, got, err := Read(context.Background(), p, path, 1<<20, &out)
	if err != nil || size != int64(len(data)) || got != sum(data) || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("%d %s %v", size, got, err)
	}
	var refused *shell.Refused
	if _, _, err := Read(context.Background(), p, path, 10, &out); !errors.As(err, &refused) {
		t.Fatalf("a file over the limit was read: %v", err)
	}
	out.Reset()
	if size, _, err := Read(context.Background(), p, path, 0, &out); err != nil || size != int64(len(data)) {
		t.Fatalf("no limit (0) refused the file: %d %v", size, err)
	}
}

func TestWriteKeepsNothingHalfDone(t *testing.T) {
	p, root := policy(t)
	data := []byte("hello world")
	path := filepath.Join(root, "b.txt")
	if n, err := Write(context.Background(), p, path, int64(len(data)), sum(data), false, bytes.NewReader(data)); err != nil || n != int64(len(data)) {
		t.Fatalf("%d %v", n, err)
	}
	if got, _ := os.ReadFile(path); string(got) != "hello world" {
		t.Fatalf("%q", got)
	}
	var refused *shell.Refused
	// a wrong sum, a short stream, a longer stream: the file stays as it was, no temporary file stays behind
	bad := []struct {
		size int64
		sum  string
		body string
	}{{11, sum([]byte("other text!")), "hello WORLD"}, {20, sum(data), "hello world"}, {5, sum([]byte("hello")), "hello world"}}
	for _, b := range bad {
		if _, err := Write(context.Background(), p, path, b.size, b.sum, true, strings.NewReader(b.body)); err == nil {
			t.Errorf("%+v was written", b)
		}
	}
	if got, _ := os.ReadFile(path); string(got) != "hello world" {
		t.Fatalf("the file changed: %q", got)
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 1 {
		t.Fatalf("leftovers: %v", entries)
	}
	if _, err := Write(context.Background(), p, path, int64(len(data)), sum(data), false, bytes.NewReader(data)); !errors.As(err, &refused) {
		t.Fatalf("an existing file was overwritten without overwrite: %v", err)
	}
}

// spec: Б27, Б30 — paths leave the allowed folders neither by .., nor by a link, nor to another machine
func TestPathsStayInTheAllowedFolders(t *testing.T) {
	p, root := policy(t)
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	_ = os.WriteFile(secret, []byte("s"), 0o600)
	var out bytes.Buffer
	for _, path := range []string{secret, filepath.Join(root, "..", filepath.Base(outside), "secret.txt"), `\\evil\share\x`, "//evil/share/x", "relative.txt"} {
		var refused *shell.Refused
		if _, _, err := Read(context.Background(), p, path, 1<<20, &out); !errors.As(err, &refused) {
			t.Errorf("%s was read: %v", path, err)
		}
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err == nil || runtime.GOOS != "windows" {
		if err != nil {
			t.Fatal(err)
		}
		var refused *shell.Refused
		if _, _, err := Read(context.Background(), p, filepath.Join(link, "secret.txt"), 1<<20, &out); !errors.As(err, &refused) {
			t.Errorf("a link out of the folder was followed: %v", err)
		}
		if _, err := Write(context.Background(), p, filepath.Join(link, "new.txt"), 1, sum([]byte("x")), false, strings.NewReader("x")); !errors.As(err, &refused) {
			t.Errorf("a write went through a link out of the folder: %v", err)
		}
	}
}

func TestListNamesTheEntries(t *testing.T) {
	p, root := policy(t)
	_ = os.WriteFile(filepath.Join(root, "a.txt"), []byte("12345"), 0o600)
	_ = os.Mkdir(filepath.Join(root, "sub"), 0o700)
	entries, cut, err := List(p, root)
	if err != nil || cut || len(entries) != 2 {
		t.Fatalf("%+v %v %v", entries, cut, err)
	}
	if entries[0].Name != "a.txt" || entries[0].Type != "f" || entries[0].Size != 5 || entries[1].Type != "d" {
		t.Fatalf("%+v", entries)
	}
}

func TestWriteMakesTheMissingFoldersOnlyWhenAsked(t *testing.T) {
	p, root := policy(t)
	data := []byte("---\nname: lint\n---\n")
	path := filepath.Join(root, ".mercurius", "skills", "lint", "SKILL.md")
	in, err := Prepare(p, path, int64(len(data)), sum(data), false)
	if err == nil {
		in.Drop()
		t.Fatal("a missing folder was made without dirs")
	}
	in, err = Prepare(p, path, int64(len(data)), sum(data), false, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.Receive(context.Background(), bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != string(data) {
		t.Fatalf("%q", got)
	}
	outside := filepath.Join(t.TempDir(), "a", "b.txt")
	if _, err := Prepare(p, outside, 1, sum([]byte("x")), false, true); err == nil {
		t.Fatal("folders were made outside the allowed folders")
	}
	if _, err := os.Stat(filepath.Dir(outside)); err == nil {
		t.Fatal("a folder outside the allowed folders exists")
	}
}

func TestOpenPlainRefusesALinkOnTheWay(t *testing.T) {
	p, root := policy(t)
	secret := filepath.Join(root, "secret.env")
	if err := os.WriteFile(secret, []byte("TOKEN=x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "ref.md")
	if err := os.Symlink(secret, link); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	if _, err := OpenPlain(context.Background(), p, link, 0); err == nil {
		t.Fatal("a link was read as a plain file")
	}
	o, err := OpenPlain(context.Background(), p, secret, 0)
	if err != nil {
		t.Fatal(err)
	}
	o.Close()
}

// spec: brief/connections.md#разрешение-на-папку-машины
func TestAWriteLimitedToAFolderStaysInIt(t *testing.T) {
	p, all := policy(t)
	root, other := filepath.Join(all, "game"), filepath.Join(all, "other")
	for _, d := range []string{filepath.Join(root, "src"), filepath.Join(root, ".git"), other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	inside := map[string]bool{
		filepath.Join(root, "a.txt"):                true,
		filepath.Join(root, "src", "a.txt"):         true,
		filepath.Join(root, "new", "deep", "a.txt"): true,
		root:                                             false,
		filepath.Join(other, "a.txt"):                    false,
		filepath.Join(all, "game2", "a.txt"):             false,
		filepath.Join(root, ".git", "config"):            false,
		filepath.Join(root, "sub", ".git"):               false,
		filepath.Join(root, ".mercurius", "skills", "x"): false,
	}
	for path, want := range inside {
		if got, err := Where(p, path, root); err != nil || got != want {
			t.Errorf("%s: %v %v", path, got, err)
		}
	}
	if _, err := Where(p, root+"/../other/a.txt", root); err == nil {
		t.Error(".. was taken")
	}
	if got, _ := Where(shell.Policy{Files: []string{other}}, filepath.Join(root, "a.txt"), root); got {
		t.Error("a folder outside the allowed ones was taken")
	}
	data := []byte("hi")
	var refusal *shell.Refused
	if _, err := PrepareIn(p, filepath.Join(other, "b.txt"), root, 2, sum(data), false); !errors.As(err, &refusal) {
		t.Errorf("a file outside the folder: %v", err)
	}
	if _, err := PrepareIn(p, filepath.Join(root, ".mercurius", "x"), root, 2, sum(data), false, true); !errors.As(err, &refusal) {
		t.Errorf("a file of the skills: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".mercurius")); err == nil {
		t.Error("a refused write made a folder")
	}
	in, err := PrepareIn(p, filepath.Join(root, "b.txt"), root, 2, sum(data), false)
	if err != nil {
		t.Fatal(err)
	}
	in.Drop()
}

func TestALinkInTheFolderDoesNotLeadAWriteOut(t *testing.T) {
	p, all := policy(t)
	root, other := filepath.Join(all, "game"), filepath.Join(all, "other")
	for _, d := range []string{filepath.Join(root, ".git"), other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(other, filepath.Join(root, "out")); err != nil {
		t.Skip("no right to make links here")
	}
	if err := os.Symlink(filepath.Join(root, ".git"), filepath.Join(root, "notes")); err != nil {
		t.Fatal(err)
	}
	data := []byte("hi")
	for _, name := range []string{"out", "notes"} {
		path := filepath.Join(root, name, "a.txt")
		if got, _ := Where(p, path, root); got {
			t.Errorf("%s is said to be inside", name)
		}
		if _, err := PrepareIn(p, path, root, 2, sum(data), false); err == nil {
			t.Errorf("a write went through %s", name)
		}
		in, err := Prepare(p, path, 2, sum(data), false)
		if err != nil {
			t.Fatalf("without the limit the write goes as before: %v", err)
		}
		in.Drop()
	}
}

func lostLink() *Parts { return &Parts{Lost: func(err error) bool { return errors.Is(err, errLost) }} }

var errLost = errors.New("the link is lost")

// half gives n bytes and then loses the link.
func half(b []byte) io.Reader { return io.MultiReader(bytes.NewReader(b), failing{}) }

type failing struct{}

func (failing) Read([]byte) (int, error) { return 0, errLost }

func partFiles(t *testing.T, dir string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, ".mercurius-*.part"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// spec: brief/connections.md#докачка
func TestAPartIsContinuedOnlyForTheSameTargetSizeAndSum(t *testing.T) {
	p, root := policy(t)
	ctx := context.Background()
	data := []byte("0123456789")
	target := filepath.Join(root, "a")
	broken := func(ps *Parts) {
		t.Helper()
		in, err := ps.Prepare(ctx, p, target, "", 10, sum(data), true)
		if err != nil || in.Offset() != 0 {
			t.Fatalf("%v", err)
		}
		if _, err := in.Receive(ctx, half(data[:4])); !errors.Is(err, errLost) {
			t.Fatalf("%v", err)
		}
	}
	ps := lostLink()
	broken(ps)
	if len(partFiles(t, root)) != 1 {
		t.Fatal("the part is not kept")
	}
	other := []byte("9876543210")
	for name, try := range map[string]func() (*Incoming, error){
		"another path": func() (*Incoming, error) {
			return ps.Prepare(ctx, p, filepath.Join(root, "b"), "", 10, sum(data), true)
		},
		"another sum":  func() (*Incoming, error) { return ps.Prepare(ctx, p, target, "", 10, sum(other), true) },
		"another size": func() (*Incoming, error) { return ps.Prepare(ctx, p, target, "", 11, sum(data), true) },
	} {
		in, err := try()
		if err != nil || in.Offset() != 0 {
			t.Errorf("%s: %v", name, err)
			continue
		}
		in.Drop()
	}
	in, err := ps.Prepare(ctx, p, target, "", 10, sum(data), true)
	if err != nil || in.Offset() != 4 {
		t.Fatalf("offset %d %v", in.Offset(), err)
	}
	if n, err := in.Receive(ctx, bytes.NewReader(data[4:])); err != nil || n != 10 {
		t.Fatalf("%d %v", n, err)
	}
	if got, _ := os.ReadFile(target); string(got) != string(data) {
		t.Fatalf("%q", got)
	}
	if left := partFiles(t, root); len(left) != 0 {
		t.Fatalf("left %v", left)
	}
	// a wrong rest: nothing lands and nothing is kept
	broken(ps)
	in, _ = ps.Prepare(ctx, p, target, "", 10, sum(data), true)
	if _, err := in.Receive(ctx, strings.NewReader("XXXXXX")); err == nil {
		t.Fatal("a glued file landed")
	}
	if left := partFiles(t, root); len(left) != 0 {
		t.Fatalf("left %v", left)
	}
}

func TestAPartTouchedMeanwhileIsDropped(t *testing.T) {
	p, root := policy(t)
	ctx := context.Background()
	data := []byte("0123456789")
	target := filepath.Join(root, "a")
	secret := filepath.Join(root, "secret")
	if err := os.WriteFile(secret, []byte("9999"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, touch := range map[string]func(string) error{
		"cut":      func(f string) error { return os.Truncate(f, 2) },
		"longer":   func(f string) error { return os.WriteFile(f, []byte("012345"), 0o600) },
		"gone":     os.Remove,
		"a folder": func(f string) error { _ = os.Remove(f); return os.Mkdir(f, 0o755) },
		"a link":   func(f string) error { _ = os.Remove(f); return os.Symlink(secret, f) },
	} {
		ps := lostLink()
		in, err := ps.Prepare(ctx, p, target, "", 10, sum(data), true)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = in.Receive(ctx, half(data[:4]))
		left := partFiles(t, root)
		if len(left) != 1 {
			t.Fatalf("%s: %v", name, left)
		}
		if err := touch(left[0]); err != nil {
			if name == "a link" {
				_ = os.RemoveAll(left[0])
				continue // no right to make links here
			}
			t.Fatal(err)
		}
		in, err = ps.Prepare(ctx, p, target, "", 10, sum(data), true)
		if err != nil || in.Offset() != 0 {
			t.Errorf("%s: went on from %d %v", name, in.Offset(), err)
		}
		if _, err := in.Receive(ctx, bytes.NewReader(data)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if left := partFiles(t, root); len(left) != 0 {
			t.Errorf("%s: left %v", name, left)
		}
	}
	if got, _ := os.ReadFile(secret); string(got) != "9999" {
		t.Fatalf("the file behind the link changed: %q", got)
	}
}

func TestAResumedWriteChecksThePlaceAgain(t *testing.T) {
	ctx := context.Background()
	data := []byte("0123456789")
	for name, change := range map[string]func(p *shell.Policy, target string) (root string){
		"the folder is no longer allowed": func(p *shell.Policy, _ string) string { p.Files = []string{t.TempDir()}; return "" },
		"the file came and overwrite was not asked": func(_ *shell.Policy, target string) string {
			_ = os.WriteFile(target, []byte("x"), 0o600)
			return ""
		},
		"outside the folder of the grant": func(_ *shell.Policy, target string) string {
			other := filepath.Join(filepath.Dir(target), "other")
			_ = os.Mkdir(other, 0o755)
			return other
		},
	} {
		p, root := policy(t)
		target := filepath.Join(root, "a")
		ps := lostLink()
		in, err := ps.Prepare(ctx, p, target, "", 10, sum(data), false)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = in.Receive(ctx, half(data[:4]))
		limit := change(&p, target)
		var refusal *shell.Refused
		if _, err := ps.Prepare(ctx, p, target, limit, 10, sum(data), false); !errors.As(err, &refusal) {
			t.Errorf("%s: %v", name, err)
		}
		if left := partFiles(t, root); len(left) != 0 {
			t.Errorf("%s: left %v", name, left)
		}
	}
}

func TestPartsExpireAndAreNoMoreThanFour(t *testing.T) {
	p, root := policy(t)
	ctx := context.Background()
	data := []byte("0123456789")
	now := time.Now()
	ps := lostLink()
	ps.now = func() time.Time { return now }
	for i := 0; i < MaxParts+1; i++ {
		now = now.Add(time.Second)
		in, err := ps.Prepare(ctx, p, filepath.Join(root, "f"+string(rune('a'+i))), "", 10, sum(data), true)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = in.Receive(ctx, half(data[:4]))
	}
	if n := len(partFiles(t, root)); n != MaxParts {
		t.Fatalf("%d parts", n)
	}
	in, _ := ps.Prepare(ctx, p, filepath.Join(root, "fa"), "", 10, sum(data), true)
	if in.Offset() != 0 {
		t.Error("the oldest one was not the one that went")
	}
	in.Drop()
	now = now.Add(PartTTL)
	ps.Sweep()
	if n := len(partFiles(t, root)); n != 0 {
		t.Fatalf("%d parts after their time", n)
	}
}

func TestOpenAtGoesOnOnlyWithTheSameSum(t *testing.T) {
	p, root := policy(t)
	ctx := context.Background()
	path := filepath.Join(root, "a")
	data := []byte("0123456789")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		offset int64
		expect string
		want   string
	}{{4, sum(data), "456789"}, {4, sum([]byte("other")), "0123456789"}, {11, sum(data), "0123456789"}, {0, "", "0123456789"}, {10, sum(data), ""}} {
		o, err := OpenAt(ctx, p, path, 0, c.offset, c.expect)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := o.Send(ctx, &out); err != nil || out.String() != c.want || o.Size != 10 {
			t.Errorf("%+v: %q %v", c, out.String(), err)
		}
	}
	var refusal *shell.Refused
	if _, err := OpenAt(ctx, shell.Policy{Files: []string{t.TempDir()}}, path, 0, 4, sum(data)); !errors.As(err, &refusal) {
		t.Errorf("a file outside the allowed folders: %v", err)
	}
}
