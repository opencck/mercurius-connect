package files

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func skill(t *testing.T, root, name, body string) string {
	t.Helper()
	dir := filepath.Join(root, ".mercurius", "skills", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestSkillsListsTheFoldersWithASkillFile(t *testing.T) {
	p, root := policy(t)
	dir := skill(t, root, "deploy", "---\nname: deploy\n---\nbody")
	if err := os.MkdirAll(filepath.Join(dir, "references", "deep"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "references", "a.md"), []byte("a"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "references", "deep", "b.md"), []byte("b"), 0o600)
	_ = os.MkdirAll(filepath.Join(dir, "node_modules"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "node_modules", "x.js"), []byte("x"), 0o600)
	skill(t, root, "Bad Name", "x")
	_ = os.MkdirAll(filepath.Join(root, ".mercurius", "skills", "empty"), 0o700)
	list, cut, err := Skills(context.Background(), p, root)
	if err != nil || cut {
		t.Fatalf("%v %v", err, cut)
	}
	if len(list) != 1 || list[0].Name != "deploy" || list[0].Sha256 != sum([]byte("---\nname: deploy\n---\nbody")) || list[0].Files != 3 {
		t.Fatalf("%+v", list)
	}
}

func TestSkillsHasNoFolderOfSkills(t *testing.T) {
	p, root := policy(t)
	list, cut, err := Skills(context.Background(), p, root)
	if err != nil || cut || len(list) != 0 || list == nil {
		t.Fatalf("%v %v %v", list, cut, err)
	}
}

func TestSkillsLeavesOutABigFileAndCutsAtTheLimit(t *testing.T) {
	p, root := policy(t)
	skill(t, root, "big", strings.Repeat("x", MaxSkillBytes+1))
	for i := 0; i < MaxSkills+2; i++ {
		skill(t, root, fmt.Sprintf("s%02d", i), "x")
	}
	list, cut, err := Skills(context.Background(), p, root)
	if err != nil || !cut || len(list) != MaxSkills {
		t.Fatalf("%d %v %v", len(list), cut, err)
	}
	for _, s := range list {
		if s.Name == "big" {
			t.Fatal("a SKILL.md over the limit is listed")
		}
	}
}

func TestSkillsRefusesAFolderOutsideTheFiles(t *testing.T) {
	p, _ := policy(t)
	other := t.TempDir()
	if _, _, err := Skills(context.Background(), p, other); err == nil {
		t.Fatal("a folder outside the files folders was listed")
	}
	if _, _, err := Skills(context.Background(), p, "relative"); err == nil {
		t.Fatal("a relative folder was listed")
	}
}

func TestSkillsDoesNotFollowLinks(t *testing.T) {
	p, root := policy(t)
	outside := t.TempDir()
	skill(t, outside, "evil", "x")
	if err := os.MkdirAll(filepath.Join(root, ".mercurius"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, ".mercurius", "skills"), filepath.Join(root, ".mercurius", "skills")); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	if list, _, err := Skills(context.Background(), p, root); err != nil || len(list) != 0 {
		t.Fatalf("the skills folder behind a link was read: %+v %v", list, err)
	}
	other := t.TempDir()
	skill(t, other, "plain", "x")
	if err := os.Symlink(filepath.Join(outside, ".mercurius", "skills", "evil"), filepath.Join(other, ".mercurius", "skills", "link")); err != nil {
		t.Fatal(err)
	}
	p.Files = append(p.Files, other)
	list, _, err := Skills(context.Background(), p, other)
	if err != nil || len(list) != 1 || list[0].Name != "plain" {
		t.Fatalf("a skill folder behind a link was read: %+v %v", list, err)
	}
}

func TestSkillsPrintChangesWithTheSkillFile(t *testing.T) {
	_, root := policy(t)
	empty := SkillsPrint(root)
	dir := skill(t, root, "deploy", "one")
	first := SkillsPrint(root)
	if first == empty {
		t.Fatal("a new skill does not change the print")
	}
	if SkillsPrint(root) != first {
		t.Fatal("the print changes by itself")
	}
	later := time.Now().Add(2 * time.Second)
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("two!"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(filepath.Join(dir, "SKILL.md"), later, later)
	if SkillsPrint(root) == first {
		t.Fatal("an edited SKILL.md does not change the print")
	}
}
