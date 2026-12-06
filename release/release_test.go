package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewerComparesVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"v1.2.0", "v1.1.9", true}, {"v1.10.0", "v1.9.0", true}, {"v1.2.0", "v1.2.0", false},
		{"v1.0.0", "v2.0.0", false}, {"v1.0.0", "dev", true}, {"junk", "v1.0.0", false},
	}
	for _, c := range cases {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%s, %s) = %v", c.a, c.b, got)
		}
	}
}

// fakeGitHub serves body for any path, as the release download would.
func fakeGitHub(t *testing.T, body []byte) *http.Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
	t.Cleanup(srv.Close)
	c := srv.Client()
	c.Transport = rewrite{srv.URL, srv.Client().Transport}
	return c
}

type rewrite struct {
	to string
	rt http.RoundTripper
}

func (r rewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	u := *req.URL
	target, _ := http.NewRequest(req.Method, r.to+u.Path, nil)
	return r.rt.RoundTrip(target.WithContext(req.Context()))
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func exe(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "mercurius-connect")
	if err := os.WriteFile(p, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAnUpdateWithTheNamedSumReplacesTheFile(t *testing.T) {
	t.Setenv("PATH", "") // no gh: only the sum is checked
	fresh := []byte("new binary")
	p := exe(t)
	err := Update(context.Background(), fakeGitHub(t, fresh), p, "v1.0.0", Offer{Version: "v1.1.0", Sha256: sum(fresh)}, false, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); string(got) != "new binary" {
		t.Fatalf("the file is %q", got)
	}
}

func TestASubstitutedBinaryIsRefused(t *testing.T) {
	t.Setenv("PATH", "")
	p := exe(t)
	err := Update(context.Background(), fakeGitHub(t, []byte("evil")), p, "v1.0.0", Offer{Version: "v1.1.0", Sha256: sum([]byte("genuine"))}, false, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("a wrong binary was not refused: %v", err)
	}
	if got, _ := os.ReadFile(p); string(got) != "old" {
		t.Fatal("the running client was touched")
	}
}

func TestAnOlderReleaseNeedsForce(t *testing.T) {
	t.Setenv("PATH", "")
	fresh := []byte("old release")
	p := exe(t)
	o := Offer{Version: "v0.9.0", Sha256: sum(fresh)}
	if err := Update(context.Background(), fakeGitHub(t, fresh), p, "v1.0.0", o, false, func(string) {}); err == nil {
		t.Fatal("a downgrade went without --force")
	}
	if err := Update(context.Background(), fakeGitHub(t, fresh), p, "v1.0.0", o, true, func(string) {}); err != nil {
		t.Fatal(err)
	}
}

func TestTheOfferIsKeptForTheUpdateCommand(t *testing.T) {
	dir := t.TempDir()
	o := Offer{Version: "v1.2.3", Sha256: strings.Repeat("a", 64)}
	if err := Save(dir, o); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil || got != o {
		t.Fatalf("%v %v", got, err)
	}
}
