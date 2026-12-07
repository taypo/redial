package agentskill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func skillFS(body string) fstest.MapFS {
	return fstest.MapFS{
		"redial/SKILL.md":          {Data: []byte("---\nname: redial\nmetadata:\n  redial-version: \"{{VERSION}}\"\n---\n" + body)},
		"redial/references/cli.md": {Data: []byte("cli\n")},
	}
}

func setup(t *testing.T, body, version string) (home string, targets []Target, files map[string][]byte, manifest string) {
	t.Helper()
	home = t.TempDir()
	targets, err := Targets(home, nil)
	if err != nil {
		t.Fatal(err)
	}
	files, err = Files(skillFS(body), version)
	if err != nil {
		t.Fatal(err)
	}
	return home, targets, files, filepath.Join(home, "state", "agent.json")
}

func TestTargets(t *testing.T) {
	home := t.TempDir()
	ts, _ := Targets(home, nil)
	if len(ts) != 1 || ts[0].Dir != filepath.Join(home, ".agents", "skills", "redial") {
		t.Fatalf("without ~/.claude: %+v", ts)
	}
	os.Mkdir(filepath.Join(home, ".claude"), 0o700)
	ts, _ = Targets(home, nil)
	if len(ts) != 2 || ts[1].Agent != "claude-code" {
		t.Fatalf("with ~/.claude: %+v", ts)
	}
	ts, _ = Targets(home, []string{"codex", "cursor", "gemini-cli"})
	if len(ts) != 1 || ts[0].Agent != "universal" {
		t.Fatalf("aliases share one dir: %+v", ts)
	}
	if _, err := Targets(home, []string{"vim"}); err == nil {
		t.Fatal("unknown agent accepted")
	}
}

func TestInstallUpdateAndUserEdits(t *testing.T) {
	home, targets, files, man := setup(t, "v1 body\n", "1.0.0")
	reps, skipped, err := Install(targets, files, "1.0.0", man, false, false)
	if err != nil || skipped || reps[0].Action != "installed" {
		t.Fatalf("install: %+v %v %v", reps, skipped, err)
	}
	dir := targets[0].Dir
	if v := Version(dir); v != "1.0.0" {
		t.Errorf("version %q", v)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "references", "cli.md")); string(b) != "cli\n" {
		t.Errorf("reference %q", b)
	}

	reps, _, _ = Install(targets, files, "1.0.0", man, false, false)
	if reps[0].Action != "up to date" {
		t.Errorf("second install: %+v", reps)
	}

	// A new version replaces files redial wrote.
	files2, _ := Files(skillFS("v2 body\n"), "1.1.0")
	if c := Check(targets, files2, mustManifest(t, man)); c[0].State != StateOutdated {
		t.Errorf("state before upgrade: %+v", c)
	}
	reps, skipped, err = Install(targets, files2, "1.1.0", man, false, false)
	if err != nil || skipped || reps[0].Action != "updated" || Version(dir) != "1.1.0" {
		t.Fatalf("upgrade: %+v %v %v", reps, skipped, err)
	}

	// The user edits the skill: it is kept.
	skill := filepath.Join(dir, "SKILL.md")
	os.WriteFile(skill, []byte("my own notes\n"), 0o644)
	files3, _ := Files(skillFS("v3 body\n"), "1.2.0")
	reps, skipped, err = Install(targets, files3, "1.2.0", man, false, false)
	if err != nil || !skipped || reps[0].Action != "skipped" || len(reps[0].Modified) != 1 {
		t.Fatalf("edited: %+v %v %v", reps, skipped, err)
	}
	if b, _ := os.ReadFile(skill); string(b) != "my own notes\n" {
		t.Fatal("user edit overwritten")
	}
	// Dry run with force says what would happen and writes nothing.
	reps, _, _ = Install(targets, files3, "1.2.0", man, true, true)
	if reps[0].Action != "updated" {
		t.Errorf("dry run: %+v", reps)
	}
	if b, _ := os.ReadFile(skill); string(b) != "my own notes\n" {
		t.Fatal("dry run wrote")
	}
	reps, _, _ = Install(targets, files3, "1.2.0", man, false, true)
	if reps[0].Action != "updated" || Version(dir) != "1.2.0" {
		t.Errorf("force: %+v", reps)
	}
	_ = home
}

