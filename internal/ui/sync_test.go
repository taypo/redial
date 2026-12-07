package ui

import (
	"errors"
	"os"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/taypo/redial/internal/gitsync"
	"github.com/taypo/redial/internal/state"
)

type fakeSync struct {
	msgs []string
	res  gitsync.Result
	err  error
	// change, when set, is written to the sessions file during the sync, as
	// a pull would.
	change string
	path   string
}

func (f *fakeSync) Sync(msg string) (gitsync.Result, error) {
	f.msgs = append(f.msgs, msg)
	if f.change != "" {
		os.WriteFile(f.path, []byte(f.change), 0o600)
	}
	return f.res, f.err
}

func (f *fakeSync) File() string { return "/tmp/redial-sync/sessions" }

// drain runs cmd and feeds what it returns back to the model, the way the
// Bubble Tea runtime would, and returns the messages seen.
func drain(m *Model, cmd tea.Cmd) []tea.Msg {
	var seen []tea.Msg
	queue := []tea.Cmd{cmd}
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		msg := c()
		if b, ok := msg.(tea.BatchMsg); ok {
			queue = append(queue, b...)
			continue
		}
		if _, ok := msg.(syncDoneMsg); !ok {
			continue // only sync results matter here
		}
		seen = append(seen, msg)
		_, next := m.Update(msg)
		queue = append(queue, next)
	}
	return seen
}

func TestSyncPullsOnStartAndReloads(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "home/mini"})
	f := &fakeSync{res: gitsync.Result{Pulled: true}, path: m.s.Path,
		change: sessionsFile + "\nHost home/new\n\tHostName 10.1.1.1\n"}
	m.SetSync(f)
	if got := drain(m, m.Init()); len(got) != 1 {
		t.Fatalf("start: %d syncs", len(got))
	}
	if len(f.msgs) != 1 || f.msgs[0] != "" {
		t.Errorf("sync messages %q", f.msgs)
	}
	if m.s.Find("home/new") == nil {
		t.Error("tree not reloaded after the pull")
	}
	if n := m.current(); n == nil || n.Path() != "home/mini" {
		t.Error("selection lost on reload")
	}
	if !strings.Contains(ansi.Strip(m.render()), "✓ synced") {
		t.Error("header lacks the sync state")
	}
}

func TestSyncAfterSave(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work/azure/ci-1"})
	f := &fakeSync{}
	m.SetSync(f)
	drain(m, m.Init())
	_, cmd := m.Update(key("J")) // move, no status message
	if got := drain(m, cmd); len(got) != 1 {
		t.Fatalf("%d syncs after a save", len(got))
	}
	if got := f.msgs[len(f.msgs)-1]; got != "Moved work/azure/ci-1" {
		t.Errorf("commit message %q", got)
	}
}

func TestSyncFailureShowsOnceAndBadge(t *testing.T) {
	m, _ := newModel(t, state.State{})
	f := &fakeSync{err: errors.New("git fetch: could not resolve host")}
	m.SetSync(f)
	drain(m, m.Init())
	if !m.statusErr || !strings.Contains(m.status, "could not resolve host") {
		t.Fatalf("status %q", m.status)
	}
	if !strings.Contains(ansi.Strip(m.render()), "not synced") {
		t.Error("header lacks the failure")
	}
	// The same failure again does not take over the status line.
	m.status, m.statusErr = "Saved x", false
	m.queueSync("Saved x")
	drain(m, m.startSync(false))
	if m.status != "Saved x" {
		t.Errorf("repeated failure replaced status: %q", m.status)
	}
	// It works again.
	f.err = nil
	_, cmd := m.Update(key("s"))
	drain(m, cmd)
	if m.statusErr || m.status != "Synced" || m.sync.err != "" {
		t.Errorf("after recovery: %q %v %q", m.status, m.statusErr, m.sync.err)
	}
}

func TestSyncConflictMessage(t *testing.T) {
	m, _ := newModel(t, state.State{})
	m.SetSync(&fakeSync{err: gitsync.ErrConflict})
	drain(m, m.Init())
	if !strings.Contains(m.status, "conflict") || !strings.Contains(m.status, "/tmp/redial-sync") {
		t.Errorf("status %q", m.status)
	}
}

func TestSyncKeyWithoutSetup(t *testing.T) {
	m, _ := newModel(t, state.State{})
	press(m, "s")
	if !m.statusErr || !strings.Contains(m.status, "redial sync init") {
		t.Errorf("status %q", m.status)
	}
}

func TestPullWhileSearchingUpdatesMatches(t *testing.T) {
	m, _ := newModel(t, state.State{})
	f := &fakeSync{res: gitsync.Result{Pulled: true}, path: m.s.Path,
		change: strings.Replace(sessionsFile, "192.0.2.34", "198.51.100.78", 1)}
	m.SetSync(f)
	m.startSearch("vps")
	if len(m.matches) != 1 {
		t.Fatalf("matches %d", len(m.matches))
	}
	drain(m, m.Init())
	if got := m.s.Address(m.matches[0].node); !strings.Contains(got, "198.51.100.78") {
		t.Fatalf("search still points at the old host: %q", got)
	}
}

func TestPullWhileDialogOpenReloadsWhenItCloses(t *testing.T) {
	m, _ := newModel(t, state.State{})
	f := &fakeSync{res: gitsync.Result{Pulled: true}, path: m.s.Path,
		change: sessionsFile + "\nHost lab/new\n\tHostName 9.9.9.9\n"}
	m.SetSync(f)
	_, cmd := m.Update(key("a")) // the add form opens; the start sync goes with it
	drain(m, cmd)
	if m.s.Find("lab/new") != nil {
		t.Fatal("reloaded under an open form")
	}
	press(m, "esc")
	if m.overlay != nil {
		t.Fatal("form still open")
	}
	if m.s.Find("lab/new") == nil {
		t.Fatal("pulled host not shown after the form closed")
	}
}

func TestPullShownWhenPushFails(t *testing.T) {
	m, _ := newModel(t, state.State{})
	f := &fakeSync{res: gitsync.Result{Pulled: true}, err: errors.New("git push: rejected"), path: m.s.Path,
		change: sessionsFile + "\nHost lab/new\n\tHostName 9.9.9.9\n"}
	m.SetSync(f)
	drain(m, m.Init())
	if m.s.Find("lab/new") == nil {
		t.Fatal("pulled host not shown after a failed push")
	}
	if !m.statusErr || !strings.Contains(m.status, "rejected") {
		t.Errorf("push error not shown: %q", m.status)
	}
}

func TestPullKeepsHighlightedSearchResult(t *testing.T) {
	m, _ := newModel(t, state.State{})
	f := &fakeSync{res: gitsync.Result{Pulled: true}, path: m.s.Path,
		change: strings.Replace(sessionsFile, "10.0.1.1", "10.0.1.2", 1)}
	m.SetSync(f)
	m.startSearch("azure")
	if len(m.matches) < 2 {
		t.Fatalf("matches %d", len(m.matches))
	}
	m.moveMatch(1)
	want := m.matches[1].path
	drain(m, m.Init())
	if got := m.matches[m.mcursor].path; got != want {
		t.Fatalf("highlight moved from %s to %s", want, got)
	}
}
