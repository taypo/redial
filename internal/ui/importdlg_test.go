package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/taypo/redial/internal/session"
	"github.com/taypo/redial/internal/state"
)

func writeHome(t *testing.T, m *Model, name, content string) {
	t.Helper()
	os.MkdirAll(filepath.Join(m.home, ".ssh"), 0o700)
	if err := os.WriteFile(filepath.Join(m.home, ".ssh", name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

var (
	space = tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	ctrlA = tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl}
	tab   = tea.KeyPressMsg{Code: tea.KeyTab}
)

const importConfig = `Host *.corp
	User me
Host web.corp
	Port 2222
Host api.corp
Host mini
	HostName 192.168.1.10
	User alice
`

func openImportFrom(t *testing.T, m *Model, knownHosts bool) *importDialog {
	t.Helper()
	press(m, "i")
	p, ok := m.overlay.(*pickerDialog)
	if !ok {
		t.Fatalf("i opened %T, want the source picker", m.overlay)
	}
	if knownHosts {
		press(m, "down")
	}
	press(m, "enter")
	d, ok := m.overlay.(*importDialog)
	if !ok {
		t.Fatalf("picking %q opened %T (status %q)", p.items[p.cursor], m.overlay, m.status)
	}
	return d
}

func TestImportPicker(t *testing.T) {
	m, _ := newModel(t, state.State{})
	writeHome(t, m, "config", importConfig)
	d := openImportFrom(t, m, false)
	view := ansi.Strip(d.view(120, 30))
	for _, want := range []string{"[x] imported/web.corp", "me@web.corp:2222", "[x] imported/api.corp", " -  imported/mini", "already in redial as home/mini", "2 ticked of 3"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q:\n%s", want, view)
		}
	}
	// Untick api.corp through the filter, then import into another folder.
	typeText(m, "api")
	m.Update(space)
	if d.ticked["api.corp"] {
		t.Fatal("space did not untick api.corp")
	}
	m.Update(tab)
	for range len("imported") {
		press(m, "backspace")
	}
	typeText(m, "corp")
	press(m, "enter")
	c, ok := m.overlay.(*confirmDialog)
	if !ok || !strings.Contains(strings.Join(c.message, " "), "Import 1 host from ~/.ssh/config into corp/?") {
		t.Fatalf("confirm %+v", m.overlay)
	}
	press(m, "y")
	got := fileContent(t, m)
	if !strings.HasSuffix(got, "\nHost corp/web.corp\n\tHostName web.corp\n\tUser me\n\tPort 2222\n") || strings.Contains(got, "api.corp") {
		t.Fatalf("file:\n%s", got)
	}
	if m.overlay != nil || m.statusErr || m.status != "Imported 1 host into corp/" || selected(m) != "corp/web.corp" {
		t.Fatalf("overlay %v status %q selected %q", m.overlay, m.status, selected(m))
	}
}

func TestImportPickerSelectAllAndCancel(t *testing.T) {
	m, _ := newModel(t, state.State{})
	writeHome(t, m, "config", importConfig)
	before := fileContent(t, m)
	d := openImportFrom(t, m, false)
	m.Update(ctrlA) // all shown were ticked: untick them
	if len(d.chosen()) != 0 {
		t.Fatalf("ctrl+a left %d ticked", len(d.chosen()))
	}
	press(m, "enter")
	if !strings.Contains(d.err, "No host is ticked") {
		t.Fatalf("err %q", d.err)
	}
	m.Update(ctrlA)
	if len(d.chosen()) != 2 {
		t.Fatalf("ctrl+a ticked %d", len(d.chosen()))
	}
	// n in the confirmation goes back to the picker; esc closes it.
	press(m, "enter", "n")
	if m.overlay != d {
		t.Fatalf("n went to %T", m.overlay)
	}
	press(m, "esc")
	if m.overlay != nil || fileContent(t, m) != before {
		t.Fatal("cancel wrote the file or left the dialog open")
	}
}

func TestImportPickerKnownHosts(t *testing.T) {
	m, _ := newModel(t, state.State{})
	writeHome(t, m, "config", importConfig)
	writeHome(t, m, "known_hosts", "db.corp ssh-ed25519 AAAA\n[192.0.2.34]:2222 ssh-ed25519 AAAA\n|1|a=|b= ssh-ed25519 AAAA\n")
	d := openImportFrom(t, m, true)
	view := ansi.Strip(d.view(120, 30))
	// Nothing ticked at first: known_hosts can hold hundreds of addresses.
	for _, want := range []string{"[ ] imported/db.corp", "me@db.corp", "already in redial as work/vps", "Skipped 1 hashed (line 3)", "0 ticked of 2"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q:\n%s", want, view)
		}
	}
	typeText(m, "db")
	m.Update(ctrlA)
	press(m, "enter", "y")
	if got := fileContent(t, m); !strings.HasSuffix(got, "\nHost imported/db.corp\n\tHostName db.corp\n\tUser me\n") {
		t.Fatalf("file:\n%s", got)
	}
}

func TestImportWithoutConfig(t *testing.T) {
	m, _ := newModel(t, state.State{})
	press(m, "i", "enter")
	if m.overlay != nil || !m.statusErr || !strings.Contains(m.status, "no ~/.ssh/config") {
		t.Fatalf("overlay %T status %q", m.overlay, m.status)
	}
}

