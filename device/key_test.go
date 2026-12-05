package device

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestKeyFile(t *testing.T) {
	k, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "sub", "device.key")
	if err := k.Save(path); err != nil {
		t.Fatal(err)
	}
	back, err := LoadKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if back.Fingerprint() != k.Fingerprint() {
		t.Fatalf("fingerprint changed: %s vs %s", back.Fingerprint(), k.Fingerprint())
	}
	if !strings.HasPrefix(k.Fingerprint(), "SHA256:") || len(k.Fingerprint()) != 7+64 {
		t.Fatalf("fingerprint form: %s", k.Fingerprint())
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("key file mode %v", st.Mode().Perm())
		}
	}
}

func TestSignVerify(t *testing.T) {
	k, _ := GenerateKey()
	sig, err := k.Sign("data")
	if err != nil {
		t.Fatal(err)
	}
	if !Verify(k.PublicPEM(), "data", sig) {
		t.Fatal("own signature rejected")
	}
	if Verify(k.PublicPEM(), "datA", sig) {
		t.Fatal("signature over other data accepted")
	}
	other, _ := GenerateKey()
	if Verify(other.PublicPEM(), "data", sig) {
		t.Fatal("signature accepted under another key")
	}
	if Verify("not a key", "data", sig) || Verify(k.PublicPEM(), "data", "%%%") {
		t.Fatal("garbage accepted")
	}
}

func TestAudience(t *testing.T) {
	cases := map[string]string{
		"wss://Host.Example:443/x": "https://host.example",
		"ws://a:8080":              "http://a:8080",
		"https://a":                "https://a",
		"http://a:80/":             "http://a",
		"https://a:8443":           "https://a:8443",
		"no host":                  "",
	}
	for in, want := range cases {
		if got := Audience(in); got != want {
			t.Errorf("Audience(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAudienceIPv6(t *testing.T) {
	cases := map[string]string{
		"https://[::1]:8443/x": "https://[::1]:8443",
		"wss://[FE80::1]":      "https://[fe80::1]",
		"http://[::1]:80":      "http://[::1]",
	}
	for in, want := range cases {
		if got := Audience(in); got != want {
			t.Errorf("Audience(%q) = %q, want %q", in, got, want)
		}
	}
}
