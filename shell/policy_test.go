package shell

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestCheckDirTakesOnlyAnExistingLocalFolder(t *testing.T) {
	dir := t.TempDir()
	if _, err := CheckDir(dir); err != nil {
		t.Fatalf("a real folder: %v", err)
	}
	file := filepath.Join(dir, "f.txt")
	_ = os.WriteFile(file, []byte("x"), 0o600)
	for _, bad := range []string{"", "relative/dir", filepath.Join(dir, "missing"), file, `\\host\share`, "//host/share", strings.Repeat("a", 1025)} {
		if _, err := CheckDir(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestCleanProjectsDropsWhatIsNotAFolderOfAProject(t *testing.T) {
	good := t.TempDir()
	p := Policy{Projects: map[string]string{
		"12":    good,
		"x1":    good,
		"7":     "relative",
		"8":     `\\host\share`,
		"9":     filepath.Join(good, "missing"),
		"":      good,
		"0042":  good,
		"12345": good,
	}}
	notes := p.CleanProjects()
	if len(p.Projects) != 2 || p.Projects["12"] != good || p.Projects["12345"] != good {
		t.Fatalf("kept %v", p.Projects)
	}
	if len(notes) != 6 {
		t.Fatalf("notes %v", notes)
	}
	for _, n := range notes {
		if !strings.HasPrefix(n, "policy.json: project") {
			t.Errorf("note %q", n)
		}
	}
}

func TestCleanProjectsKeepsAtMostAHundred(t *testing.T) {
	good := t.TempDir()
	p := Policy{Projects: map[string]string{}}
	for i := range MaxProjects + 5 {
		p.Projects[strconv.Itoa(i+1)] = good
	}
	notes := p.CleanProjects()
	if len(p.Projects) != MaxProjects || len(notes) != 5 {
		t.Fatalf("kept %d, notes %d", len(p.Projects), len(notes))
	}
}

func TestEffectiveAddsProjectsAndTheWorkingFolder(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "cwd")
	project := filepath.Join(root, "project")
	work := filepath.Join(root, "work")
	for _, d := range []string{cwd, project, work} {
		_ = os.Mkdir(d, 0o700)
	}
	p := Policy{Cwd: []string{cwd}, Files: []string{cwd}, Projects: map[string]string{"3": project}}
	eff, notes := p.Effective(work)
	if len(eff.Cwd) != 2 || eff.Cwd[1] != project {
		t.Fatalf("cwd %v", eff.Cwd)
	}
	if len(eff.Files) != 3 || eff.Files[1] != project || eff.Files[2] != work {
		t.Fatalf("files %v", eff.Files)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], work) {
		t.Fatalf("notes %v", notes)
	}
	if len(p.Cwd) != 1 || len(p.Files) != 1 {
		t.Fatal("the policy read from the file changed")
	}
	if _, err := eff.folder(&project); err != nil {
		t.Fatalf("a project folder is a starting folder: %v", err)
	}

	// any starting folder stays any; the home stays a files folder next to what is added
	open := Policy{Projects: map[string]string{"3": project}}
	eff, _ = open.Effective(project)
	if len(eff.Cwd) != 0 {
		t.Fatalf("an open policy got limits: %v", eff.Cwd)
	}
	home, _ := os.UserHomeDir()
	if within([]string{home}, project) {
		t.Skip("the temporary folder is inside the home")
	}
	if len(eff.Files) != 2 || eff.Files[0] != home || eff.Files[1] != project {
		t.Fatalf("files %v", eff.Files)
	}

	// a working folder already inside a files folder is not added
	inside := Policy{Files: []string{root}}
	eff, notes = inside.Effective(work)
	if len(eff.Files) != 1 || len(notes) != 0 {
		t.Fatalf("files %v notes %v", eff.Files, notes)
	}
}
