package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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
