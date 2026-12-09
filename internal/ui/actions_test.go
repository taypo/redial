package ui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/taypo/redial/internal/legacy"
	"github.com/taypo/redial/internal/session"
	"github.com/taypo/redial/internal/sshconfig"
	"github.com/taypo/redial/internal/state"
)

func sshconfigParse(s string) *sshconfig.File { return sshconfig.Parse([]byte(s)) }

func fileContent(t *testing.T, m *Model) string {
	t.Helper()
	b, err := os.ReadFile(m.s.Path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func press(m *Model, keys ...string) {
	for _, k := range keys {
		switch k {
		case "tab":
			m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
		case "shift+tab":
			m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
		case "backspace":
			m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
		default:
			m.Update(key(k))
		}
	}
}

func TestAddHostWithForm(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work/azure/ci-1"})
	press(m, "a")
	f, ok := m.overlay.(*hostForm)
	if !ok {
		t.Fatal("a should open the host form")
	}
	if f.name() != "work/azure/" {
		t.Fatalf("name prefilled with %q, want the selected host's folder", f.name())
	}
	typeText(m, "ci-9")
	press(m, "tab")
	typeText(m, "10.9.9.9")
	press(m, "tab")
	typeText(m, "ops")
	press(m, "enter")
	if m.overlay != nil {
		t.Fatalf("form still open: %s", f.err)
	}
	if !strings.Contains(fileContent(t, m), "Host work/azure/ci-9\n\tHostName 10.9.9.9\n\tUser ops\n") {
		t.Fatalf("file:\n%s", fileContent(t, m))
	}
	if selected(m) != "work/azure/ci-9" || m.statusErr {
		t.Fatalf("selected %q status %q", selected(m), m.status)
	}
}

func TestFormValidation(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work/azure/ci-1"})
	press(m, "a", "enter")
	f := m.overlay.(*hostForm)
	if !strings.Contains(f.err, "type the host's name") {
		t.Fatalf("empty name: %q", f.err)
	}
	typeText(m, "x")
	press(m, "enter")
	if f.err != "HostName is required" {
		t.Fatalf("no HostName: %q", f.err)
	}
	press(m, "tab")
	typeText(m, "a b")
	press(m, "enter")
	if !strings.Contains(f.err, "spaces") {
		t.Fatalf("HostName with a space: %q", f.err)
	}
	if strings.Contains(fileContent(t, m), "work/azure/x") {
		t.Fatal("an invalid form was saved")
	}
	press(m, "esc")
	if m.overlay != nil {
		t.Fatal("esc should close the form")
	}
}

func TestEditKeepsOtherDirectivesAndComments(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work/azure/ci-1"})
	press(m, "e")
	f := m.overlay.(*hostForm)
	if !strings.Contains(f.other.Value(), "ServerAliveInterval 30") {
		t.Fatalf("other box: %q", f.other.Value())
	}
	// Change User: focus starts on HostName; User is next.
	press(m, "tab")
	for range len("azureuser") {
		press(m, "backspace")
	}
	typeText(m, "root")
	press(m, "enter")
	got := fileContent(t, m)
	if !strings.Contains(got, "Host work/azure/ci-1\n\tHostName 10.0.0.4\n\tUser root\n\tServerAliveInterval 30\n") {
		t.Fatalf("file:\n%s", got)
	}
}

func TestMoveHostToAnotherFolderByRenaming(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "home/mini"})
	press(m, "e")
	f := m.overlay.(*hostForm)
	f.inputs[0].SetValue("lab/mini")
	press(m, "enter")
	if selected(m) != "lab/mini" || !strings.Contains(fileContent(t, m), "Host lab/mini\n") {
		t.Fatalf("selected %q file:\n%s", selected(m), fileContent(t, m))
	}
	if m.s.Find("home") != nil {
		t.Fatal("the emptied folder should go")
	}
}

func TestRemoveWithConfirm(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work/azure"})
	press(m, "d")
	if _, ok := m.overlay.(*confirmDialog); !ok {
		t.Fatal("d should ask first")
	}
	press(m, "n")
	if strings.Count(fileContent(t, m), "work/azure/") != 2 {
		t.Fatal("n removed something")
	}
	press(m, "d", "y")
	got := fileContent(t, m)
	if strings.Contains(got, "work/azure/") || !strings.Contains(got, "work/vps") {
		t.Fatalf("file:\n%s", got)
	}
	if selected(m) == "" {
		t.Fatal("nothing selected after remove")
	}
}

