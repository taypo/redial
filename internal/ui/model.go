// Package ui is redial's terminal interface.
package ui

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/sahilm/fuzzy"

	"github.com/taypo/redial/internal/connect"
	"github.com/taypo/redial/internal/legacy"
	"github.com/taypo/redial/internal/session"
	"github.com/taypo/redial/internal/state"
)

// Options configure a Model.
type Options struct {
	Sessions  *session.Sessions
	State     state.State
	StatePath string
	Query     string // opens the search with this text when not empty

	// BrowseCommand is config.toml's browse_command; empty picks mc or sftp.
	BrowseCommand string
	// SSHDir holds the public keys offered by copy key; ~/.ssh by default.
	SSHDir string
	// Home is the user's home directory: ~/.ssh/config and known_hosts
	// are read from it for copy and import. os.UserHomeDir by default.
	Home string
	// Legacy lists redial 0.x installs found on PATH; the user is asked once
	// whether to remove them.
	Legacy []legacy.Install
}

type row struct {
	node  *session.Node
	depth int
}

type match struct {
	node    *session.Node
	path    string
	host    string
	indexes []int // matched rune positions in path + " " + host
}

// Model is the Bubble Tea model.
type Model struct {
	s         *session.Sessions
	st        state.State
	statePath string

	rows   []row
	cursor int
	offset int

	searching bool
	input     textinput.Model
	matches   []match
	mcursor   int
	moffset   int

	showHelp   bool
	helpOffset int // first help line shown when it does not fit
	overlay    overlay
	status     string
	statusErr  bool
	stateErr   string

	browse string
	sshDir string
	home   string
	sync   *syncer // nil when sync is not set up

	width, height int
}

// New makes a model and puts the cursor where the state says.
func New(o Options) *Model {
	in := textinput.New()
	in.Prompt = "/ "
	in.Placeholder = "search hosts"
	m := &Model{s: o.Sessions, st: o.State, statePath: o.StatePath, input: in, width: 80, height: 24,
		browse: o.BrowseCommand, sshDir: o.SSHDir, home: o.Home}
	if m.home == "" {
		m.home, _ = os.UserHomeDir()
	}
	if m.sshDir == "" && m.home != "" {
		m.sshDir = filepath.Join(m.home, ".ssh")
	}
	m.reveal(m.st.Selected)
	m.refresh()
	m.selectPath(m.st.Selected)
	if o.Query != "" {
		m.startSearch(o.Query)
	}
	if len(o.Legacy) > 0 && !m.st.LegacyAsked {
		m.askLegacy(o.Legacy)
	}
	var notes []string
	if k := m.s.Skipped(); k > 0 {
		notes = append(notes, fmt.Sprintf("%s not shown (several names on one Host line, or a name used twice)", plural(k, "Host block")))
	}
	if k := m.s.TopLevel(); k > 0 {
		notes = append(notes, fmt.Sprintf("%s above the first Host not applied (move them into a Host * block)", plural(k, "option")))
	}
	if k := m.s.MatchBlocks(); k > 0 {
		notes = append(notes, fmt.Sprintf("%s not applied (redial cannot evaluate Match)", plural(k, "Match block")))
	}
	if len(notes) > 0 {
		m.status = tildePath(m.s.Path) + ": " + strings.Join(notes, "; ")
	}
	return m
}

// Init implements tea.Model.
func (m *Model) Init() tea.Cmd {
	if m.sync != nil && m.sync.queued {
		return m.startSync(false)
	}
	return nil
}

// execDoneMsg reports the end of a command run with the terminal handed over.
type execDoneMsg struct {
	what   string // "ssh" or similar, for the message
	name   string
	err    error
	stderr string
}

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	mm, cmd := m.update(msg)
	if m.sync != nil && m.sync.reloadPending && m.overlay == nil {
		m.sync.reloadPending = false
		if m.freshen() {
			m.status, m.statusErr = "Synced: hosts updated from the remote", false
		}
	}
	if m.sync != nil && m.sync.queued {
		cmd = tea.Batch(cmd, m.startSync(false))
	}
	return mm, cmd
}