func TestInstallSkipsForeignSkill(t *testing.T) {
	_, targets, files, man := setup(t, "body\n", "1.0.0")
	dir := targets[0].Dir
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("someone else's\n"), 0o644)
	reps, skipped, _ := Install(targets, files, "1.0.0", man, false, false)
	if !skipped || reps[0].State != StateModified {
		t.Fatalf("foreign file: %+v", reps)
	}
}

func TestInstallRemovesDroppedFiles(t *testing.T) {
	_, targets, files, man := setup(t, "body\n", "1.0.0")
	Install(targets, files, "1.0.0", man, false, false)
	delete(files, "references/cli.md")
	if _, _, err := Install(targets, files, "1.0.0", man, false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(targets[0].Dir, "references", "cli.md")); !os.IsNotExist(err) {
		t.Errorf("dropped file still there: %v", err)
	}
}

func TestUninstall(t *testing.T) {
	home, _, files, man := setup(t, "body\n", "1.0.0")
	os.Mkdir(filepath.Join(home, ".claude"), 0o700)
	targets, _ := Targets(home, nil)
	if _, _, err := Install(targets, files, "1.0.0", man, false, false); err != nil {
		t.Fatal(err)
	}
	edited := filepath.Join(targets[1].Dir, "SKILL.md")
	os.WriteFile(edited, []byte("mine\n"), 0o644)
	removed, kept, err := Uninstall(man)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 3 || len(kept) != 1 || kept[0] != edited {
		t.Fatalf("removed %v kept %v", removed, kept)
	}
	if _, err := os.Stat(targets[0].Dir); !os.IsNotExist(err) {
		t.Error("universal skill dir left behind")
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills")); err != nil {
		t.Error("removed the skills dir itself")
	}
	if b, _ := os.ReadFile(edited); string(b) != "mine\n" {
		t.Error("edited file removed")
	}
	m := mustManifest(t, man)
	if len(m.Files) != 1 {
		t.Errorf("manifest after uninstall: %+v", m)
	}
}

func TestEmbeddedSkillIsValid(t *testing.T) {
	data, err := os.ReadFile("../../skills/redial/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	if !strings.HasPrefix(s, "---\nname: redial\n") {
		t.Error("frontmatter must start with name: redial (the directory name)")
	}
	front, _, ok := strings.Cut(strings.TrimPrefix(s, "---\n"), "\n---\n")
	if !ok {
		t.Fatal("no frontmatter end")
	}
	_, desc, _ := strings.Cut(front, "description:")
	desc, _, _ = strings.Cut(desc, "\nlicense:")
	if n := len(strings.Join(strings.Fields(strings.TrimPrefix(strings.TrimSpace(desc), ">-")), " ")); n == 0 || n > 1024 {
		t.Errorf("description is %d chars, want 1..1024", n)
	}
	if lines := strings.Count(s, "\n"); lines > 500 {
		t.Errorf("SKILL.md has %d lines, keep it under 500", lines)
	}
	for _, ref := range []string{"references/cli.md", "references/sessions-format.md", "references/install.md"} {
		if !strings.Contains(s, ref) {
			t.Errorf("SKILL.md does not point to %s", ref)
		}
		if _, err := os.Stat(filepath.Join("../../skills/redial", ref)); err != nil {
			t.Error(err)
		}
	}
}

func mustManifest(t *testing.T, p string) Manifest {
	t.Helper()
	m, err := LoadManifest(p)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestInstallDoesNotClaimForeignCopy(t *testing.T) {
	_, targets, files, man := setup(t, "body\n", "1.0.0")
	dir := targets[0].Dir
	// Another tool installed the very same files.
	for rel, data := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, data, 0o644)
	}
	reps, _, err := Install(targets, files, "1.0.0", man, false, false)
	if err != nil || reps[0].Action != "up to date" {
		t.Fatalf("%+v %v", reps, err)
	}
	if removed, _, _ := Uninstall(man); len(removed) != 0 {
		t.Fatalf("uninstall removed files redial did not write: %v", removed)
	}
	if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err != nil {
		t.Fatal("foreign skill deleted")
	}
}