func TestRenameFolder(t *testing.T) {
	m, statePath := newModel(t, state.State{Selected: "work/azure", Collapsed: []string{"home"}})
	press(m, "r")
	d := m.overlay.(*inputDialog)
	d.input.SetValue("cloud/azure")
	press(m, "enter")
	got := fileContent(t, m)
	if !strings.Contains(got, "Host cloud/azure/ci-1\n") || !strings.Contains(got, "Host cloud/azure/gw-1\n") {
		t.Fatalf("file:\n%s", got)
	}
	if selected(m) != "cloud/azure" {
		t.Fatalf("selected %q", selected(m))
	}
	if st := state.Load(statePath, ""); !st.IsCollapsed("home") {
		t.Fatalf("collapsed state lost: %+v", st)
	}
}

func TestNewEmptyFolderIsRemembered(t *testing.T) {
	m, statePath := newModel(t, state.State{Selected: "work/vps"})
	press(m, "n")
	d := m.overlay.(*inputDialog)
	if d.input.Value() != "work/" {
		t.Fatalf("prefilled %q", d.input.Value())
	}
	typeText(m, "gpu")
	press(m, "enter")
	if selected(m) != "work/gpu" {
		t.Fatalf("selected %q", selected(m))
	}
	st := state.Load(statePath, "")
	if len(st.EmptyFolders) != 1 || st.EmptyFolders[0] != "work/gpu" {
		t.Fatalf("empty folders in state: %v", st.EmptyFolders)
	}
}

func TestExternalChangeIsNotOverwritten(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "home/mini"})
	press(m, "a") // the form opens on the file as it is now
	typeText(m, "added")
	press(m, "tab")
	typeText(m, "10.1.1.1")
	// Meanwhile another redial adds a host.
	other := fileContent(t, m) + "\nHost from-elsewhere\n\tHostName 9.9.9.9\n"
	os.WriteFile(m.s.Path, []byte(other), 0o600)
	press(m, "enter")
	if fileContent(t, m) != other {
		t.Fatal("the other change was overwritten")
	}
	if !m.statusErr || !strings.Contains(m.status, "changed on disk") {
		t.Fatalf("status %q", m.status)
	}
	if m.s.Find("from-elsewhere") == nil {
		t.Fatal("tree not reloaded")
	}
}

func TestFreshenBeforeEditing(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "home/mini"})
	os.WriteFile(m.s.Path, []byte(fileContent(t, m)+"\nHost new-one\n\tHostName 8.8.8.8\n"), 0o600)
	press(m, "a")
	if m.s.Find("new-one") == nil || !strings.Contains(m.status, "Reloaded") {
		t.Fatalf("opening a form should reload a changed file; status %q", m.status)
	}
}

func TestReadOnlyRefusesEdits(t *testing.T) {
	m, _ := newModel(t, state.State{})
	ext := sshconfigParse("Host orb\n\tHostName 127.0.0.1\n")
	m.s.SetExternal([]session.External{{Name: "orb", Block: ext.Find("orb")}})
	m.refresh()
	m.selectPath("ssh config/orb")
	before := fileContent(t, m)
	for _, k := range []string{"d", "K", "E"} {
		press(m, k)
		if m.overlay != nil || !m.statusErr || !strings.Contains(m.status, "Read-only") {
			t.Fatalf("%s on a read-only host: overlay %v status %q", k, m.overlay, m.status)
		}
	}
	if fileContent(t, m) != before {
		t.Fatal("file changed")
	}
	// e copies it into redial instead.
	press(m, "e")
	f, ok := m.overlay.(*hostForm)
	if !ok || f.mode != addHost || f.name() != "orb" || f.inputs[1].Value() != "127.0.0.1" {
		t.Fatalf("copy form: %+v", m.overlay)
	}
	f.inputs[0].SetValue("local/orb")
	press(m, "enter")
	if !strings.Contains(fileContent(t, m), "Host local/orb\n\tHostName 127.0.0.1\n") {
		t.Fatalf("file:\n%s", fileContent(t, m))
	}
}

func TestCopyResolvesLikeImport(t *testing.T) {
	m, _ := newModel(t, state.State{})
	cfg := "Host *.corp\n\tUser me\n\tProxyJump bastion\nHost web.corp\n\tPort 2222\nHost *\n\tServerAliveInterval 30\n"
	os.MkdirAll(filepath.Join(m.home, ".ssh"), 0o700)
	os.WriteFile(filepath.Join(m.home, ".ssh", "config"), []byte(cfg), 0o600)
	ext := sshconfigParse(cfg)
	m.s.SetExternal([]session.External{{Name: "web.corp", Block: ext.Find("web.corp")}})
	m.refresh()
	m.selectPath("ssh config/web.corp")
	press(m, "e")
	f, ok := m.overlay.(*hostForm)
	if !ok {
		t.Fatalf("overlay %+v", m.overlay)
	}
	f.inputs[0].SetValue("corp/web")
	press(m, "enter")
	// The wildcard's User and ProxyJump come along; Host * stays with ssh.
	want := "Host corp/web\n\tHostName web.corp\n\tUser me\n\tPort 2222\n\tProxyJump bastion\n"
	if got := fileContent(t, m); !strings.Contains(got, want) {
		t.Fatalf("file:\n%s\nwant\n%s", got, want)
	}
}