func (m *Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case syncDoneMsg:
		m.syncDone(msg)
		return m, nil
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.clamp()
		return m, nil
	case execDoneMsg:
		m.freshen()
		m.finished(msg)
		return m, nil
	case rawEditDoneMsg:
		m.rawEditDone(msg)
		return m, nil
	}
	if m.overlay != nil {
		return m, m.overlay.update(m, msg)
	}
	if _, isKey := msg.(tea.KeyPressMsg); !isKey && m.searching {
		// Pastes and clipboard results go to the search field too.
		before := m.input.Value()
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		if m.input.Value() != before {
			m.search()
		}
		return m, cmd
	}
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if m.showHelp {
			switch msg.String() {
			case "down", "j":
				m.helpOffset++
			case "up", "k":
				m.helpOffset = max(0, m.helpOffset-1)
			default:
				m.showHelp, m.helpOffset = false, 0
			}
			return m, nil
		}
		if m.searching {
			return m.searchKey(msg)
		}
		return m.treeKey(msg)
	}
	return m, nil
}

func (m *Model) treeKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "a", "f7", "e", "f9", "E", "r", "n", "f6", "d", "f8", "delete", "D", "i",
		"K", "shift+up", "ctrl+up", "alt+up", "J", "shift+down", "ctrl+down", "alt+down":
		m.freshen()
	}
	n := m.current()
	switch msg.String() {
	case "q", "ctrl+c", "ctrl+d":
		m.saveState()
		return m, tea.Quit
	case "up", "k", "ctrl+p":
		m.move(-1)
	case "down", "j", "ctrl+n":
		m.move(1)
	case "pgup":
		m.move(-m.bodyHeight())
	case "pgdown":
		m.move(m.bodyHeight())
	case "home", "g":
		m.move(-len(m.rows))
	case "end", "G":
		m.move(len(m.rows))
	case "left", "h":
		if n == nil {
			break
		}
		if n.IsFolder() && !m.st.IsCollapsed(n.Path()) {
			m.setCollapsed(n, true)
		} else if n.Parent != nil && n.Parent.Parent != nil {
			m.selectPath(n.Parent.Path())
		}
	case "right", "l":
		if n == nil || !n.IsFolder() {
			break
		}
		if m.st.IsCollapsed(n.Path()) {
			m.setCollapsed(n, false)
		} else if len(n.Children) > 0 {
			m.move(1)
		}
	case "space":
		if n != nil && n.IsFolder() {
			m.setCollapsed(n, !m.st.IsCollapsed(n.Path()))
		}
	case "enter":
		if n == nil {
			break
		}
		if n.IsFolder() {
			m.setCollapsed(n, !m.st.IsCollapsed(n.Path()))
			break
		}
		return m, m.connect(n)
	case "a", "f7":
		m.overlay = newHostForm(nil, m.currentFolder())
	case "D":
		m.duplicate(n)
	case "i":
		m.startImport()
	case "e", "f9":
		return m, m.edit(n)
	case "E":
		return m, m.rawEdit(n)
	case "r":
		if n != nil && !n.IsFolder() {
			return m, m.edit(n)
		}
		m.renameFolder(n)
	case "n", "f6":
		m.newFolder()
	case "d", "f8", "delete":
		m.remove(n)
	case "K", "shift+up", "ctrl+up", "alt+up":
		m.moveNode(n, -1)
	case "J", "shift+down", "ctrl+down", "alt+down":
		m.moveNode(n, 1)
	case "c", "f3":
		return m, m.copyKey(n)
	case "y":
		return m, m.copyAddress(n)
	case "Y":
		return m, m.copySSHCommand(n)
	case "b", "f5":
		return m, m.browseHost(n)
	case "/":
		m.startSearch("")
		return m, m.input.Focus()
	case "s":
		if m.sync == nil {
			m.fail("Sync is not set up; run in a shell: redial sync init <git url>")
			break
		}
		m.status, m.statusErr = "Syncing…", false
		return m, m.startSync(true)
	case "?":
		m.showHelp = true
	case "esc":
		m.status = ""
	}
	return m, nil
}

