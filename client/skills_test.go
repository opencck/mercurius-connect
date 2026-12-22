package client

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opencck/mercurius-connect/protocol"
	"github.com/opencck/mercurius-connect/shell"
)

func skillIn(t *testing.T, root, name string) {
	t.Helper()
	dir := filepath.Join(root, ".mercurius", "skills", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+name+"\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSkillsListAnswersOnlyTheKnownFolders(t *testing.T) {
	work, project, other := t.TempDir(), t.TempDir(), t.TempDir()
	skillIn(t, work, "deploy")
	skillIn(t, project, "build")
	skillIn(t, other, "evil")
	ex := NewExec(shell.Policy{Files: []string{work, project, other}, Projects: map[string]string{"7": project}}, nil)
	ex.Work = work
	ask := func(dir string) (map[string]any, error) {
		raw, _ := json.Marshal(map[string]string{"dir": dir})
		got, err := ex.skillsList(context.Background(), raw)
		if err != nil {
			return nil, err
		}
		b, _ := json.Marshal(got)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return out, nil
	}
	for dir, name := range map[string]string{work: "deploy", project: "build"} {
		got, err := ask(dir)
		if err != nil {
			t.Fatal(err)
		}
		list := got["skills"].([]any)
		if len(list) != 1 || list[0].(map[string]any)["name"] != name {
			t.Fatalf("%v", got)
		}
	}
	var rpc *protocol.RPCError
	if _, err := ask(other); !errors.As(err, &rpc) || rpc.Code != CodeRefused {
		t.Fatalf("a folder that is neither the working folder nor a project's was listed: %v", err)
	}
	ex.SetPaused(true)
	if _, err := ask(work); !errors.As(err, &rpc) || rpc.Code != CodeRefused {
		t.Fatalf("listed while paused: %v", err)
	}
}

func TestSkillsCapabilityIsNamed(t *testing.T) {
	caps := NewExec(shell.Policy{}, nil).Capabilities()
	for _, c := range caps {
		if c == "skills" {
			return
		}
	}
	t.Fatalf("%v", caps)
}

// spec: brief/skills-mcp.md#согласие-и-проверка — the switch of the person: skills off, nothing named, nothing listed
func TestSkillsTurnedOffAreNeitherNamedNorListed(t *testing.T) {
	work := t.TempDir()
	skillIn(t, work, "deploy")
	ex := NewExec(shell.Policy{Files: []string{work}}, nil)
	ex.Work = work
	ex.NoSkills = true
	for _, c := range ex.Capabilities() {
		if c == "skills" {
			t.Fatal("skills named while turned off")
		}
	}
	raw, _ := json.Marshal(map[string]string{"dir": work})
	var rpc *protocol.RPCError
	if _, err := ex.skillsList(context.Background(), raw); !errors.As(err, &rpc) || rpc.Code != CodeRefused {
		t.Fatalf("listed while turned off: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var told atomic.Int32
	done := make(chan struct{})
	go func() {
		ex.watchSkills(ctx, 10*time.Millisecond, func(string) { told.Add(1) })
		close(done)
	}()
	skillIn(t, work, "build")
	select {
	case <-done:
	case <-time.After(150 * time.Millisecond):
		t.Fatal("the folders are watched while skills are turned off")
	}
	if told.Load() != 0 {
		t.Fatal("told while turned off")
	}
	if !ex.WithPolicy(shell.Policy{Files: []string{work}}).NoSkills {
		t.Fatal("a reload of the policy turned the skills back on")
	}
}

func TestWatchSkillsTellsAChangedFolder(t *testing.T) {
	work := t.TempDir()
	ex := NewExec(shell.Policy{Files: []string{work}}, nil)
	ex.Work = work
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var told atomic.Int32
	go ex.watchSkills(ctx, 10*time.Millisecond, func(dir string) {
		if dir == work {
			told.Add(1)
		}
	})
	time.Sleep(50 * time.Millisecond)
	if told.Load() != 0 {
		t.Fatal("told without a change")
	}
	skillIn(t, work, "deploy")
	deadline := time.Now().Add(2 * time.Second)
	for told.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if told.Load() != 1 {
		t.Fatalf("told %d times", told.Load())
	}
	ex.SetPaused(true)
	skillIn(t, work, "build")
	time.Sleep(60 * time.Millisecond)
	if told.Load() != 1 {
		t.Fatal("told while paused")
	}
	ex.SetPaused(false)
	deadline = time.Now().Add(2 * time.Second)
	for told.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if told.Load() < 2 {
		t.Fatal("not told after the pause")
	}
}
