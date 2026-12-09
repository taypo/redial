package ui

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/taypo/redial/internal/session"
	"github.com/taypo/redial/internal/state"
)

const sessionsFile = `Host home/mini
	HostName 192.168.1.10
	User alice

Host work/azure/ci-1
	HostName 10.0.0.4
	User azureuser
	ServerAliveInterval 30
	PubkeyAcceptedAlgorithms +ssh-rsa,ssh-ed25519,ecdsa-sha2-nistp256

Host work/azure/gw-1
	HostName 10.0.1.1

Host work/vps
	HostName 192.0.2.34
	Port 2222
`

func newModel(t *testing.T, st state.State) (*Model, string) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "sessions")
	os.WriteFile(p, []byte(sessionsFile), 0o600)
	s, err := session.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "state.json")
	// A home of its own, so no test reads the real ~/.ssh.
	m := New(Options{Sessions: s, State: st, StatePath: statePath, Home: filepath.Join(dir, "home")})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	return m, statePath
}

func key(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "left":
		return tea.KeyPressMsg{Code: tea.KeyLeft}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

func typeText(m *Model, s string) {
	for _, r := range s {
		m.Update(key(string(r)))
	}
}

func selected(m *Model) string {
	if n := m.current(); n != nil {
		return n.Path()
	}
	return ""
}

func TestCursorRestoredAndRevealed(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work/azure/gw-1", Collapsed: []string{"work", "work/azure", "home"}})
	if got := selected(m); got != "work/azure/gw-1" {
		t.Fatalf("selected %q", got)
	}
	if m.st.IsCollapsed("work") || m.st.IsCollapsed("work/azure") {
		t.Fatal("folders above the selected host should be opened")
	}
	if !m.st.IsCollapsed("home") {
		t.Fatal("unrelated folder should stay collapsed")
	}
}

// TestConnectSavesStateFirst is the fix for the cursor being lost when a
// session dies: the state is on disk before ssh is started.
func TestConnectSavesStateFirst(t *testing.T) {
	m, statePath := newModel(t, state.State{})
	m.selectPath("work/vps")
	_, cmd := m.Update(key("enter"))
	if cmd == nil {
		t.Fatal("enter on a host should start ssh")
	}
	if got := state.Load(statePath, ""); got.Selected != "work/vps" {
		t.Fatalf("state on disk before ssh runs: %+v", got)
	}
}

func TestEnterOnFolderToggles(t *testing.T) {
	m, statePath := newModel(t, state.State{})
	m.selectPath("work")
	if _, cmd := m.Update(key("enter")); cmd != nil {
		t.Fatal("enter on a folder should not run anything")
	}
	if !m.st.IsCollapsed("work") {
		t.Fatal("folder not collapsed")
	}
	if got := state.Load(statePath, ""); !got.IsCollapsed("work") {
		t.Fatal("collapse not saved")
	}
	for _, r := range m.rows {
		if strings.HasPrefix(r.node.Path(), "work/") {
			t.Fatalf("%s visible in a collapsed folder", r.node.Path())
		}
	}
}

func TestLeftGoesToParent(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work/azure/ci-1"})
	m.Update(key("left"))
	if got := selected(m); got != "work/azure" {
		t.Fatalf("selected %q", got)
	}
	m.Update(key("left"))
	if !m.st.IsCollapsed("work/azure") {
		t.Fatal("second left should collapse")
	}
}

func TestSearch(t *testing.T) {
	m, _ := newModel(t, state.State{})
	m.Update(key("/"))
	if !m.searching {
		t.Fatal("not searching")
	}
	typeText(m, "gw1")
	if len(m.matches) != 1 || m.matches[0].path != "work/azure/gw-1" {
		t.Fatalf("matches %+v", m.matches)
	}
	m.Update(key("esc"))
	if m.searching || selected(m) != "work/azure/gw-1" {
		t.Fatalf("esc should leave search on the match, selected %q", selected(m))
	}

	// HostName is searched too.
	m.Update(key("/"))
	typeText(m, "1.2.3")
	if len(m.matches) == 0 || m.matches[0].path != "work/vps" {
		t.Fatalf("hostname search: %+v", m.matches)
	}
	_, cmd := m.Update(key("enter"))
	if cmd == nil || m.searching {
		t.Fatal("enter in search should connect and close the search")
	}
}

func TestInitialQuery(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sessions")
	os.WriteFile(p, []byte(sessionsFile), 0o600)
	s, _ := session.Load(p)
	m := New(Options{Sessions: s, Query: "mini"})
	if !m.searching || len(m.matches) != 1 {
		t.Fatalf("searching %v matches %d", m.searching, len(m.matches))
	}
}

func TestFinished(t *testing.T) {
	m, _ := newModel(t, state.State{})
	m.finished(execDoneMsg{what: "ssh", name: "work/vps"})
	if m.statusErr || !strings.Contains(m.status, "Disconnected from work/vps") {
		t.Fatalf("clean exit: %q", m.status)
	}

	m.finished(execDoneMsg{what: "ssh", name: "work/vps", err: exitErr(t, 255), stderr: "ssh: connect to host 192.0.2.34 port 2222: Connection refused"})
	if !m.statusErr || !strings.Contains(m.status, "Connection refused") {
		t.Fatalf("ssh error: %q", m.status)
	}
	if selected(m) != "work/vps" {
		t.Fatal("cursor moved after a failed connection")
	}

	m.finished(execDoneMsg{what: "ssh", name: "work/vps", err: exitErr(t, 1)})
	if m.statusErr {
		t.Fatalf("a remote exit code is not an error: %q", m.status)
	}
}

func exitErr(t *testing.T, code int) error {
	t.Helper()
	err := exec.Command("sh", "-c", fmt.Sprintf("exit %d", code)).Run()
	var e *exec.ExitError
	if !errors.As(err, &e) {
		t.Fatalf("no exit error: %v", err)
	}
	return err
}

func TestRenderFitsTheScreen(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work/azure/ci-1"})
	for _, size := range [][2]int{{120, 30}, {100, 30}, {96, 20}, {80, 24}, {40, 10}, {20, 5}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, mode := range []string{"tree", "search", "help"} {
			m.searching, m.showHelp = mode == "search", mode == "help"
			if m.searching {
				m.search()
			}
			lines := strings.Split(m.render(), "\n")
			if len(lines) != size[1] {
				t.Errorf("%dx%d %s: %d lines", size[0], size[1], mode, len(lines))
			}
			for i, l := range lines {
				if w := ansi.StringWidth(l); w > size[0] {
					t.Errorf("%dx%d %s: line %d is %d wide", size[0], size[1], mode, i, w)
				}
			}
		}
	}
}

func TestLastLine(t *testing.T) {
	var l lastLine
	l.Write([]byte("first\r\nsecond line\n\n"))
	if l.String() != "second line" {
		t.Fatalf("%q", l.String())
	}
	l.Write([]byte("partial"))
	if l.String() != "partial" {
		t.Fatalf("%q", l.String())
	}
}

func TestAddress(t *testing.T) {
	m, _ := newModel(t, state.State{})
	for path, want := range map[string]string{
		"home/mini":       "alice@192.168.1.10",
		"work/azure/gw-1": "10.0.1.1",
		"work/vps":        "192.0.2.34:2222",
	} {
		if got := m.s.Address(m.s.Find(path)); got != want {
			t.Errorf("%s: got %q, want %q", path, got, want)
		}
	}
	if got := m.s.Address(m.s.Find("work")); got != "" {
		t.Errorf("folder address %q", got)
	}
}

func TestSearchByUser(t *testing.T) {
	m, _ := newModel(t, state.State{})
	m.Update(key("/"))
	typeText(m, "azureuser")
	if len(m.matches) != 1 || m.matches[0].path != "work/azure/ci-1" {
		t.Fatalf("matches %+v", m.matches)
	}
}

func TestTruncMiddle(t *testing.T) {
	long := "deploy@long-worker-name.eu-west-1.example.com:2222"
	got := truncMiddle(long, 30)
	if ansi.StringWidth(got) != 30 || !strings.HasPrefix(got, "deploy@long-wor") || !strings.HasSuffix(got, "ample.com:2222") || !strings.Contains(got, "…") {
		t.Fatalf("got %q", got)
	}
	if truncMiddle("short", 30) != "short" {
		t.Fatal("short text changed")
	}
	if truncMiddle(long, 1) != "d" || truncMiddle(long, 0) != "" {
		t.Fatal("tiny widths")
	}
}

func TestTreeRows(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work/vps"})
	for _, width := range []int{120, 80} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 30})
		view := ansi.Strip(m.render())
		var selectedLine, folderLine string
		for _, l := range strings.Split(view, "\n") {
			if strings.Contains(l, "  vps") {
				selectedLine = l
			}
			if strings.Contains(l, "▾ work") {
				folderLine = l
			}
		}
		if !strings.Contains(selectedLine, "192.0.2.34:2222") {
			t.Errorf("width %d: selected row lacks its address: %q", width, selectedLine)
		}
		left := folderLine
		if i := strings.Index(folderLine, "│"); i >= 0 {
			left = folderLine[:i]
		}
		if strings.ContainsAny(left, "0123456789") {
			t.Errorf("width %d: folder row shows a count: %q", width, left)
		}
	}
}