func TestCopyKeepsRequestTTY(t *testing.T) {
	m, _ := newModel(t, state.State{})
	cfg := "Host *\n\tProxyJump j1\nHost box\n\tHostName 192.0.2.40\n\tProxyCommand nc %h %p\n\tRemoteCommand tmux attach\n"
	os.MkdirAll(filepath.Join(m.home, ".ssh"), 0o700)
	os.WriteFile(filepath.Join(m.home, ".ssh", "config"), []byte(cfg), 0o600)
	ext := sshconfigParse(cfg)
	m.s.SetExternal([]session.External{{Name: "box", Block: ext.Find("box")}})
	m.refresh()
	m.selectPath("ssh config/box")
	press(m, "e")
	m.overlay.(*hostForm).inputs[0].SetValue("copied/box")
	press(m, "enter")
	got := fileContent(t, m)
	// ProxyJump from Host * wins over the later ProxyCommand, as in ssh;
	// RequestTTY stays auto rather than the yes the form adds.
	if strings.Contains(got, "ProxyCommand") || !strings.Contains(got, "RemoteCommand tmux attach") || !strings.Contains(got, "RequestTTY auto") {
		t.Fatalf("file:\n%s", got)
	}
}

func TestMoveKeys(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work/azure/gw-1"})
	press(m, "K")
	got := fileContent(t, m)
	if strings.Index(got, "Host work/azure/gw-1") > strings.Index(got, "Host work/azure/ci-1") {
		t.Fatalf("gw-1 should be above ci-1:\n%s", got)
	}
	if selected(m) != "work/azure/gw-1" {
		t.Fatalf("selection lost: %q", selected(m))
	}
}

func TestCopyKeyPicker(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work/vps"})
	m.sshDir = t.TempDir()
	press(m, "c")
	if !m.statusErr || !strings.Contains(m.status, "No public key") {
		t.Fatalf("no keys: %q", m.status)
	}
	os.WriteFile(filepath.Join(m.sshDir, "id_ed25519.pub"), []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEB x\n"), 0o600)
	os.MkdirAll(filepath.Join(m.sshDir, "work"), 0o700)
	os.WriteFile(filepath.Join(m.sshDir, "work", "deploy.pub"), []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgIC y\n"), 0o600)
	press(m, "c")
	p, ok := m.overlay.(*pickerDialog)
	if !ok || len(p.items) != 2 {
		t.Fatalf("picker: %+v", m.overlay)
	}
	_, cmd := m.Update(key("enter"))
	if cmd == nil || m.overlay != nil {
		t.Fatal("choosing a key should run the copy")
	}
}

func TestFolderSettingsForm(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work/azure"})
	press(m, "e")
	f, ok := m.overlay.(*hostForm)
	if !ok || f.mode != folderSettings {
		t.Fatalf("e on a folder should edit its settings: %+v", m.overlay)
	}
	// Fields: User, Port, IdentityFile, ProxyJump...; no Name or HostName.
	if f.fields[0].key != "User" {
		t.Fatalf("first field %q", f.fields[0].key)
	}
	typeText(m, "deploy")
	press(m, "tab", "tab", "tab")
	typeText(m, "bastion")
	press(m, "enter")
	got := fileContent(t, m)
	if !strings.HasSuffix(got, "Host work/azure/*\n\tUser deploy\n\tProxyJump bastion\n") {
		t.Fatalf("file:\n%s", got)
	}
	// ci-1 sets its own User, so only ProxyJump is inherited.
	opts := m.target(m.s.Find("work/azure/ci-1")).SSH().String()
	if !strings.Contains(opts, "User=azureuser -o ServerAliveInterval=30") || !strings.Contains(opts, "ProxyJump=bastion") {
		t.Fatalf("ssh: %s", opts)
	}
	// The details pane says where ProxyJump comes from.
	m.selectPath("work/azure/ci-1")
	if !strings.Contains(m.render(), "↳ work/azure/*") {
		t.Fatal("inherited value not marked in the details pane")
	}
}

func TestTogglesAndRemoteCommand(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "home/mini"})
	press(m, "e")
	f := m.overlay.(*hostForm)
	fa := f.index("ForwardAgent")
	f.setFocus(fa)
	press(m, "space")
	if f.toggles[fa] != "yes" {
		t.Fatalf("toggle %q", f.toggles[fa])
	}
	rc := f.index("RemoteCommand")
	f.setFocus(rc)
	typeText(m, "fish -l")
	press(m, "enter")
	got := fileContent(t, m)
	if !strings.Contains(got, "Host home/mini\n\tHostName 192.168.1.10\n\tUser alice\n\tForwardAgent yes\n\tRemoteCommand fish -l\n\tRequestTTY yes\n") {
		t.Fatalf("file:\n%s", got)
	}
	// Editing again hides the automatic RequestTTY and keeps it on save.
	press(m, "e")
	f = m.overlay.(*hostForm)
	if strings.Contains(f.other.Value(), "RequestTTY") {
		t.Fatalf("other box: %q", f.other.Value())
	}
	press(m, "enter")
	if strings.Count(fileContent(t, m), "RequestTTY yes") != 1 {
		t.Fatalf("file:\n%s", fileContent(t, m))
	}
}