func TestImportPickerShortTerminal(t *testing.T) {
	m, _ := newModel(t, state.State{})
	var b strings.Builder
	for i := range 40 {
		b.WriteString("Host h" + string(rune('a'+i%26)) + string(rune('a'+i/26)) + "\n\tHostName 192.0.2.1" + "\n")
	}
	writeHome(t, m, "config", b.String())
	d := openImportFrom(t, m, false)
	for range 39 {
		press(m, "down")
	}
	view := ansi.Strip(d.view(80, 16))
	if lines := strings.Count(view, "\n") + 1; lines > 16 {
		t.Fatalf("%d lines on a 16-line terminal:\n%s", lines, view)
	}
	if !strings.Contains(view, "imported/hnb") {
		t.Fatalf("cursor row not shown:\n%s", view)
	}
}

func TestImportPickerPasteAndEscapes(t *testing.T) {
	m, _ := newModel(t, state.State{})
	writeHome(t, m, "config", importConfig+"Host evil\x1b]0;pwned\x07\n\tHostName 192.0.2.66\n")
	d := openImportFrom(t, m, false)
	view := d.view(120, 30)
	if strings.Contains(view, "\x07") || strings.Contains(view, "\x1b]0") || !strings.Contains(ansi.Strip(view), `evil\x1b]0;pwned\a`) {
		t.Fatalf("view:\n%q", view)
	}
	m.Update(tea.PasteMsg{Content: "api"})
	if d.filter.Value() != "api" || len(d.visible) != 1 {
		t.Fatalf("paste into the filter: %q, %d shown", d.filter.Value(), len(d.visible))
	}
	m.Update(tab)
	for range len("imported") {
		press(m, "backspace")
	}
	m.Update(tea.PasteMsg{Content: "pasted"})
	if d.folder.Value() != "pasted" || d.items[0].Path != "pasted/web.corp" {
		t.Fatalf("paste into the folder: %q, %q", d.folder.Value(), d.items[0].Path)
	}
}

func TestImportPickerClaimsTickedOnly(t *testing.T) {
	m, _ := newModel(t, state.State{})
	writeHome(t, m, "known_hosts", "db1 ssh-ed25519 AAAA\n")
	writeHome(t, m, "config", "Host db1 db2\n\tHostName 192.0.2.77\n")
	d := openImportFrom(t, m, false)
	// Both ticked: the second is a duplicate of the first.
	if d.items[1].Action != "duplicate" {
		t.Fatalf("%+v", d.items[1])
	}
	// ctrl+a clears every row shown, the duplicate too.
	m.Update(ctrlA)
	if len(d.chosen()) != 0 {
		t.Fatalf("ctrl+a left %d chosen", len(d.chosen()))
	}
	// With db1 unticked, db2 can take the address.
	press(m, "down")
	m.Update(space)
	if d.items[1].Action != "add" || len(d.chosen()) != 1 || d.chosen()[0].Name != "db2" {
		t.Fatalf("db2: %s, chosen %d", d.items[1].Action, len(d.chosen()))
	}
	// Ticking db1 as well takes it back: db1 comes first.
	press(m, "up")
	m.Update(space)
	if d.items[1].Action != "duplicate" || d.chosen()[0].Name != "db1" {
		t.Fatalf("db1 ticked: %s", d.items[1].Action)
	}
}

func TestCopyIntoFolderKeepsRoute(t *testing.T) {
	m, _ := newModel(t, state.State{})
	cfg := "Host *\n\tProxyJump j1\nHost box\n\tHostName 192.0.2.41\n"
	writeHome(t, m, "config", cfg)
	ext := sshconfigParse(cfg)
	m.s.SetExternal([]session.External{{Name: "box", Block: ext.Find("box")}})
	os.WriteFile(m.s.Path, []byte(fileContent(t, m)+"\nHost direct/*\n\tProxyCommand none\n"), 0o600)
	m.reload()
	m.selectPath("ssh config/box")
	press(m, "e")
	m.overlay.(*hostForm).inputs[0].SetValue("direct/box")
	press(m, "enter")
	if got := fileContent(t, m); !strings.Contains(got, "Host direct/box\n\tHostName 192.0.2.41\n\tProxyJump j1\n") {
		t.Fatalf("file:\n%s", got)
	}
}

func TestEditAfterCancelledImportIsSaved(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "home/mini"})
	writeHome(t, m, "config", importConfig)
	openImportFrom(t, m, false)
	press(m, "enter") // confirmation: checks with ssh on a copy
	if _, ok := m.overlay.(*confirmDialog); !ok {
		t.Fatalf("overlay %T", m.overlay)
	}
	press(m, "n", "esc")
	m.selectPath("home/mini")
	press(m, "e")
	f := m.overlay.(*hostForm)
	f.inputs[2].SetValue("bob")
	press(m, "enter")
	if got := fileContent(t, m); !strings.Contains(got, "Host home/mini\n\tHostName 192.168.1.10\n\tUser bob\n") {
		t.Fatalf("edit lost:\n%s", got)
	}
}
