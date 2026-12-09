package gitsync

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// sandbox keeps git away from the user's configuration and makes an empty
// bare repository to sync with.
func sandbox(t *testing.T) (remote string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	tmp := t.TempDir()
	global := filepath.Join(tmp, "gitconfig")
	// No identity, like a fresh machine or a CI runner: redial must commit
	// and rebase without one.
	if err := os.WriteFile(global, []byte("[init]\n\tdefaultBranch = main\n[user]\n\tname =\n\temail =\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", tmp)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, "xdg"))
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// Nothing from the caller's git environment may point at a real repo.
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_NAMESPACE", "GIT_CEILING_DIRECTORIES",
		"GIT_SSH_COMMAND", "GIT_ASKPASS"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	remote = filepath.Join(tmp, "remote.git")
	if out, err := exec.Command("git", "init", "--quiet", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	return remote
}

// machine is one computer: its config dir with the sessions file and its
// clone.
type machine struct {
	sessions string
	clone    string
}

func newMachine(t *testing.T, content string) machine {
	t.Helper()
	d := t.TempDir()
	m := machine{sessions: filepath.Join(d, "config", "sessions"), clone: filepath.Join(d, "data", "sync")}
	if content != "" {
		if err := os.MkdirAll(filepath.Dir(m.sessions), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(m.sessions, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func (m machine) read(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(m.sessions)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (m machine) write(t *testing.T, s string) {
	t.Helper()
	// Through the link, as redial's atomic write does.
	dst, err := filepath.EvalSymlinks(m.sessions)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (m machine) repo(t *testing.T) *Repo {
	t.Helper()
	r, err := Open(m.clone)
	if err != nil {
		t.Fatal(err)
	}
	r.Batch = true
	return r
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

const hostA = "Host web\n    HostName 10.0.0.1\n"

func TestInitEmptyRepoPushesLocalFile(t *testing.T) {
	remote := sandbox(t)
	a := newMachine(t, hostA)
	res, err := Init(remote, a.clone, a.sessions, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Pushed || res.Backup != "" {
		t.Errorf("result = %+v", res)
	}
	if dst, err := os.Readlink(a.sessions); err != nil || dst != filepath.Join(a.clone, FileName) {
		t.Errorf("sessions links to %q, %v", dst, err)
	}
	if got := a.read(t); got != hostA {
		t.Errorf("content = %q", got)
	}
	if got := gitOut(t, remote, "show", "HEAD:sessions"); got+"\n" != hostA {
		t.Errorf("remote has %q", got)
	}
	if got := gitOut(t, remote, "log", "-1", "--format=%s"); got != "redial: add sessions" {
		t.Errorf("commit message %q", got)
	}
	// Running it again changes nothing.
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := a.read(t); got != hostA {
		t.Errorf("after second init: %q", got)
	}
}

func TestInitWithoutLocalFile(t *testing.T) {
	remote := sandbox(t)
	a := newMachine(t, "")
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := a.read(t); got != "" {
		t.Errorf("content = %q", got)
	}
}

func TestInitKeepsDifferingLocalFile(t *testing.T) {
	remote := sandbox(t)
	a := newMachine(t, hostA)
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	other := "Host db\n    HostName 10.0.0.2\n"
	b := newMachine(t, other)
	res, err := Init(remote, b.clone, b.sessions, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Pushed || res.Backup == "" {
		t.Fatalf("result = %+v", res)
	}
	if got := b.read(t); got != hostA {
		t.Errorf("b has %q, want the remote file", got)
	}
	if kept, _ := os.ReadFile(res.Backup); string(kept) != other {
		t.Errorf("backup has %q", kept)
	}

	// Same content: no backup.
	c := newMachine(t, hostA)
	res, err = Init(remote, c.clone, c.sessions, nil, nil)
	if err != nil || res.Backup != "" {
		t.Errorf("identical file: %+v %v", res, err)
	}
}

func TestInitRefusesOtherClone(t *testing.T) {
	remote := sandbox(t)
	a := newMachine(t, hostA)
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "other.git")
	gitOut(t, ".", "init", "--quiet", "--bare", other)
	if _, err := Init(other, a.clone, a.sessions, nil, nil); err == nil {
		t.Error("init into a clone of another repository succeeded")
	}
	plain := filepath.Join(t.TempDir(), "plain")
	if err := os.MkdirAll(plain, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Init(remote, plain, a.sessions, nil, nil); err == nil {
		t.Error("init into a plain directory succeeded")
	}
}

func TestInitBadURLLeavesNothing(t *testing.T) {
	sandbox(t)
	a := newMachine(t, hostA)
	if _, err := Init(filepath.Join(t.TempDir(), "missing.git"), a.clone, a.sessions, nil, nil); err == nil {
		t.Fatal("init with a missing repository succeeded")
	}
	if _, err := os.Stat(a.clone); !os.IsNotExist(err) {
		t.Errorf("clone dir left behind: %v", err)
	}
	if fi, err := os.Lstat(a.sessions); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Errorf("sessions touched: %v", err)
	}
}

func TestSyncCarriesChangesBetweenMachines(t *testing.T) {
	remote := sandbox(t)
	a := newMachine(t, hostA)
	b := newMachine(t, "")
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Init(remote, b.clone, b.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}

	added := hostA + "\nHost db\n    HostName 10.0.0.2\n"
	a.write(t, added)
	res, err := a.repo(t).Sync("Added db")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Committed || !res.Pushed || res.Pulled {
		t.Errorf("a: %+v", res)
	}
	if got := gitOut(t, remote, "log", "-1", "--format=%s"); got != "redial: Added db" {
		t.Errorf("commit message %q", got)
	}

	res, err = b.repo(t).Sync("")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Pulled || res.Committed || res.Pushed {
		t.Errorf("b: %+v", res)
	}
	if got := b.read(t); got != added {
		t.Errorf("b has %q", got)
	}

	// Nothing to do.
	res, err = b.repo(t).Sync("")
	if err != nil || res != (Result{}) {
		t.Errorf("idle sync: %+v %v", res, err)
	}
}

func TestSyncRebasesIndependentChanges(t *testing.T) {
	remote := sandbox(t)
	base := "Host a\n    HostName 1\n\n\n\nHost b\n    HostName 2\n"
	a := newMachine(t, base)
	b := newMachine(t, "")
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Init(remote, b.clone, b.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	a.write(t, strings.Replace(base, "HostName 1", "HostName 11", 1))
	if _, err := a.repo(t).Sync("edit a"); err != nil {
		t.Fatal(err)
	}
	b.write(t, strings.Replace(base, "HostName 2", "HostName 22", 1))
	res, err := b.repo(t).Sync("edit b")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Committed || !res.Pulled || !res.Pushed {
		t.Errorf("b: %+v", res)
	}
	want := "Host a\n    HostName 11\n\n\n\nHost b\n    HostName 22\n"
	if got := b.read(t); got != want {
		t.Errorf("b has %q", got)
	}
	if _, err := a.repo(t).Sync(""); err != nil {
		t.Fatal(err)
	}
	if got := a.read(t); got != want {
		t.Errorf("a has %q", got)
	}
}

func TestSyncKeepsConfiguredIdentity(t *testing.T) {
	remote := sandbox(t)
	a := newMachine(t, hostA)
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, kv := range [][2]string{{"user.name", "Alice"}, {"user.email", "alice@example.com"}} {
		if out, err := exec.Command("git", "-C", a.clone, "config", kv[0], kv[1]).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	a.write(t, hostA+"\nHost c\n    HostName 3\n")
	if _, err := a.repo(t).Sync("edit"); err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command("git", "-C", a.clone, "log", "-1", "--format=%an <%ae>").Output()
	if got := strings.TrimSpace(string(out)); got != "Alice <alice@example.com>" {
		t.Errorf("author %q", got)
	}
}

func TestInitRefusesUnreadableSessions(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	remote := sandbox(t)
	a := newMachine(t, hostA)
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	b := newMachine(t, "Host only-here\n    HostName 9\n")
	if err := os.Chmod(b.sessions, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(b.sessions, 0o600)
	if _, err := Init(remote, b.clone, b.sessions, nil, nil); err == nil {
		t.Fatal("init went on with an unreadable sessions file")
	}
	fi, err := os.Lstat(b.sessions)
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("sessions was replaced: %v %v", fi, err)
	}
	os.Chmod(b.sessions, 0o600)
	if got := b.read(t); got != "Host only-here\n    HostName 9\n" {
		t.Errorf("sessions now %q", got)
	}
}

func TestSyncConflictKeepsLocalFile(t *testing.T) {
	remote := sandbox(t)
	a := newMachine(t, hostA)
	b := newMachine(t, "")
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Init(remote, b.clone, b.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	a.write(t, "Host web\n    HostName 10.0.0.9\n")
	if _, err := a.repo(t).Sync("a"); err != nil {
		t.Fatal(err)
	}
	mine := "Host web\n    HostName 10.0.0.7\n"
	b.write(t, mine)
	rb := b.repo(t)
	_, err := rb.Sync("b")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	if got := b.read(t); got != mine {
		t.Errorf("local file is %q, want it kept", got)
	}
	if rb.rebasing() {
		t.Error("rebase left in progress")
	}
	// Still a conflict next time, never a silent overwrite.
	if _, err := rb.Sync(""); !errors.Is(err, ErrConflict) {
		t.Errorf("second sync: %v", err)
	}
}

func TestSyncOfflineKeepsCommitAndPushesLater(t *testing.T) {
	remote := sandbox(t)
	a := newMachine(t, hostA)
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	away := remote + ".away"
	if err := os.Rename(remote, away); err != nil {
		t.Fatal(err)
	}
	changed := hostA + "\nHost x\n    HostName 1\n"
	a.write(t, changed)
	r := a.repo(t)
	if _, err := r.Sync("offline edit"); err == nil {
		t.Fatal("sync without the remote succeeded")
	}
	if err := os.Rename(away, remote); err != nil {
		t.Fatal(err)
	}
	res, err := r.Sync("")
	if err != nil {
		t.Fatal(err)
	}
	if res.Committed || !res.Pushed {
		t.Errorf("later sync: %+v", res)
	}
	if got := gitOut(t, remote, "log", "-1", "--format=%s"); got != "redial: offline edit" {
		t.Errorf("commit message %q", got)
	}
}

func TestSyncHoldsLockWhileChangingFile(t *testing.T) {
	remote := sandbox(t)
	a := newMachine(t, hostA)
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	a.write(t, hostA+"\n")
	r := a.repo(t)
	calls := 0
	r.Lock = func() (func(), error) { calls++; return func() {}, nil }
	if _, err := r.Sync(""); err != nil {
		t.Fatal(err)
	}
	if calls != 2 { // commit, then rebase
		t.Errorf("lock taken %d times", calls)
	}
}

func TestOpenWithoutClone(t *testing.T) {
	if _, err := Open(t.TempDir()); !errors.Is(err, ErrNotSetUp) {
		t.Errorf("err = %v", err)
	}
}

// pushFrom commits files into the remote from a scratch clone, as another
// tool or a hostile remote would.
func pushFrom(t *testing.T, remote string, change func(dir string)) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "w")
	gitOut(t, ".", "clone", "--quiet", remote, dir)
	change(dir)
	gitOut(t, dir, "add", "-A")
	gitOut(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--quiet", "-m", "other")
	gitOut(t, dir, "push", "--quiet", "origin", "HEAD")
}

func TestInitRefusesSymlinkedSessions(t *testing.T) {
	remote := sandbox(t)
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("precious\n"), 0o600)
	pushFrom(t, remote, func(dir string) {
		if err := os.Symlink(victim, filepath.Join(dir, FileName)); err != nil {
			t.Fatal(err)
		}
	})
	a := newMachine(t, hostA)
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err == nil {
		t.Fatal("init accepted a symlinked sessions file")
	}
	if fi, err := os.Lstat(a.sessions); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Error("local sessions file was replaced")
	}
	if _, err := os.Stat(a.clone); !os.IsNotExist(err) {
		t.Error("refused clone left behind")
	}
	if b, _ := os.ReadFile(victim); string(b) != "precious\n" {
		t.Error("victim changed")
	}
}

func TestSyncRefusesPulledSymlink(t *testing.T) {
	remote := sandbox(t)
	a := newMachine(t, hostA)
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("precious\n"), 0o600)
	pushFrom(t, remote, func(dir string) {
		os.Remove(filepath.Join(dir, FileName))
		if err := os.Symlink(victim, filepath.Join(dir, FileName)); err != nil {
			t.Fatal(err)
		}
	})
	r := a.repo(t)
	if _, err := r.Sync(""); err == nil {
		t.Fatal("sync accepted a symlinked sessions file")
	}
	if fi, err := os.Lstat(r.File()); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("clone file is not a regular file after the refusal: %v", err)
	}
	if got := a.read(t); got != hostA {
		t.Errorf("local content %q", got)
	}
	if _, err := Open(a.clone); err != nil {
		t.Errorf("clone unusable after refusal: %v", err)
	}
}

func TestSaveDuringFetchIsCommittedNotStashed(t *testing.T) {
	remote := sandbox(t)
	base := "Host a\n    HostName 1\n\n\n\nHost b\n    HostName 2\n"
	a := newMachine(t, base)
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	pushFrom(t, remote, func(dir string) {
		os.WriteFile(filepath.Join(dir, FileName), []byte(strings.Replace(base, "HostName 2", "HostName 22", 1)), 0o600)
	})
	r := a.repo(t)
	calls := 0
	r.Lock = func() (func(), error) {
		calls++
		if calls == 2 {
			// A save lands after the first commit, while fetch runs.
			a.write(t, strings.Replace(base, "HostName 1", "HostName 11", 1))
		}
		return func() {}, nil
	}
	res, err := r.Sync("")
	if err != nil {
		t.Fatal(err)
	}
	want := "Host a\n    HostName 11\n\n\n\nHost b\n    HostName 22\n"
	if got := a.read(t); got != want {
		t.Fatalf("file %q, want %q", got, want)
	}
	if !res.Committed || !res.Pushed || !res.Pulled {
		t.Errorf("result %+v", res)
	}
	if out := gitOut(t, r.Dir, "stash", "list"); out != "" {
		t.Errorf("left a stash: %s", out)
	}
}

func TestVerify(t *testing.T) {
	remote := sandbox(t)
	a := newMachine(t, hostA)
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	r := a.repo(t)
	if err := r.Verify(a.sessions, remote); err != nil {
		t.Fatalf("fresh setup: %v", err)
	}
	if err := r.Verify(a.sessions, remote+"x"); err == nil {
		t.Error("another url accepted")
	}
	os.Remove(a.sessions)
	os.WriteFile(a.sessions, []byte(hostA), 0o600)
	if err := r.Verify(a.sessions, remote); err == nil {
		t.Error("a plain sessions file accepted")
	}
}

func TestInitHoldsSessionsLock(t *testing.T) {
	remote := sandbox(t)
	a := newMachine(t, hostA)
	held := false
	if _, err := Init(remote, a.clone, a.sessions, func() (func(), error) {
		held = true
		return func() { held = false }, nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	if held {
		t.Error("lock not released")
	}
}

func TestSyncLeavesOtherFilesAlone(t *testing.T) {
	remote := sandbox(t)
	pushFrom(t, remote, func(dir string) {
		os.WriteFile(filepath.Join(dir, "README"), []byte("hosts\n"), 0o600)
		os.WriteFile(filepath.Join(dir, FileName), []byte(hostA), 0o600)
	})
	a := newMachine(t, hostA)
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	r := a.repo(t)
	gitOut(t, r.Dir, "config", "rebase.autoStash", "true")
	os.WriteFile(filepath.Join(r.Dir, "README"), []byte("my notes\n"), 0o600)
	pushFrom(t, remote, func(dir string) {
		os.WriteFile(filepath.Join(dir, FileName), []byte(hostA+"\nHost x\n    HostName 2\n"), 0o600)
	})
	if _, err := r.Sync(""); err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Fatalf("err = %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(r.Dir, "README")); string(b) != "my notes\n" {
		t.Fatalf("README touched: %q", b)
	}
	if out := gitOut(t, r.Dir, "stash", "list"); out != "" {
		t.Errorf("stashed: %s", out)
	}
}

func TestInitLinksOnlyAfterCommit(t *testing.T) {
	remote := sandbox(t)
	a := newMachine(t, hostA)
	if _, err := Init(remote, a.clone, a.sessions, nil, func() error { return errors.New("config is read-only") }); err == nil {
		t.Fatal("init succeeded although the config could not be written")
	}
	if fi, err := os.Lstat(a.sessions); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Error("sessions linked although the config was not written")
	}
	if got := a.read(t); got != hostA {
		t.Errorf("local file %q", got)
	}
}

func TestVerifyRelativeLinkAndInsteadOf(t *testing.T) {
	remote := sandbox(t)
	a := newMachine(t, hostA)
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	r := a.repo(t)
	rel, err := filepath.Rel(filepath.Dir(a.sessions), r.File())
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(a.sessions)
	os.Symlink(rel, a.sessions)
	if err := r.Verify(a.sessions, remote); err != nil {
		t.Errorf("relative link refused: %v", err)
	}
	// A shorthand rewritten by insteadOf still matches what was configured.
	gitOut(t, r.Dir, "config", "remote.origin.url", "hosts:x")
	gitOut(t, r.Dir, "config", "url."+remote+".insteadOf", "hosts:x")
	if err := r.Verify(a.sessions, "hosts:x"); err != nil {
		t.Errorf("insteadOf shorthand refused: %v", err)
	}
}

func TestInitUnreadableSessionsLeavesReusedCloneAlone(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	remote := sandbox(t)
	a := newMachine(t, hostA)
	if _, err := Init(remote, a.clone, a.sessions, nil, nil); err != nil {
		t.Fatal(err)
	}
	// b has a clone already, with a commit not pushed yet.
	b := newMachine(t, "")
	if out, err := exec.Command("git", "clone", "--quiet", remote, b.clone).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	os.WriteFile(filepath.Join(b.clone, FileName), []byte(hostA+"\nHost local\n    HostName 7\n"), 0o600)
	if out, err := exec.Command("git", "-C", b.clone, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qam", "local").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	os.MkdirAll(filepath.Dir(b.sessions), 0o700)
	os.WriteFile(b.sessions, []byte("Host mine\n"), 0)
	defer os.Chmod(b.sessions, 0o600)
	if _, err := Init(remote, b.clone, b.sessions, nil, nil); err == nil {
		t.Fatal("init went on with an unreadable sessions file")
	}
	out, _ := exec.Command("git", "-C", b.clone, "status", "-sb").Output()
	if !strings.Contains(string(out), "ahead 1") {
		t.Fatalf("the reused clone was synced: %s", out)
	}
}