func TestFormScrollsOnShortScreens(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "home/mini"})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 16})
	press(m, "e")
	f := m.overlay.(*hostForm)
	f.setFocus(len(f.fields)) // the other box, at the bottom
	lines := strings.Split(m.render(), "\n")
	if len(lines) != 16 {
		t.Fatalf("%d lines", len(lines))
	}
	joined := m.render()
	if !strings.Contains(joined, "Other directives") || !strings.Contains(joined, "esc") {
		t.Fatal("focused field or footer scrolled out of view")
	}
}

func TestLegacyAskedOnce(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	py := filepath.Join(dir, "python3")
	// A python whose pip has redial 0.9 with dir/redial among its files.
	os.WriteFile(py, []byte("#!/bin/sh\nif [ \"$3\" = show ]; then printf 'Version: 0.9\\nLocation: "+dir+"/lib\\nFiles:\\n  ../redial\\n'; exit 0; fi\necho \"$@\" > "+log+"\n"), 0o755)
	os.WriteFile(filepath.Join(dir, "redial"), []byte("#!"+py+"\nfrom redial.__main__ import main\n"), 0o755)
	old := []legacy.Install{{Script: filepath.Join(dir, "redial"), Python: []string{py}}}

	p := filepath.Join(dir, "sessions")
	os.WriteFile(p, []byte(sessionsFile), 0o600)
	statePath := filepath.Join(dir, "state.json")
	open := func() *Model {
		s, _ := session.Load(p)
		return New(Options{Sessions: s, State: state.Load(statePath, ""), StatePath: statePath, Legacy: old})
	}

	m := open()
	if _, ok := m.overlay.(*confirmDialog); !ok {
		t.Fatal("should ask about the old redial")
	}
	press(m, "n")
	if !state.Load(statePath, "").LegacyAsked {
		t.Fatal("answer not saved")
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("n must not uninstall")
	}
	if m2 := open(); m2.overlay != nil {
		t.Fatal("asked twice")
	}

	os.Remove(statePath)
	m = open()
	press(m, "y")
	b, _ := os.ReadFile(log)
	if strings.TrimSpace(string(b)) != "-m pip uninstall -y redial" || m.statusErr {
		t.Fatalf("uninstall ran with %q, status %q", b, m.status)
	}
}

func modelWith(t *testing.T, content string, st state.State) *Model {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "sessions")
	os.WriteFile(p, []byte(content), 0o600)
	s, err := session.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	m := New(Options{Sessions: s, State: st, StatePath: filepath.Join(dir, "state.json")})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	return m
}

func TestRemoveHostSharingAPathWithAFolder(t *testing.T) {
	m := modelWith(t, "Host lab\n\tHostName 1\n\nHost lab/db\n\tHostName 2\n", state.State{})
	// Select the host row named lab, not the folder.
	for i, r := range m.rows {
		if r.node.Path() == "lab" && !r.node.IsFolder() {
			m.cursor = i
		}
	}
	press(m, "d", "y")
	if got := fileContent(t, m); got != "Host lab/db\n\tHostName 2\n" {
		t.Fatalf("file: %q", got)
	}
}

func TestFailedSaveIsNotWrittenLater(t *testing.T) {
	m := modelWith(t, sessionsFile, state.State{Selected: "work/vps"})
	dir := filepath.Dir(m.s.Path)
	os.Chmod(dir, 0o500) // no new files: the atomic write fails
	press(m, "d", "y")
	os.Chmod(dir, 0o700)
	if !m.statusErr || !strings.Contains(m.status, "Not saved") {
		t.Fatalf("status %q", m.status)
	}
	if m.s.Find("work/vps") == nil {
		t.Fatal("the failed removal is still in memory")
	}
	// The next successful edit must not carry the removal along.
	press(m, "a")
	typeText(m, "new")
	press(m, "tab")
	typeText(m, "9.9.9.9")
	press(m, "enter")
	if !strings.Contains(fileContent(t, m), "Host work/vps\n") {
		t.Fatalf("the failed removal reached the disk:\n%s", fileContent(t, m))
	}
}

