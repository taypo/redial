// Package gitsync keeps the sessions file in a git repository so several
// machines can share it. It runs the system git, so the user's ssh-agent,
// ssh config and credential helpers apply.
package gitsync

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/taypo/redial/internal/atomicfile"
)

// FileName is the sessions file's name inside the repository.
const FileName = "sessions"

// ErrConflict means the local and the remote file changed in ways git could
// not put together. The rebase is aborted and the local file is kept.
var ErrConflict = errors.New("conflict")

// ErrNotSetUp means there is no sync repository.
var ErrNotSetUp = errors.New("sync is not set up")

// Repo is a clone of the sync repository.
type Repo struct {
	Dir string // the clone
	// Batch makes git fail rather than ask for a password or a passphrase,
	// for runs in the background while the TUI owns the terminal.
	Batch bool
	// Lock, when set, is held around the steps that change the sessions file
	// in the clone, so they never race a redial saving it.
	Lock func() (unlock func(), err error)

	mu sync.Mutex
}

// File is the sessions file in the clone.
func (r *Repo) File() string { return filepath.Join(r.Dir, FileName) }

// Open returns the clone at dir, or ErrNotSetUp when there is none.
func Open(dir string) (*Repo, error) {
	if fi, err := os.Stat(filepath.Join(dir, ".git")); err != nil || !fi.IsDir() {
		return nil, ErrNotSetUp
	}
	r := &Repo{Dir: dir}
	if err := r.checkFile(); err != nil {
		return nil, err
	}
	return r, nil
}

// LinksTo reports whether link is a symbolic link to target, resolving a
// relative link from the link's own directory.
func LinksTo(link, target string) bool {
	dst, err := os.Readlink(link)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(dst) {
		dst = filepath.Join(filepath.Dir(link), dst)
	}
	return filepath.Clean(dst) == filepath.Clean(target)
}

// origin is the clone's origin URL as configured, before git's insteadOf
// rewriting, so it compares with what the user gave to sync init.
func (r *Repo) origin() (string, error) {
	out, err := r.git("config", "--get", "remote.origin.url")
	return strings.TrimSpace(out), err
}

// checkTree refuses a commit whose sessions entry is not a plain file.
func (r *Repo) checkTree(rev string) error {
	out, err := r.git("ls-tree", rev, "--", FileName)
	if err != nil {
		return err
	}
	if f := strings.Fields(out); len(f) > 0 && f[0] != "100644" && f[0] != "100755" {
		return fmt.Errorf("the remote's %s is not a regular file (mode %s); not pulling it", FileName, f[0])
	}
	return nil
}

// CheckClone is checkFile for the clone at dir, for a save to call before
// it writes through the sessions link.
func CheckClone(dir string) error { return (&Repo{Dir: dir}).checkFile() }

// checkFile makes sure the sessions file in the clone is a plain file (or
// missing), never a link a remote could point anywhere.
func (r *Repo) checkFile() error {
	fi, err := os.Lstat(r.File())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file; redial will not write through it", r.File())
	}
	return nil
}

// Verify checks that sessionsPath links to the clone's file and that the
// clone's origin is url, so a sync never works on a file redial does not use.
func (r *Repo) Verify(sessionsPath, url string) error {
	if !LinksTo(sessionsPath, r.File()) {
		return fmt.Errorf("%s no longer links to %s; run redial sync init %s again", sessionsPath, r.File(), url)
	}
	if got, err := r.origin(); err != nil || got != url {
		return fmt.Errorf("the clone in %s syncs with %q, but config.toml says %q; fix one of them", r.Dir, got, url)
	}
	return nil
}

// Error is a git command that failed, with what it printed.
type Error struct {
	Args   []string
	Output string
	Err    error
}

func (e *Error) Error() string {
	msg := firstLine(e.Output)
	if msg == "" {
		msg = e.Err.Error()
	}
	return "git " + e.Args[0] + ": " + msg
}

func (e *Error) Unwrap() error { return e.Err }