func (m *Model) searchKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.endSearch(true)
		return m, nil
	case "ctrl+c":
		m.saveState()
		return m, tea.Quit
	case "up", "ctrl+p", "ctrl+k":
		m.moveMatch(-1)
		return m, nil
	case "down", "ctrl+n", "ctrl+j", "tab":
		m.moveMatch(1)
		return m, nil
	case "enter":
		if len(m.matches) == 0 {
			return m, nil
		}
		n := m.matches[m.mcursor].node
		m.endSearch(true)
		return m, m.connect(n)
	}
	var cmd tea.Cmd
	before := m.input.Value()
	m.input, cmd = m.input.Update(msg)
	if m.input.Value() != before {
		m.search()
	}
	return m, cmd
}

// ---- tree ----

// refresh rebuilds the visible rows, keeping the selected node when it is
// still visible.
func (m *Model) refresh() {
	var sel string
	if n := m.current(); n != nil {
		sel = n.Path()
	}
	m.rows = m.rows[:0]
	var walk func(n *session.Node, depth int)
	walk = func(n *session.Node, depth int) {
		for _, c := range n.Children {
			m.rows = append(m.rows, row{c, depth})
			if c.IsFolder() && !m.st.IsCollapsed(c.Path()) {
				walk(c, depth+1)
			}
		}
	}
	walk(m.s.Root, 0)
	if sel != "" {
		m.selectPath(sel)
	}
	m.clamp()
}

func (m *Model) current() *session.Node {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return nil
	}
	return m.rows[m.cursor].node
}

func (m *Model) selectPath(path string) bool {
	for i, r := range m.rows {
		if r.node.Path() == path {
			m.cursor = i
			m.clamp()
			return true
		}
	}
	return false
}

// reveal expands every folder above path so its row is visible.
func (m *Model) reveal(path string) {
	parts := strings.Split(path, "/")
	for i := 1; i < len(parts); i++ {
		m.st.SetCollapsed(strings.Join(parts[:i], "/"), false)
	}
}

func (m *Model) move(delta int) {
	m.cursor += delta
	m.clamp()
	if n := m.current(); n != nil {
		m.st.Selected = n.Path()
	}
}

func (m *Model) setCollapsed(n *session.Node, collapsed bool) {
	m.st.SetCollapsed(n.Path(), collapsed)
	m.refresh()
	m.selectPath(n.Path())
	m.st.Selected = n.Path()
	m.saveState()
}

func (m *Model) clamp() {
	if m.cursor >= len(m.rows) {
		m.cursor = len(m.rows) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	h := m.bodyHeight()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+h {
		m.offset = m.cursor - h + 1
	}
	if m.offset < 0 {
		m.offset = 0
	}
}

// ---- search ----

func (m *Model) startSearch(q string) {
	m.searching = true
	m.input.SetValue(q)
	m.input.CursorEnd()
	m.input.Focus()
	m.search()
}

func (m *Model) endSearch(jump bool) {
	if jump && len(m.matches) > 0 {
		p := m.matches[m.mcursor].node.Path()
		m.reveal(p)
		m.refresh()
		m.selectPath(p)
		m.st.Selected = p
	}
	m.searching = false
	m.input.Blur()
	m.input.SetValue("")
	m.matches = nil
}

func (m *Model) search() {
	hosts := m.s.Root.Hosts()
	all := make([]match, len(hosts))
	keys := make([]string, len(hosts))
	for i, h := range hosts {
		all[i] = match{node: h, path: h.Path(), host: m.s.Address(h)}
		keys[i] = all[i].path + " " + all[i].host
	}
	q := strings.TrimSpace(m.input.Value())
	if q == "" {
		m.matches = all
	} else {
		m.matches = m.matches[:0]
		for _, r := range fuzzy.Find(q, keys) {
			mt := all[r.Index]
			mt.indexes = r.MatchedIndexes
			m.matches = append(m.matches, mt)
		}
	}
	m.mcursor, m.moffset = 0, 0
}

func (m *Model) moveMatch(delta int) {
	m.mcursor += delta
	if m.mcursor >= len(m.matches) {
		m.mcursor = len(m.matches) - 1
	}
	if m.mcursor < 0 {
		m.mcursor = 0
	}
	h := m.bodyHeight() - 2
	if m.mcursor < m.moffset {
		m.moffset = m.mcursor
	}
	if m.mcursor >= m.moffset+h {
		m.moffset = m.mcursor - h + 1
	}
}

// ---- running commands ----

// target is what commands run against: a sessions host with its own and
// its folders' settings, or a ~/.ssh/config alias.
func (m *Model) target(n *session.Node) connect.Target {
	if n.ReadOnly {
		return connect.Alias(n.Name)
	}
	return connect.Target{Name: n.Path(), Options: m.s.Options(n)}
}

// connect saves the state first, so the cursor is on this host next time
// however the session ends, then hands the terminal to ssh.
func (m *Model) connect(n *session.Node) tea.Cmd {
	m.st.Selected = n.Path()
	m.saveState()
	return m.run("ssh", n.Path(), m.target(n).SSH())
}

func (m *Model) run(what, name string, c connect.Command) tea.Cmd {
	cmd := exec.Command(c.Args[0], c.Args[1:]...)
	if c.Stdin != "" {
		cmd.Stdin = strings.NewReader(c.Stdin)
	}
	tail := &lastLine{}
	cmd.Stderr = io.MultiWriter(os.Stderr, tail)
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return execDoneMsg{what: what, name: name, err: err, stderr: tail.String()}
	})
}