func TestFormKeepsUntouchedAndQuotedValues(t *testing.T) {
	m := modelWith(t, "Host h\n\tHostName 1\n\tUser a\n\tLocalForward 127.0.0.1:9000 \"/tmp/a,b.sock\"\n\tRemoteCommand tmux\n\tRequestTTY yes\n\tRequestTTY no\n", state.State{Selected: "h"})
	press(m, "e")
	f := m.overlay.(*hostForm)
	f.inputs[f.index("User")].SetValue("b")
	press(m, "enter")
	want := "Host h\n\tHostName 1\n\tUser b\n\tLocalForward 127.0.0.1:9000 \"/tmp/a,b.sock\"\n\tRemoteCommand tmux\n\tRequestTTY yes\n\tRequestTTY no\n"
	if got := fileContent(t, m); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
	if got := splitList(`1 a:1, 2 "/x,y", 3 b:3`); strings.Join(got, "|") != `1 a:1|2 "/x,y"|3 b:3` {
		t.Fatalf("splitList %q", got)
	}
}

// fakeEditor writes a script that replaces the edited file with content.
func fakeEditor(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "new.conf")
	os.WriteFile(src, []byte(content), 0o600)
	ed := filepath.Join(dir, "my editor")
	os.WriteFile(ed, []byte("#!/bin/sh\n[ \"$1\" = --wait ] && shift\ncp \""+src+"\" \"$1\"\n"), 0o755)
	return ed
}

func runRawEdit(t *testing.T, m *Model) {
	t.Helper()
	_, cmd := m.Update(key("E"))
	if cmd == nil {
		t.Fatalf("E did not start the editor: %q", m.status)
	}
	// Run what ExecProcess would run, then deliver its result.
	n := m.current()
	tmp := filepath.Join(t.TempDir(), "edit.conf")
	os.WriteFile(tmp, []byte(n.Block.Header.Raw), 0o600)
	c := exec.Command("sh", "-c", editor()+` "$1"`, "redial-editor", tmp)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("editor: %v %s", err, out)
	}
	m.Update(rawEditDoneMsg{path: n.Path(), file: tmp, orig: blockText(n)})
}

func TestRawEditRefusesWhenHostChangedMeanwhile(t *testing.T) {
	m := modelWith(t, "Host h\n\tHostName 1\n", state.State{Selected: "h"})
	n := m.current()
	orig := blockText(n)
	// A sync rewrote the host while the editor was open.
	os.WriteFile(m.s.Path, []byte("Host h\n\tHostName 2\n"), 0o600)
	tmp := filepath.Join(t.TempDir(), "edit.conf")
	os.WriteFile(tmp, []byte("Host h\n\tHostName 9\n"), 0o600)
	m.Update(rawEditDoneMsg{path: "h", file: tmp, orig: orig})
	if got := fileContent(t, m); got != "Host h\n\tHostName 2\n" {
		t.Fatalf("newer change overwritten: %q", got)
	}
	if !m.statusErr || !strings.Contains(m.status, tmp) {
		t.Errorf("status %q", m.status)
	}
	if _, err := os.Stat(tmp); err != nil {
		t.Error("the user's edit was deleted")
	}
}

func TestRawEditRefusesCommentAboveHost(t *testing.T) {
	m := modelWith(t, "Host h\n\tHostName 1\n", state.State{Selected: "h"})
	n := m.current()
	tmp := filepath.Join(t.TempDir(), "edit.conf")
	os.WriteFile(tmp, []byte("# note\nHost h\n\tHostName 2\n"), 0o600)
	m.Update(rawEditDoneMsg{path: "h", file: tmp, orig: blockText(n)})
	if got := fileContent(t, m); got != "Host h\n\tHostName 1\n" || !m.statusErr {
		t.Fatalf("comment above Host accepted: %q %q", got, m.status)
	}
	if _, err := os.Stat(tmp); err != nil || !strings.Contains(m.status, tmp) {
		t.Errorf("the refused text was not kept: %v %q", err, m.status)
	}
}

func TestFailedSaveIsRolledBackWithoutReading(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores permissions")
	}
	m, _ := newModel(t, state.State{Selected: "home/mini"})
	before := fileContent(t, m)
	dir := filepath.Dir(m.s.Path)
	// The directory cannot be written (save fails) nor the file read.
	os.Chmod(m.s.Path, 0o000)
	os.Chmod(dir, 0o500)
	m.remove(m.current())
	d, ok := m.overlay.(*confirmDialog)
	if !ok {
		t.Fatalf("no confirm dialog: %T", m.overlay)
	}
	_ = d.onYes(m)
	m.overlay = nil
	os.Chmod(dir, 0o700)
	os.Chmod(m.s.Path, 0o600)
	if m.s.Find("home/mini") == nil {
		t.Fatal("failed removal still applied in memory")
	}
	// A later successful save must not carry the failed removal.
	press(m, "a")
	typeText(m, "lab/x")
	press(m, "tab")
	typeText(m, "10.1.1.1")
	press(m, "enter")
	got := fileContent(t, m)
	if !strings.Contains(got, "Host home/mini") || !strings.HasPrefix(got, before[:20]) {
		t.Fatalf("failed removal persisted:\n%s", got)
	}
}