func TestInstallNeverWritesThroughLinks(t *testing.T) {
	_, targets, files, man := setup(t, "body\n", "1.0.0")
	dir := targets[0].Dir
	outside := filepath.Join(t.TempDir(), "outside.md")
	os.WriteFile(outside, []byte("mine\n"), 0o644)
	os.MkdirAll(dir, 0o755)
	os.Symlink(outside, filepath.Join(dir, "SKILL.md"))
	reps, skipped, err := Install(targets, files, "1.0.0", man, false, false)
	if err != nil || !skipped || reps[0].State != StateModified {
		t.Fatalf("link not treated as modified: %+v %v %v", reps, skipped, err)
	}
	if _, _, err := Install(targets, files, "1.0.0", man, false, true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(outside); string(b) != "mine\n" {
		t.Fatal("--force wrote through the link")
	}
	if fi, _ := os.Lstat(filepath.Join(dir, "SKILL.md")); !fi.Mode().IsRegular() {
		t.Fatal("--force left the link")
	}

	// A linked skill directory is refused even with --force.
	_, targets2, files2, man2 := setup(t, "body\n", "1.0.0")
	realDir := t.TempDir()
	os.MkdirAll(filepath.Dir(targets2[0].Dir), 0o755)
	os.Symlink(realDir, targets2[0].Dir)
	if _, _, err := Install(targets2, files2, "1.0.0", man2, false, true); err == nil {
		t.Error("wrote into a linked skill directory")
	}
	if entries, _ := os.ReadDir(realDir); len(entries) != 0 {
		t.Error("files appeared behind the link")
	}
}

func TestUnreadableFileIsNotMissing(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	_, targets, files, man := setup(t, "body\n", "1.0.0")
	dir := targets[0].Dir
	os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, "SKILL.md")
	os.WriteFile(p, []byte("secret notes\n"), 0o000)
	reps, skipped, _ := Install(targets, files, "1.0.0", man, false, false)
	if !skipped || reps[0].State != StateModified {
		t.Fatalf("unreadable file not protected: %+v", reps)
	}
	os.Chmod(p, 0o600)
	if b, _ := os.ReadFile(p); string(b) != "secret notes\n" {
		t.Fatal("unreadable file overwritten")
	}
}

func TestLinkedSkillsDirIsLeftAlone(t *testing.T) {
	home, _, files, man := setup(t, "body\n", "1.0.0")
	dotfiles := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".agents"), 0o755)
	os.Symlink(dotfiles, filepath.Join(home, ".agents", "skills"))
	targets, _ := Targets(home, nil)
	if _, _, err := Install(targets, files, "1.0.0", man, false, true); err == nil {
		t.Fatal("installed through a linked skills directory")
	}
	if entries, _ := os.ReadDir(dotfiles); len(entries) != 0 {
		t.Fatal("files written behind the link")
	}
}

func TestPartialInstallIsRecorded(t *testing.T) {
	home, _, files, man := setup(t, "body\n", "1.0.0")
	os.Mkdir(filepath.Join(home, ".claude"), 0o700)
	targets, _ := Targets(home, nil)
	if os.Getuid() == 0 {
		t.Skip("root ignores permissions")
	}
	// The second target cannot be written: its directory is read-only.
	locked := filepath.Join(home, ".claude", "skills", "redial")
	os.MkdirAll(locked, 0o755)
	os.Chmod(locked, 0o500)
	defer os.Chmod(locked, 0o755)
	if _, _, err := Install(targets, files, "1.0.0", man, false, false); err == nil {
		t.Fatal("expected the second target to fail")
	}
	m := mustManifest(t, man)
	if len(m.Files) != len(files) {
		t.Fatalf("first target's files not recorded: %v", m.Files)
	}
	removed, _, err := Uninstall(man)
	if err != nil || len(removed) != len(files) {
		t.Fatalf("uninstall after partial install: %v %v", removed, err)
	}
}
