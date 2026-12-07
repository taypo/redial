package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/taypo/redial/internal/config"
	"github.com/taypo/redial/internal/gitsync"
	"github.com/taypo/redial/internal/paths"
	"github.com/taypo/redial/internal/session"
)

// openSync returns the sync repository, or nil when config.toml sets none.
func openSync(cfg config.Config) (*gitsync.Repo, error) {
	if cfg.Sync == "" {
		return nil, nil
	}
	r, err := gitsync.Open(paths.SyncDir())
	if err != nil {
		return nil, fmt.Errorf("config.toml syncs with %s, but %s is missing; run: redial sync init %s",
			cfg.Sync, tilde(paths.SyncDir()), cfg.Sync)
	}
	if err := r.Verify(paths.Sessions(), cfg.Sync); err != nil {
		return nil, err
	}
	r.Lock = func() (func(), error) { return session.Lock(paths.Sessions()) }
	return r, nil
}

// cloneCheck stops a save when the sessions file links into the sync clone
// and the file there is not a plain file (a link a remote could point
// anywhere): the atomic write would follow it.
func cloneCheck() error {
	if !gitsync.LinksTo(paths.Sessions(), filepath.Join(paths.SyncDir(), gitsync.FileName)) {
		return nil
	}
	if err := gitsync.CheckClone(paths.SyncDir()); err != nil {
		return fmt.Errorf("not saved: %w; fix the sync clone first", err)
	}
	return nil
}

// syncError explains a failed sync in a line.
func syncError(err error) string {
	if errors.Is(err, gitsync.ErrConflict) {
		return fmt.Sprintf("the remote changed the same lines; your file is kept. Resolve it in %s (git pull --rebase), then run redial sync",
			tilde(paths.SyncDir()))
	}
	return err.Error()
}

// syncCmd runs "redial sync [init <url>]".
func syncCmd(args []string, a *app) error {
	if len(args) > 0 && args[0] == "init" {
		if len(args) != 2 || strings.HasPrefix(args[1], "-") {
			return errors.New("sync: usage: redial sync init <git url>")
		}
		return syncInit(args[1], a)
	}
	if len(args) > 0 {
		return errors.New("sync: usage: redial sync [init <git url>]")
	}
	cfg, err := config.Load(paths.Config())
	if err != nil {
		return fmt.Errorf("%s: %w", paths.Config(), err)
	}
	r, err := openSync(cfg)
	if err != nil {
		return err
	}
	if r == nil {
		return errors.New("sync is not set up; run: redial sync init <git url> (a private repository)")
	}
	res, err := r.Sync("")
	if err != nil {
		return errors.New("sync: " + syncError(err))
	}
	var did []string
	if res.Committed {
		did = append(did, "committed local changes")
	}
	if res.Pulled {
		did = append(did, "pulled changes")
	}
	if res.Pushed {
		did = append(did, "pushed")
	}
	if len(did) == 0 {
		fmt.Fprintln(a.out, "Up to date with", cfg.Sync)
		return nil
	}
	s := strings.Join(did, ", ")
	fmt.Fprintln(a.out, strings.ToUpper(s[:1])+s[1:])
	return nil
}

func syncInit(url string, a *app) error {
	cfg, err := config.Load(paths.Config())
	if err != nil {
		return fmt.Errorf("%s: %w", paths.Config(), err)
	}
	if cfg.Sync != "" && cfg.Sync != url {
		return fmt.Errorf("sync: already syncing with %s; remove the sync line from %s and %s first",
			cfg.Sync, tilde(paths.Config()), tilde(paths.SyncDir()))
	}
	// Check now that config.toml can take the line, and write it at the
	// end from what the file holds then, so an edit made during the clone
	// is kept; the link is only made once the config is written.
	if _, err := config.PrepareSync(paths.Config(), url); err != nil {
		return errors.New("sync init: " + err.Error())
	}
	res, err := gitsync.Init(url, paths.SyncDir(), paths.Sessions(),
		func() (func(), error) { return session.Lock(paths.Sessions()) },
		func() error { return config.SetSync(paths.Config(), url) })
	if err != nil {
		return errors.New("sync init: " + err.Error())
	}
	if res.Pushed {
		fmt.Fprintln(a.out, "Pushed your sessions file to", url)
	} else {
		fmt.Fprintln(a.out, "Using the sessions file from", url)
	}
	if res.Backup != "" {
		fmt.Fprintln(a.out, "Your previous file differed and is kept at", tilde(res.Backup))
	}
	fmt.Fprintf(a.out, "%s now links to %s; redial pulls on start and pushes after every change.\n",
		tilde(paths.Sessions()), tilde(paths.SyncDir()+"/"+gitsync.FileName))
	return nil
}

// pull brings the sessions file up to date before a command changes it.
func (a *app) pull() {
	if a.sync == nil {
		return
	}
	if _, err := a.sync.Sync(""); err != nil {
		fmt.Fprintln(a.err, "redial: sync:", syncError(err))
	}
}

// push commits and pushes a change made by a command.
func (a *app) push(msg string) {
	if a.sync == nil {
		return
	}
	if _, err := a.sync.Sync(msg); err != nil {
		fmt.Fprintln(a.err, "redial: sync: saved here, not pushed:", syncError(err))
	}
}

func tilde(p string) string {
	if h := paths.Home(); strings.HasPrefix(p, h+"/") {
		return "~" + p[len(h):]
	}
	return p
}