func TestRawEditKeepsCommentsAndOrder(t *testing.T) {
	m := modelWith(t, "# top\nHost h\n\tHostName 1\n\tUser a\n\nHost other\n\tHostName 2\n", state.State{Selected: "h"})
	t.Setenv("VISUAL", "'"+fakeEditor(t, "Host h\n\t# why: legacy box\n\tIgnoreUnknown UseKeychain\n\tUseKeychain yes\n\tHostName 1\n")+"' --wait")
	runRawEdit(t, m)
	want := "# top\nHost h\n\t# why: legacy box\n\tIgnoreUnknown UseKeychain\n\tUseKeychain yes\n\tHostName 1\n\nHost other\n\tHostName 2\n"
	if got := fileContent(t, m); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

func TestRawEditRejectsBadBlocks(t *testing.T) {
	m := modelWith(t, "Host h\n\tHostName 1\n", state.State{Selected: "h"})
	before := fileContent(t, m)
	for _, bad := range []string{"", "HostName 1\n", "Host a b\n\tHostName 1\n", "Host h\n\tUser x\n", "Host h\n\tHostName 1\nHost g\n\tHostName 2\n"} {
		t.Setenv("VISUAL", "'"+fakeEditor(t, bad)+"'")
		runRawEdit(t, m)
		if !m.statusErr || fileContent(t, m) != before {
			t.Fatalf("%q was accepted: %q", bad, m.status)
		}
	}
}

func TestSearchTakesPaste(t *testing.T) {
	m, _ := newModel(t, state.State{})
	press(m, "/")
	m.Update(tea.PasteMsg{Content: "vps"})
	if m.input.Value() != "vps" || len(m.matches) != 1 {
		t.Fatalf("value %q matches %d", m.input.Value(), len(m.matches))
	}
}

func TestSignalIsAnError(t *testing.T) {
	m, _ := newModel(t, state.State{})
	cmd := exec.Command("sh", "-c", "kill -9 $$")
	err := cmd.Run()
	m.finished(execDoneMsg{what: "ssh", name: "work/vps", err: err})
	if !m.statusErr {
		t.Fatalf("a killed ssh looked normal: %q", m.status)
	}
}

func TestFormEditKeepsEveryComment(t *testing.T) {
	in := "# my hosts\n\n# the build box\nHost ci # nightly\n\tHostName 1\n\t# keep this\n\tUser a\n\n# detached note\n\nHost other\n\tHostName 2\n"
	m := modelWith(t, in, state.State{Selected: "ci"})
	press(m, "e")
	f := m.overlay.(*hostForm)
	f.inputs[f.index("User")].SetValue("b")
	press(m, "enter")
	want := strings.Replace(in, "\tUser a\n", "\tUser b\n", 1)
	if got := fileContent(t, m); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

func TestAdvancedSection(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work/azure/gw-1"})
	press(m, "a")
	f := m.overlay.(*hostForm)
	view := ansi.Strip(m.render())
	if f.advanced || strings.Contains(view, "bastion") || !strings.Contains(view, "▸ Advanced") {
		t.Fatalf("add form should start with the basic fields:\n%s", view)
	}
	// Tab goes Name, HostName, User, Port, Advanced and around.
	for range 4 {
		press(m, "tab")
	}
	if f.focus != f.focusAdvanced() {
		t.Fatalf("focus %d", f.focus)
	}
	press(m, "tab")
	if f.focus != 0 {
		t.Fatalf("tab past Advanced should wrap to Name, got %d", f.focus)
	}
	press(m, "shift+tab")
	press(m, "enter")
	if !f.advanced || !strings.Contains(ansi.Strip(m.render()), "bastion") {
		t.Fatal("enter on Advanced should open it")
	}

	// A host with a hidden value opens with the section open.
	m.overlay = nil
	m.selectPath("work/azure/ci-1") // has ServerAliveInterval in the other box
	press(m, "e")
	if !m.overlay.(*hostForm).advanced {
		t.Fatal("a host with advanced values must not hide them")
	}
	m.overlay = nil
	m.selectPath("home/mini")
	press(m, "e")
	if m.overlay.(*hostForm).advanced {
		t.Fatal("a host with only basic values starts collapsed")
	}
}

func TestCopyKeys(t *testing.T) {
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip")
	for _, name := range []string{"pbcopy", "xclip"} {
		os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\ncat > "+clip+"\n"), 0o755)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SSH_TTY", "")
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("DISPLAY", ":0")

	m := modelWith(t, "Host work/*\n\tUser deploy\n\tProxyJump bastion\n\nHost work/web\n\tHostName 10.0.0.1\n\tPort 2222\n", state.State{Selected: "work/web"})
	press(m, "y")
	if b, _ := os.ReadFile(clip); string(b) != "deploy@10.0.0.1:2222" || !strings.Contains(m.status, "Copied deploy@10.0.0.1:2222") {
		t.Fatalf("y copied %q, status %q", b, m.status)
	}
	press(m, "Y")
	if b, _ := os.ReadFile(clip); string(b) != "ssh -p 2222 -J bastion -- deploy@10.0.0.1" {
		t.Fatalf("Y copied %q", b)
	}
	m.selectPath("work")
	press(m, "y")
	if !m.statusErr {
		t.Fatal("copying a folder should say to pick a host")
	}

	// Inside an SSH session the terminal copies (OSC 52).
	t.Setenv("SSH_TTY", "/dev/pts/0")
	m.selectPath("work/web")
	if _, cmd := m.Update(key("y")); cmd == nil || !strings.Contains(m.status, "through the terminal") {
		t.Fatalf("status %q", m.status)
	}
}

func TestDialogTextIsWrappedNotCut(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work/vps"})
	m.Update(tea.WindowSizeMsg{Width: 50, Height: 24})
	m.overlay = &confirmDialog{title: "t", message: []string{"Remove work/azure and the 2 hosts in it? This cannot be undone from redial."}, onYes: func(*Model) error { return nil }}
	view := ansi.Strip(m.render())
	if !strings.Contains(view, "undone from") || !strings.Contains(view, "redial.") || strings.Contains(view, "…") {
		t.Fatalf("message cut:\n%s", view)
	}
	for _, l := range strings.Split(m.render(), "\n") {
		if ansi.StringWidth(l) > 50 {
			t.Fatalf("line wider than the screen: %q", ansi.Strip(l))
		}
	}
	if got := wrapText("  /a/very/long/path/without/spaces/at/all", 12); len(got) < 3 || !strings.HasPrefix(got[1], "  ") {
		t.Fatalf("wrapText %q", got)
	}
}

func TestDuplicateHost(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work/azure/ci-1"})
	press(m, "D")
	f, ok := m.overlay.(*hostForm)
	if !ok {
		t.Fatal("D should open the form")
	}
	if f.name() != "work/azure/ci-2" || f.title != "Duplicate work/azure/ci-1" {
		t.Fatalf("name %q title %q", f.name(), f.title)
	}
	press(m, "enter")
	if m.overlay != nil {
		t.Fatalf("not saved: %s", f.err)
	}
	got := fileContent(t, m)
	want := "Host work/azure/ci-1\n\tHostName 10.0.0.4\n\tUser azureuser\n\tServerAliveInterval 30\n\tPubkeyAcceptedAlgorithms +ssh-rsa,ssh-ed25519,ecdsa-sha2-nistp256\n\nHost work/azure/ci-2\n"
	if !strings.Contains(got, want) {
		t.Fatalf("duplicate not right after the original:\n%s", got)
	}
	n := m.s.Find("work/azure/ci-2")
	if n == nil || n.Block.Get("HostName") != "10.0.0.4" || n.Block.Get("ServerAliveInterval") != "30" ||
		!strings.Contains(n.Block.Get("PubkeyAcceptedAlgorithms"), "ssh-ed25519") {
		t.Fatalf("settings not copied: %+v", n)
	}
	if c := m.current(); c == nil || c.Path() != "work/azure/ci-2" {
		t.Error("cursor not on the new host")
	}
	// From ci-1 again: ci-2 is taken, so ci-3, placed after ci-2.
	m.selectPath("work/azure/ci-1")
	press(m, "D")
	if f := m.overlay.(*hostForm); f.name() != "work/azure/ci-3" {
		t.Fatalf("second duplicate named %q", f.name())
	}
	press(m, "enter")
	var order []string
	for _, c := range m.s.Find("work/azure").Children {
		order = append(order, c.Name)
	}
	if strings.Join(order, " ") != "ci-1 ci-2 ci-3 gw-1" {
		t.Errorf("order %v", order)
	}
}

func TestDuplicateIntoOtherFolderAppends(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "home/mini"})
	press(m, "D")
	f := m.overlay.(*hostForm)
	f.inputs[0].SetValue("lab/mini")
	press(m, "enter")
	if m.overlay != nil {
		t.Fatalf("not saved: %s", f.err)
	}
	if got := fileContent(t, m); !strings.HasSuffix(got, "Host lab/mini\n\tHostName 192.168.1.10\n\tUser alice\n") {
		t.Fatalf("not appended:\n%s", got)
	}
}