// firstLine picks the line of git's output that says what went wrong.
func firstLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "fatal:") || strings.HasPrefix(l, "error:") {
			return l
		}
	}
	for _, l := range lines {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

func (r *Repo) git(args ...string) (string, error) {
	return run(r.Dir, r.Batch, args...)
}

func run(dir string, batch bool, args ...string) (string, error) {
	gitArgs := args
	if batch {
		// Credential helpers that can ask (Git Credential Manager) must not.
		gitArgs = append([]string{"-c", "credential.interactive=never"}, args...)
	}
	cmd := exec.Command("git", gitArgs...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	if batch {
		// No prompt may reach the user while the TUI owns the terminal: ssh
		// fails instead of asking, askpass programs are replaced by one that
		// answers nothing, and git gets its own process group so it never
		// reads the terminal or gets its signals.
		if os.Getenv("GIT_SSH_COMMAND") == "" && os.Getenv("GIT_SSH") == "" && !hasSSHCommand(dir) {
			cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
		}
		cmd.Env = append(cmd.Env, "GIT_ASKPASS=true", "SSH_ASKPASS_REQUIRE=never", "GCM_INTERACTIVE=never")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	} else {
		cmd.Stdin = os.Stdin
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		return "", &Error{Args: args, Err: err}
	}
	if batch {
		track(cmd.Process.Pid, true)
		defer track(cmd.Process.Pid, false)
	}
	if err := cmd.Wait(); err != nil {
		return out.String(), &Error{Args: args, Output: out.String(), Err: err}
	}
	return out.String(), nil
}

var (
	runningMu sync.Mutex
	running   = map[int]bool{}
)

func track(pid int, on bool) {
	runningMu.Lock()
	defer runningMu.Unlock()
	if on {
		running[pid] = true
	} else {
		delete(running, pid)
	}
}

// Cancel stops the background git commands still running, with their
// children (ssh, credential helpers), for when redial exits.
func Cancel() {
	runningMu.Lock()
	defer runningMu.Unlock()
	for pid := range running {
		_ = syscall.Kill(-pid, syscall.SIGTERM)
	}
}

// hasSSHCommand reports whether git config sets core.sshCommand, which
// GIT_SSH_COMMAND would override.
func hasSSHCommand(dir string) bool {
	cmd := exec.Command("git", "config", "core.sshCommand")
	cmd.Dir = dir
	out, err := cmd.Output()
	return err == nil && strings.TrimSpace(string(out)) != ""
}

func (r *Repo) locked(f func() error) error {
	if r.Lock == nil {
		return f()
	}
	unlock, err := r.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	return f()
}

// lockRepo serializes redial processes working on the clone.
func (r *Repo) lockRepo() (func(), error) {
	f, err := os.OpenFile(filepath.Join(r.Dir, ".git", "redial.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// Result says what a sync did.
type Result struct {
	Committed bool // a local change was committed
	Pulled    bool // the sessions file changed from the remote
	Pushed    bool // local commits went to the remote
}

// Sync commits a change to the sessions file with message msg ("redial:
// update sessions" when empty), pulls with rebase and pushes. On a conflict
// it aborts the rebase, keeps the local file and returns ErrConflict.
//
// Locks are always taken in the same order, the clone's lock then the
// sessions file lock, so two redial processes never wait on each other.
func (r *Repo) Sync(msg string) (Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	unlock, err := r.lockRepo()
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	return r.syncLocked(msg)
}

// syncLocked is Sync for a caller that holds the clone's lock.
func (r *Repo) syncLocked(msg string) (Result, error) {
	var res Result
	if err := r.locked(func() error {
		var err error
		res.Committed, err = r.commit(msg)
		return err
	}); err != nil {
		return res, err
	}

	upstream := r.upstream()
	if upstream != "" {
		if _, err := r.git("fetch", "--quiet", "origin"); err != nil {
			return res, err
		}
		// Look at what would come in before it touches the working tree: a
		// sessions file the remote made a link (or a directory) is refused
		// here, so there is nothing to undo.
		if err := r.checkTree(upstream); err != nil {
			return res, err
		}
		if out, _ := r.git("status", "--porcelain", "--untracked-files=no"); strings.TrimSpace(out) != "" {
			// Only sessions is redial's; other tracked files the user
			// changed would block the rebase (redial never stashes them).
			return res, fmt.Errorf("the clone in %s has uncommitted changes to other files; commit or discard them", r.Dir)
		}
		if err := r.locked(func() error {
			// A save during the fetch is committed here, under the same lock
			// as the rebase, so the rebase never has to stash it.
			c, err := r.commit(msg)
			if err != nil {
				return err
			}
			res.Committed = res.Committed || c
			head, _ := r.git("rev-parse", "HEAD")
			before, _ := os.ReadFile(r.File())
			// --no-autostash: everything of ours is committed, and the user's
			// rebase.autoStash must not stash their other files under us.
			if _, err := r.git(append(r.identity(), "rebase", "--quiet", "--no-autostash", upstream)...); err != nil {
				// Only unmerged paths make a conflict; anything else (a git
				// that cannot run, a hook) is reported as it is.
				unmerged, _ := r.git("diff", "--name-only", "--diff-filter=U")
				_, _ = r.git("rebase", "--abort")
				if r.rebasing() || strings.TrimSpace(unmerged) == "" {
					return err
				}
				var ge *Error
				if errors.As(err, &ge) {
					return fmt.Errorf("%w: %s", ErrConflict, firstLine(ge.Output))
				}
				return fmt.Errorf("%w: %v", ErrConflict, err)
			}
			if err := r.checkFile(); err != nil {
				// checkTree should have caught it; never write through what
				// the remote put there. The rebase ran without a stash on a
				// clean tree, so going back to head loses nothing. If that
				// fails too the error says so, and CheckClone stops saves.
				if h := strings.TrimSpace(head); h != "" {
					if _, rerr := r.git("reset", "--quiet", "--hard", h); rerr != nil {
						return fmt.Errorf("%w; going back failed too: %v", err, rerr)
					}
				}
				return err
			}
			after, _ := os.ReadFile(r.File())
			res.Pulled = !bytes.Equal(before, after)
			return nil
		}); err != nil {
			return res, err
		}
	}

	if upstream == "" {
		if r.hasCommits() {
			if _, err := r.git("push", "--quiet", "-u", "origin", "HEAD"); err != nil {
				return res, err
			}
			res.Pushed = true
		}
	} else if r.ahead(upstream) {
		if _, err := r.git("push", "--quiet", "origin", "HEAD"); err != nil {
			return res, err
		}
		res.Pushed = true
	}
	return res, nil
}

// commit commits the sessions file when it differs from HEAD.
func (r *Repo) commit(msg string) (bool, error) {
	if _, err := os.Stat(r.File()); err != nil {
		return false, nil
	}
	out, err := r.git("status", "--porcelain", "--", FileName)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(out) == "" {
		return false, nil
	}
	if msg == "" {
		msg = "update sessions"
	}
	if _, err := r.git("add", "--", FileName); err != nil {
		return false, err
	}
	args := append(r.identity(), "commit", "--quiet", "--no-verify", "-m", "redial: "+msg, "--", FileName)
	if _, err := r.git(args...); err != nil {
		return false, err
	}
	return true, nil
}

// identity fills in what git config lacks of a committer identity, so a
// fresh machine can still commit and rebase. A configured name or email is
// kept.
func (r *Repo) identity() []string {
	var args []string
	if out, _ := r.git("config", "user.name"); strings.TrimSpace(out) == "" {
		args = append(args, "-c", "user.name=redial")
	}
	if out, _ := r.git("config", "user.email"); strings.TrimSpace(out) == "" {
		host, _ := os.Hostname()
		args = append(args, "-c", "user.email=redial@"+host)
	}
	return args
}

func (r *Repo) upstream() string {
	out, err := r.git("rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{upstream}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func (r *Repo) hasCommits() bool {
	_, err := r.git("rev-parse", "--verify", "--quiet", "HEAD")
	return err == nil
}

func (r *Repo) ahead(upstream string) bool {
	out, err := r.git("rev-list", "--count", upstream+"..HEAD")
	return err == nil && strings.TrimSpace(out) != "0"
}

func (r *Repo) rebasing() bool {
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(r.Dir, ".git", d)); err == nil {
			return true
		}
	}
	return false
}

// InitResult says what Init did.
type InitResult struct {
	Pushed bool   // the repository had no sessions file; the local one was pushed
	Backup string // the local file differed from the remote one and was kept here
}

// Init clones url into dir and makes sessionsPath a link to the sessions
// file in the clone. When the repository has no sessions file, the local one
// is committed and pushed. When both have one and they differ, the remote
// one wins and the local one is kept next to sessionsPath with a date suffix.
// lock, when set, is the sessions file lock; it is held from reading the
// local file until the link is in place, so no save in between is lost.
// commit, when set, runs just before the link is made (writing config.toml);
// if it fails, nothing is linked.
func Init(url, dir, sessionsPath string, lock func() (func(), error), commit func() error) (InitResult, error) {
	var res InitResult
	fresh := false
	if _, err := os.Stat(dir); err == nil {
		r, err := Open(dir)
		if errors.Is(err, ErrNotSetUp) {
			return res, fmt.Errorf("%s exists and is not a git clone; move it away first", dir)
		}
		if err != nil {
			return res, err
		}
		if got, _ := r.origin(); got != url {
			return res, fmt.Errorf("%s is a clone of %s; remove it to sync with %s", dir, got, url)
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			return res, err
		}
		// Clone next to dir and move it in place, so a failed or concurrent
		// init only ever removes its own clone.
		tmp, err := os.MkdirTemp(filepath.Dir(dir), filepath.Base(dir)+".clone-")
		if err != nil {
			return res, err
		}
		if _, err := run(filepath.Dir(dir), false, "clone", "--quiet", url, tmp); err != nil {
			_ = os.RemoveAll(tmp)
			return res, err
		}
		if err := os.Rename(tmp, dir); err != nil {
			_ = os.RemoveAll(tmp)
			return res, fmt.Errorf("%s appeared while cloning; run redial sync init again", dir)
		}
		fresh = true
	}
	r := &Repo{Dir: dir}
	fail := func(err error) (InitResult, error) {
		if fresh {
			_ = os.RemoveAll(dir)
		}
		return res, err
	}
	if err := r.checkFile(); err != nil {
		return fail(err)
	}

	// An unreadable sessions file stops init before anything happens, even
	// the sync of a clone that is already there; it is checked again below.
	if _, err := readLocal(sessionsPath, r.File()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fail(err)
	}

	// The same lock order as Sync: the clone's lock, then the sessions lock.
	unlockRepo, err := r.lockRepo()
	if err != nil {
		return fail(err)
	}
	defer unlockRepo()
	if !fresh {
		r.Lock = lock
		_, err := r.syncLocked("")
		r.Lock = nil
		if err != nil {
			return res, err
		}
	}
	if lock != nil {
		unlock, err := lock()
		if err != nil {
			return fail(err)
		}
		defer unlock()
	}
	local, localErr := readLocal(sessionsPath, r.File())
	remote, remoteErr := os.ReadFile(r.File())
	// Only a file that is not there may be treated as empty: one that
	// cannot be read could be the only copy of someone's hosts.
	if localErr != nil && !errors.Is(localErr, os.ErrNotExist) {
		return fail(localErr)
	}
	if remoteErr != nil && !errors.Is(remoteErr, os.ErrNotExist) {
		return fail(remoteErr)
	}
	switch {
	case remoteErr != nil:
		// Nothing in the repository yet: the local file becomes the first
		// version.
		if localErr != nil {
			local = nil
		}
		if err := atomicfile.Write(r.File(), local, 0o600); err != nil {
			return fail(err)
		}
		if _, err := r.syncLocked("add sessions"); err != nil {
			return fail(err)
		}
		res.Pushed = true
	case localErr == nil && !bytes.Equal(local, remote):
		res.Backup = sessionsPath + ".local-" + time.Now().Format("20060102-150405")
		if err := atomicfile.Write(res.Backup, local, 0o600); err != nil {
			return fail(err)
		}
	}
	if commit != nil {
		if err := commit(); err != nil {
			return fail(err)
		}
	}
	if err := link(r.File(), sessionsPath); err != nil {
		return fail(err)
	}
	return res, nil
}

// readLocal reads the sessions file unless it already is the clone's file.
func readLocal(sessionsPath, repoFile string) ([]byte, error) {
	if dst, err := filepath.EvalSymlinks(sessionsPath); err == nil {
		if same, _ := filepath.EvalSymlinks(repoFile); same == dst {
			return nil, os.ErrNotExist
		}
	}
	return os.ReadFile(sessionsPath)
}

// link replaces path with a symbolic link to target.
func link(target, path string) error {
	if dst, err := os.Readlink(path); err == nil && dst == target {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".redial-link"
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
