package ui

import (
	"errors"
	"path/filepath"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/taypo/redial/internal/gitsync"
)

// Syncer keeps the sessions file in a git repository; *gitsync.Repo is one.
type Syncer interface {
	Sync(msg string) (gitsync.Result, error)
	File() string
}

// syncDoneMsg reports the end of a background sync.
type syncDoneMsg struct {
	res    gitsync.Result
	err    error
	manual bool // started with the s key
}

type syncer struct {
	r       Syncer
	running int
	err     string // the last failure, shown until a sync works
	queued  bool
	msg     string // commit message for the queued sync
	// reloadPending: a pull changed the file while a dialog was open.
	reloadPending bool
	wg            sync.WaitGroup
}

// SetSync turns on sync: a pull at start, and a commit and push after every
// save, all in the background.
func (m *Model) SetSync(r Syncer) {
	m.sync = &syncer{r: r}
	m.queueSync("")
}

// Warn shows msg as an error in the status line.
func (m *Model) Warn(msg string) { m.fail(msg) }

// WaitSync waits up to d for background syncs, so a push started just before
// quitting can finish. It reports whether they finished.
func (m *Model) WaitSync(d time.Duration) bool {
	if m.sync == nil {
		return true
	}
	done := make(chan struct{})
	go func() { m.sync.wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func (m *Model) queueSync(msg string) {
	if m.sync == nil {
		return
	}
	m.sync.queued = true
	if msg != "" {
		m.sync.msg = msg
	}
}

func (m *Model) startSync(manual bool) tea.Cmd {
	s := m.sync
	msg := s.msg
	s.queued, s.msg = false, ""
	s.running++
	s.wg.Add(1)
	return func() tea.Msg {
		defer s.wg.Done()
		res, err := s.r.Sync(msg)
		return syncDoneMsg{res: res, err: err, manual: manual}
	}
}

func (m *Model) syncDone(msg syncDoneMsg) {
	s := m.sync
	s.running--
	// A pull can succeed and the push after it fail: show the pulled hosts
	// either way, then the error.
	pulled := msg.res.Pulled
	if pulled {
		if m.overlay != nil {
			// A form or dialog works on the tree it opened with; reload when
			// it closes. A save from it meanwhile is refused as changed on
			// disk, never written over the pulled change.
			s.reloadPending = true
		} else {
			m.reload()
			m.status, m.statusErr = "Synced: hosts updated from the remote", false
		}
	}
	if msg.err != nil {
		text := "Sync: " + msg.err.Error() + "; changes stay here and go out with the next sync"
		if errors.Is(msg.err, gitsync.ErrConflict) {
			text = "Sync conflict: the remote changed the same lines. Your file is kept; resolve it in " +
				tildePath(filepath.Dir(s.r.File())) + " (git pull --rebase), then press s"
		}
		if msg.manual || text != s.err {
			m.fail(text)
		}
		s.err = text
		return
	}
	failed := s.err != ""
	s.err = ""
	if pulled {
		return
	}
	if msg.manual || failed {
		m.status, m.statusErr = "Synced", false
	}
}

// syncBadge is the sync state for the header.
func (m *Model) syncBadge() string {
	switch {
	case m.sync == nil:
		return ""
	case m.sync.running > 0:
		return stDim.Render("⟳ syncing")
	case m.sync.err != "":
		return stErr.Render("⚠ not synced")
	default:
		return stDim.Render("✓ synced")
	}
}