func TestDuplicateFolder(t *testing.T) {
	m, _ := newModel(t, state.State{Selected: "work"})
	press(m, "D")
	if m.overlay != nil || !m.statusErr {
		t.Error("D on a folder should only say it needs a host")
	}
}

func TestNextName(t *testing.T) {
	m, _ := newModel(t, state.State{})
	cases := map[string]string{
		"work/azure/ci-1": "work/azure/ci-2",
		"home/mini":       "home/mini-2",
		"work/vps":        "work/vps-2",
		"db09":            "db10",
		"lab/x007":        "lab/x008",
		"lab/7":           "lab/7-2",
	}
	for in, want := range cases {
		if got, _ := m.nextName(in); got != want {
			t.Errorf("nextName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFormKeepsUntouchedValuesExactly(t *testing.T) {
	src := "Host h\n\tHostName 192.0.2.34\n\tPort 2222 # office\n\tSetEnv GREETING=\"a\tb\"\n\tUser old\n"
	m := modelWith(t, src, state.State{Selected: "h"})
	press(m, "e")
	f, ok := m.overlay.(*hostForm)
	if !ok {
		t.Fatal("no form")
	}
	f.inputs[f.index("User")].SetValue("new")
	press(m, "enter")
	if m.overlay != nil {
		t.Fatalf("not saved: %s", f.err)
	}
	got := fileContent(t, m)
	for _, want := range []string{"Port 2222 # office", "SetEnv GREETING=\"a\tb\"", "User new"} {
		if !strings.Contains(got, want) {
			t.Errorf("file lacks %q:\n%q", want, got)
		}
	}
}

func TestFormKeepsLookAlikeLinesApart(t *testing.T) {
	src := "Host h\n\tHostName 1\n\tSetEnv NOTE=\"a\tb\"\n\tSetEnv NOTE=\"a    b\"\n\tUser old\n"
	m := modelWith(t, src, state.State{Selected: "h"})
	press(m, "e")
	f := m.overlay.(*hostForm)
	f.inputs[f.index("User")].SetValue("new")
	press(m, "enter")
	if m.overlay != nil {
		t.Fatalf("not saved: %s", f.err)
	}
	got := fileContent(t, m)
	if !strings.Contains(got, "SetEnv NOTE=\"a\tb\"\n\tSetEnv NOTE=\"a    b\"\n") {
		t.Fatalf("look-alike lines changed:\n%q", got)
	}
}

func TestFailedRenameRestoresFolderState(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores permissions")
	}
	m, _ := newModel(t, state.State{Selected: "work/vps", Collapsed: []string{"work/azure"}, EmptyFolders: []string{"work/empty"}})
	dir := filepath.Dir(m.s.Path)
	os.Chmod(dir, 0o500)
	defer os.Chmod(dir, 0o700)
	m.s.SetEmptyFolders([]string{"work/empty"})
	m.selectPath("work")
	m.renameFolder(m.current())
	d := m.overlay.(*inputDialog)
	_ = d.onOK(m, "job")
	os.Chmod(dir, 0o700)
	if !m.statusErr {
		t.Fatalf("save did not fail: %q", m.status)
	}
	if strings.Join(m.st.Collapsed, ",") != "work/azure" {
		t.Errorf("collapsed state kept the failed rename: %v", m.st.Collapsed)
	}
	if got := strings.Join(m.s.EmptyFolders(), ","); got != "work/empty" {
		t.Errorf("empty folders kept the failed rename: %s", got)
	}
}

func TestFormKeepsOrderOfRepeatedOption(t *testing.T) {
	m := modelWith(t, "Host h\n\tHostName 192.0.2.1\n\tForwardX11 no # direct\n\tForwardX11 yes\n", state.State{Selected: "h"})
	f := newHostForm(m.s.Find("h"), "")
	f.inputs[f.index("HostName")].SetValue("192.0.2.2")
	dirs, err := f.directives()
	if err != nil {
		t.Fatal(err)
	}
	var x11 []string
	for _, d := range dirs {
		if strings.EqualFold(d.Key, "ForwardX11") {
			x11 = append(x11, d.Value)
		}
	}
	if len(x11) != 2 || !strings.HasPrefix(x11[0], "no") || x11[1] != "yes" {
		t.Fatalf("ForwardX11 values %q: the first must stay first", x11)
	}
}

func TestFormKeepsToggleText(t *testing.T) {
	m := modelWith(t, "Host h\n\tHostName 192.0.2.1\n\tForwardX11 NO\n", state.State{Selected: "h"})
	f := newHostForm(m.s.Find("h"), "")
	f.inputs[f.index("HostName")].SetValue("192.0.2.2")
	dirs, err := f.directives()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if d.Key == "ForwardX11" && d.Value != "NO" {
			t.Fatalf("untouched toggle written as %q", d.Value)
		}
	}
}
