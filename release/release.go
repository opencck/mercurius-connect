// Package release keeps the client up to date by a local command of the person: the server names the version and the
// SHA-256 of the binary for this system, the binary comes only from the releases of opencck/mercurius-connect on
// GitHub, and the file is replaced only after its sum matches. No update runs by itself.
//
// spec: brief/connections.md#автозапуск-обновление-и-подпись
package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

// Repository the binaries come from; the server cannot change it (Б44).
const Repository = "opencck/mercurius-connect"

var (
	versionForm = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)$`)
	sumForm     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Workflow that builds the releases: an attestation of any other workflow of the repository is not taken.
const Workflow = Repository + "/.github/workflows/release.yml"

// Offer is what the server named: a version and the hash of its binary for this system.
type Offer struct {
	Version string `json:"version"`
	Sha256  string `json:"sha256"`
}

// Valid — a version vX.Y.Z and a hex sum.
func (o Offer) Valid() bool {
	return versionForm.MatchString(o.Version) && sumForm.MatchString(o.Sha256)
}

// Newer — a is a later version than b; a version that does not parse is never newer.
func Newer(a, b string) bool {
	pa, pb := parse(a), parse(b)
	if pa == nil {
		return false
	}
	if pb == nil {
		return true
	}
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return false
}

func parse(v string) []int {
	m := versionForm.FindStringSubmatch(v)
	if m == nil {
		return nil
	}
	out := make([]int, 3)
	for i := range out {
		out[i], _ = strconv.Atoi(m[i+1])
	}
	return out
}

// Target is the name of the binary of this system: mercurius-connect-windows-amd64.exe.
func Target() string {
	name := fmt.Sprintf("mercurius-connect-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

// URL of a binary of a release.
func URL(version string) string {
	return fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", Repository, version, Target())
}

// Save keeps the offer of the server for the update command (only the person's own folder reads it).
func Save(dir string, o Offer) error {
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "release.json"), b, 0o600)
}

// Load is the last offer the server made.
func Load(dir string) (Offer, error) {
	var o Offer
	b, err := os.ReadFile(filepath.Join(dir, "release.json"))
	if err != nil {
		return o, errors.New("the agent has named no release yet: run the client once and try again")
	}
	if err := json.Unmarshal(b, &o); err != nil || !o.Valid() {
		return o, errors.New("release.json is broken: run the client once and try again")
	}
	return o, nil
}

// Update downloads the offered binary, checks its sum (and its attestation when gh is installed) and puts it in place of
// exe. current is the version running now; an older offer is refused unless force (Б45).
func Update(ctx context.Context, client *http.Client, exe, current string, o Offer, force bool, say func(string)) error {
	if !o.Valid() {
		return errors.New("the offer is not valid")
	}
	if !force && !Newer(o.Version, current) {
		return fmt.Errorf("%s is not newer than %s (use --force to install it anyway)", o.Version, current)
	}
	// a link (a package manager's) is followed: the program itself is replaced, not the link
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	dir := filepath.Dir(exe)
	tmp, err := os.CreateTemp(dir, ".mercurius-connect-update-*")
	if err != nil {
		return fmt.Errorf("cannot write next to %s: %w", exe, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	say("downloading " + URL(o.Version))
	if err := download(ctx, client, URL(o.Version), tmp, o.Sha256); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	say("SHA-256 matches the agent's release " + o.Version)
	if gh, err := exec.LookPath("gh"); err == nil && exec.CommandContext(ctx, gh, "auth", "status").Run() == nil {
		out, err := exec.CommandContext(ctx, gh, "attestation", "verify", tmpName, "--repo", Repository, "--signer-workflow", Workflow).CombinedOutput()
		if err != nil {
			return fmt.Errorf("the build attestation does not verify: %s", strings.TrimSpace(string(out)))
		}
		say("build attestation verified")
	} else {
		say("gh is not installed or not logged in: the build attestation is not checked (the SHA-256 is)")
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		return err
	}
	return replace(exe, tmpName)
}

func download(ctx context.Context, client *http.Client, url string, to io.Writer, want string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed: %s", resp.Status)
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(to, h), resp.Body); err != nil {
		return fmt.Errorf("download failed: %w", err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("the SHA-256 of the download (%s) is not the one the agent named: not installed", got)
	}
	return nil
}

// replace puts the new file in place; Windows cannot overwrite a running program, so the old one moves aside and
// goes at the next start (Cleanup).
func replace(exe, fresh string) error {
	if runtime.GOOS == "windows" {
		old := exe + ".old"
		if err := os.Remove(old); err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("the previous version still runs: start the client once and update again")
		}
		if err := os.Rename(exe, old); err != nil {
			return fmt.Errorf("cannot move the running client aside: %w", err)
		}
		if err := os.Rename(fresh, exe); err != nil {
			_ = os.Rename(old, exe)
			return fmt.Errorf("cannot put the new client in place: %w", err)
		}
		return nil
	}
	return os.Rename(fresh, exe)
}

// Cleanup removes what an update on Windows left aside; called once the new version has connected.
func Cleanup(exe string) {
	_ = os.Remove(exe + ".old")
}