func (m *Model) finished(msg execDoneMsg) {
	m.status, m.statusErr = "", false
	var exit *exec.ExitError
	failed := msg.err != nil
	// 255 is ssh's own error and -1 a local signal; any other code is the
	// remote shell's, and the session ended normally.
	if msg.what == "ssh" && errors.As(msg.err, &exit) && exit.ExitCode() != 255 && exit.ExitCode() != -1 {
		// The remote shell's own exit code: the session ended normally.
		failed = false
	}
	switch {
	case failed:
		m.statusErr = true
		m.status = fmt.Sprintf("%s %s failed", msg.what, msg.name)
		if msg.stderr != "" {
			m.status += ": " + msg.stderr
		} else {
			m.status += ": " + msg.err.Error()
		}
	case msg.what == "ssh" && msg.err != nil:
		m.status = fmt.Sprintf("Disconnected from %s (exit %d)", msg.name, exit.ExitCode())
	case msg.what == "ssh":
		m.status = fmt.Sprintf("Disconnected from %s", msg.name)
	case msg.what == "copy key":
		m.status = fmt.Sprintf("Copied the key to %s", msg.name)
	}
	if m.stateErr != "" {
		// Keep telling: the cursor will not be remembered.
		m.status, m.statusErr = m.status+" · "+m.stateErr, true
	}
	m.selectPath(msg.name)
}

func (m *Model) saveState() {
	if m.statePath == "" {
		return
	}
	m.st.EmptyFolders = m.s.EmptyFolders()
	// Forget collapsed folders that no longer exist.
	exists := map[string]bool{session.ExternalFolder: true}
	for _, f := range m.s.Folders() {
		exists[f] = true
	}
	var keep []string
	for _, c := range m.st.Collapsed {
		if exists[c] {
			keep = append(keep, c)
		}
	}
	m.st.Collapsed = keep
	if err := state.Save(m.statePath, m.st); err != nil {
		m.stateErr = "cannot save state: " + err.Error()
		m.status, m.statusErr = m.stateErr, true
		return
	}
	m.stateErr = ""
}

// lastLine keeps the last non-empty line written to it.
type lastLine struct {
	mu   sync.Mutex
	cur  []byte
	last string
}

func (l *lastLine) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, b := range p {
		if b == '\n' || b == '\r' {
			if s := strings.TrimSpace(string(l.cur)); s != "" {
				l.last = s
			}
			l.cur = l.cur[:0]
			continue
		}
		if len(l.cur) < 4096 {
			l.cur = append(l.cur, b)
		}
	}
	return len(p), nil
}

func (l *lastLine) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if s := strings.TrimSpace(string(l.cur)); s != "" {
		return s
	}
	return l.last
}