func TestDetailsShowTheShortCommand(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work/vps"})
	view := ansi.Strip(m.render())
	if !strings.Contains(view, "ssh -p 2222 -- 192.0.2.34") || strings.Contains(view, "-o HostName=") {
		t.Fatalf("details pane:\n%s", view)
	}
}

func TestFooterKeepsHelpAndQuitWhenNarrow(t *testing.T) {
	m, _ := newModel(t, state.State{})
	wide := ansi.Strip(m.footer(120))
	for _, h := range []string{"r rename", "y copy", "? help", "q quit"} {
		if !strings.Contains(wide, h) {
			t.Errorf("wide footer lacks %q: %q", h, wide)
		}
	}
	narrow := ansi.Strip(m.footer(80))
	if !strings.Contains(narrow, "? help") || !strings.Contains(narrow, "q quit") {
		t.Errorf("narrow footer lost help or quit: %q", narrow)
	}
	if strings.Contains(narrow, "y copy") {
		t.Errorf("narrow footer should drop copy first: %q", narrow)
	}
}

func TestShortTerminal(t *testing.T) {
	m, _ := newModel(t, state.State{})
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 14})
	press(m, "?")
	view := ansi.Strip(m.render())
	if !strings.Contains(view, "scroll") {
		t.Fatalf("help does not say it scrolls:\n%s", view)
	}
	for range 30 {
		press(m, "down")
	}
	if view := ansi.Strip(m.render()); !strings.Contains(view, "quit") || !m.showHelp {
		t.Fatalf("cannot scroll to the last key:\n%s", view)
	}
	press(m, "x")
	if m.showHelp {
		t.Fatal("other key did not close help")
	}
	if f := ansi.Strip(m.footer(20)); !strings.Contains(f, "? help") || !strings.Contains(f, "q quit") {
		t.Errorf("tiny footer: %q", f)
	}
	items := make([]string, 30)
	for i := range items {
		items[i] = fmt.Sprintf("key-%02d.pub", i)
	}
	d := &pickerDialog{title: "t", items: items, cursor: 29}
	if v := ansi.Strip(d.view(60, 10)); !strings.Contains(v, "key-29.pub") || strings.Contains(v, "key-00.pub") {
		t.Errorf("picker hides the selection:\n%s", v)
	}
}
