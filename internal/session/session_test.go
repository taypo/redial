package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/taypo/redial/internal/sshconfig"
)

const fixture = `# my hosts

Host home/mini
	HostName 192.168.1.10

Host work/azure/ci-1
	HostName 10.0.0.4

Host *
	ServerAliveInterval 30

Host work/azure/ci-2
	HostName 10.0.0.5

Host work/vps
	HostName 192.0.2.34

Host top
	HostName 198.51.100.78
`

// dirs builds directives from key, value pairs.
func dirs(kv ...string) []sshconfig.DirectiveKV {
	var out []sshconfig.DirectiveKV
	for i := 0; i+1 < len(kv); i += 2 {
		out = append(out, sshconfig.DirectiveKV{Key: kv[i], Value: kv[i+1]})
	}
	return out
}

func load(t *testing.T, content string) *Sessions {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sessions")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// render draws the tree as "folder/" and "host" lines, indented by depth.
func render(n *Node, depth int, b *strings.Builder) {
	for _, c := range n.Children {
		b.WriteString(strings.Repeat("  ", depth) + c.Name)
		if c.IsFolder() {
			b.WriteString("/")
		}
		b.WriteString("\n")
		if c.IsFolder() {
			render(c, depth+1, b)
		}
	}
}

func tree(s *Sessions) string {
	var b strings.Builder
	render(s.Root, 0, &b)
	return b.String()
}

func saved(t *testing.T, s *Sessions) string {
	t.Helper()
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestTree(t *testing.T) {
	s := load(t, fixture)
	want := "home/\n  mini\nwork/\n  azure/\n    ci-1\n    ci-2\n  vps\ntop\n"
	if got := tree(s); got != want {
		t.Fatalf("got\n%swant\n%s", got, want)
	}
	if n := s.Find("work/azure/ci-2"); n == nil || n.Block.Get("HostName") != "10.0.0.5" || n.Path() != "work/azure/ci-2" {
		t.Fatalf("Find failed: %+v", n)
	}
	if s.Find("work/nope") != nil {
		t.Fatal("found a missing node")
	}
}

func TestLoadMissingFile(t *testing.T) {
	s, err := Load(filepath.Join(t.TempDir(), "none"))
	if err != nil || len(s.Root.Children) != 0 {
		t.Fatalf("err %v children %d", err, len(s.Root.Children))
	}
}

func TestAddHost(t *testing.T) {
	s := load(t, fixture)
	n, err := s.AddHost("work/azure/ci-3", dirs("HostName", "10.0.0.6", "User", "u"))
	if err != nil {
		t.Fatal(err)
	}
	if n.Path() != "work/azure/ci-3" {
		t.Fatalf("path %q", n.Path())
	}
	if got := saved(t, s); !strings.HasSuffix(got, "\tHostName 198.51.100.78\n\nHost work/azure/ci-3\n\tHostName 10.0.0.6\n\tUser u\n") {
		t.Fatalf("file:\n%s", got)
	}

	for _, bad := range []string{"home/mini", "top/child", "a b", "/x", "x/", "a//b", "-x", "u@h", "w*"} {
		if _, err := s.AddHost(bad, nil); err == nil {
			t.Errorf("AddHost(%q) should fail", bad)
		}
	}
}

func TestEditHost(t *testing.T) {
	s := load(t, fixture)
	n, err := s.EditHost(s.Find("home/mini"), "home/mini-2", dirs("HostName", "192.168.1.11", "Port", "2222"))
	if err != nil {
		t.Fatal(err)
	}
	if n.Path() != "home/mini-2" || n.Block.Get("Port") != "2222" {
		t.Fatalf("got %s port %s", n.Path(), n.Block.Get("Port"))
	}
	if got := saved(t, s); !strings.HasPrefix(got, "# my hosts\n\nHost home/mini-2\n\tHostName 192.168.1.11\n\tPort 2222\n\nHost work/azure/ci-1\n") {
		t.Fatalf("file:\n%s", got)
	}
	if _, err := s.EditHost(s.Find("home/mini-2"), "top", nil); err == nil {
		t.Fatal("renaming onto an existing host should fail")
	}
}

func TestRemoveFolder(t *testing.T) {
	s := load(t, fixture)
	if err := s.Remove(s.Find("work/azure")); err != nil {
		t.Fatal(err)
	}
	if got, want := tree(s), "home/\n  mini\nwork/\n  vps\ntop\n"; got != want {
		t.Fatalf("got\n%s", got)
	}
	got := saved(t, s)
	if strings.Contains(got, "ci-1") || strings.Contains(got, "ci-2") || !strings.Contains(got, "Host *\n\tServerAliveInterval 30\n") {
		t.Fatalf("file:\n%s", got)
	}
}

func TestRenameFolder(t *testing.T) {
	s := load(t, fixture)
	n, err := s.RenameFolder(s.Find("work/azure"), "cloud/az")
	if err != nil {
		t.Fatal(err)
	}
	if n.Path() != "cloud/az" {
		t.Fatalf("path %q", n.Path())
	}
	got := saved(t, s)
	for _, want := range []string{"Host cloud/az/ci-1\n", "Host cloud/az/ci-2\n", "Host work/vps\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if _, err := s.RenameFolder(s.Find("cloud"), "cloud/az/x"); err == nil {
		t.Error("moving a folder into itself should fail")
	}
	if _, err := s.RenameFolder(s.Find("cloud"), "home"); err == nil {
		t.Error("renaming onto an existing folder should fail")
	}
}

func TestMove(t *testing.T) {
	s := load(t, fixture)
	if !s.Move(s.Find("work/azure/ci-2"), -1) {
		t.Fatal("move failed")
	}
	if got, want := tree(s), "home/\n  mini\nwork/\n  azure/\n    ci-2\n    ci-1\n  vps\ntop\n"; got != want {
		t.Fatalf("got\n%s", got)
	}
	// Moving a folder moves all its hosts; the wildcard block stays in place.
	if !s.Move(s.Find("work"), -1) {
		t.Fatal("folder move failed")
	}
	if got, want := tree(s), "work/\n  azure/\n    ci-2\n    ci-1\n  vps\nhome/\n  mini\ntop\n"; got != want {
		t.Fatalf("got\n%s", got)
	}
	got := saved(t, s)
	want := "# my hosts\n\nHost work/azure/ci-2\n\tHostName 10.0.0.5\n\nHost work/azure/ci-1\n\tHostName 10.0.0.4\n\nHost *\n\tServerAliveInterval 30\n\nHost work/vps\n\tHostName 192.0.2.34\n\nHost home/mini\n\tHostName 192.168.1.10\n\nHost top\n\tHostName 198.51.100.78\n"
	if got != want {
		t.Fatalf("file:\n%s\nwant:\n%s", got, want)
	}
	if s.Move(s.Find("work"), -1) {
		t.Fatal("moving the first node up should do nothing")
	}
}

func TestEmptyFolders(t *testing.T) {
	s := load(t, fixture)
	if _, err := s.AddFolder("lab/gpu"); err != nil {
		t.Fatal(err)
	}
	if s.Find("lab/gpu") == nil {
		t.Fatal("empty folder not shown")
	}
	if got := s.EmptyFolders(); len(got) != 1 || got[0] != "lab/gpu" {
		t.Fatalf("empty folders %v", got)
	}
	if strings.Contains(saved(t, s), "lab") {
		t.Fatal("empty folder written to the file")
	}
	if _, err := s.AddHost("lab/gpu/box", dirs("HostName", "x")); err != nil {
		t.Fatal(err)
	}
	if got := s.EmptyFolders(); len(got) != 0 {
		t.Fatalf("folder with a host still empty: %v", got)
	}
}

func TestUnmanagedBlocksAreHidden(t *testing.T) {
	s := load(t, "Host a b\n\tUser x\n\nHost bad name\n\nMatch all\n\tUser y\n\nHost ok\n\tHostName h\n")
	if got := tree(s); got != "ok\n" {
		t.Fatalf("got %q", got)
	}
}

func TestExternal(t *testing.T) {
	s := load(t, fixture)
	ext := sshconfig.Parse([]byte("Host orb\n\tHostName 127.0.0.1\n"))
	s.SetExternal([]External{{Name: "orb", Block: ext.Find("orb")}})
	n := s.Find("ssh config/orb")
	if n == nil || !n.ReadOnly || n.IsFolder() {
		t.Fatalf("external host: %+v", n)
	}
	if err := s.Remove(n); err == nil {
		t.Fatal("removing a read-only host should fail")
	}
	if s.Move(s.Find(ExternalFolder), -1) {
		t.Fatal("the read-only folder should not move")
	}
	if s.Move(s.Find("top"), 1) {
		t.Fatal("a host should not move below the read-only folder")
	}
	if strings.Contains(saved(t, s), "orb") {
		t.Fatal("external host written to the sessions file")
	}
	// Edits rebuild the tree; the external folder stays last.
	if _, err := s.AddHost("new", dirs("HostName", "x")); err != nil {
		t.Fatal(err)
	}
	last := s.Root.Children[len(s.Root.Children)-1]
	if last.Name != ExternalFolder {
		t.Fatalf("last folder is %q", last.Name)
	}
}

func TestSaveRefusesExternalChange(t *testing.T) {
	s := load(t, fixture)
	if _, err := s.AddHost("new", dirs("HostName", "x")); err != nil {
		t.Fatal(err)
	}
	other := fixture + "\nHost from-another-redial\n\tHostName y\n"
	os.WriteFile(s.Path, []byte(other), 0o600)
	if err := s.Save(); !errors.Is(err, ErrChanged) {
		t.Fatalf("Save over an external change: %v", err)
	}
	if b, _ := os.ReadFile(s.Path); string(b) != other {
		t.Fatal("the external change was overwritten")
	}
	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}
	if s.Find("from-another-redial") == nil || s.Find("new") != nil {
		t.Fatal("reload should show the file as it is on disk")
	}
	if err := s.Save(); err != nil {
		t.Fatalf("save after reload: %v", err)
	}
}

func TestOldNamesAndSkipped(t *testing.T) {
	s := load(t, "Host old/root@box\n\tHostName 1.1.1.1\n\nHost a b\n\nHost x/\n\nHost dup\n\nHost dup\n\nHost *\n\tUser u\n")
	if s.Find("old/root@box") == nil {
		t.Fatal("a redial 0.x name with @ should still be shown")
	}
	if got := s.Skipped(); got != 3 {
		t.Fatalf("skipped = %d, want 3 (several names, empty folder, duplicate)", got)
	}
}

const withFolders = `Host work/azure/ci-1
	HostName 10.0.0.4
	User root

Host work/azure/ci-2
	HostName 10.0.0.5

Host work/*
	User deploy
	ProxyJump bastion
	LocalForward 1 a:1

Host work/azure/*
	ProxyJump azure-bastion
	ServerAliveInterval 30

Host home/nas
	HostName 1.1.1.1
`

func keys(dirs []sshconfig.DirectiveKV) string {
	var parts []string
	for _, d := range dirs {
		parts = append(parts, d.Key+"="+d.Value)
	}
	return strings.Join(parts, " ")
}

func TestOptionsInheritFolderSettings(t *testing.T) {
	s := load(t, withFolders)
	got := keys(s.Options(s.Find("work/azure/ci-1")))
	// Nearest folder first; values the host or a nearer folder sets are left out.
	want := "HostName=10.0.0.4 User=root ProxyJump=azure-bastion ServerAliveInterval=30 LocalForward=1 a:1"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	in := s.Inherited(s.Find("work/azure/ci-1"))
	over := map[string]bool{}
	for _, i := range in {
		over[i.Key+"@"+i.From] = i.Overridden
	}
	if !over["User@work/*"] || !over["ProxyJump@work/*"] || over["ProxyJump@work/azure/*"] || over["LocalForward@work/*"] {
		t.Fatalf("overridden flags: %v", over)
	}
	if got := keys(s.Options(s.Find("home/nas"))); got != "HostName=1.1.1.1" {
		t.Fatalf("home/nas got %s", got)
	}
	if s.Skipped() != 0 {
		t.Fatalf("wildcard blocks counted as skipped: %d", s.Skipped())
	}
}

func TestFolderSettingsFollowRenameAndRemove(t *testing.T) {
	s := load(t, withFolders)
	if s.FolderSettings("work/azure") == nil {
		t.Fatal("settings block not found")
	}
	if _, err := s.RenameFolder(s.Find("work"), "job"); err != nil {
		t.Fatal(err)
	}
	got := saved(t, s)
	for _, want := range []string{"Host job/*\n", "Host job/azure/*\n", "Host job/azure/ci-1\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	if err := s.Remove(s.Find("job/azure")); err != nil {
		t.Fatal(err)
	}
	got = saved(t, s)
	if strings.Contains(got, "job/azure") || !strings.Contains(got, "Host job/*\n") {
		t.Fatalf("after remove:\n%s", got)
	}
}

func TestSetFolderSettings(t *testing.T) {
	s := load(t, fixture)
	if err := s.SetFolderSettings(s.Find("work/azure"), dirs("User", "deploy")); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(saved(t, s), "\nHost work/azure/*\n\tUser deploy\n") {
		t.Fatalf("file:\n%s", saved(t, s))
	}
	if got := keys(s.Options(s.Find("work/azure/ci-1"))); got != "HostName=10.0.0.4 User=deploy ServerAliveInterval=30" {
		t.Fatalf("options %s", got)
	}
	s.SetFolderSettings(s.Find("work/azure"), dirs("User", "ops"))
	if !strings.Contains(saved(t, s), "Host work/azure/*\n\tUser ops\n") {
		t.Fatal("not updated")
	}
	s.SetFolderSettings(s.Find("work/azure"), nil)
	if strings.Contains(saved(t, s), "work/azure/*") {
		t.Fatal("empty settings should remove the block")
	}
}

func TestMoveTouchesOnlyTheSwappedBlocks(t *testing.T) {
	in := "Host A/one\n\tHostName 1\n\nHost B/one\n\tHostName 2\n\nHost A/two\n\tHostName 3\nMatch all\n\tUser m\n\nHost C/x\n\tHostName 4\n\nHost C/y\n\tHostName 5\n"
	s := load(t, in)
	if !s.Move(s.Find("C/y"), -1) {
		t.Fatal("move failed")
	}
	want := "Host A/one\n\tHostName 1\n\nHost B/one\n\tHostName 2\n\nHost A/two\n\tHostName 3\nMatch all\n\tUser m\n\nHost C/y\n\tHostName 5\n\nHost C/x\n\tHostName 4\n"
	if got := saved(t, s); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestEmptyFolderDoesNotMove(t *testing.T) {
	s := load(t, fixture)
	s.AddFolder("zzz")
	if s.Move(s.Find("zzz"), -1) {
		t.Fatal("an empty folder has no place in the file to move")
	}
}

func TestNearestFolderWinsWhateverTheFileOrder(t *testing.T) {
	// work/azure/* comes first in the file this time.
	s := load(t, "Host work/azure/*\n\tProxyJump azure\n\nHost work/*\n\tProxyJump outer\n\tUser deploy\n\nHost work/azure/ci\n\tHostName 1\n\nHost work/web\n\tHostName 2\n")
	if got := keys(s.Options(s.Find("work/azure/ci"))); got != "HostName=1 ProxyJump=azure User=deploy" {
		t.Fatalf("ci: %s", got)
	}
	if got := keys(s.Options(s.Find("work/web"))); got != "HostName=2 ProxyJump=outer User=deploy" {
		t.Fatalf("web: %s", got)
	}
}

func TestIncludeIsNotPassedToSSH(t *testing.T) {
	s := load(t, "Host a\n\tHostName 1\n\tInclude /dev/null\n\nMatch all\n\tUser x\n")
	if got := keys(s.Options(s.Find("a"))); got != "HostName=1" {
		t.Fatalf("got %s", got)
	}
	if s.MatchBlocks() != 1 {
		t.Fatalf("match blocks %d", s.MatchBlocks())
	}
}

func TestRenameOntoExistingSettingsIsRefused(t *testing.T) {
	s := load(t, fixture+"\nHost archive/*\n\tUser old\n")
	if _, err := s.RenameFolder(s.Find("work"), "archive"); err == nil {
		t.Fatal("renaming onto a folder that only has settings must fail")
	}
}

func TestHostAndFolderWithTheSamePath(t *testing.T) {
	s := load(t, "Host lab\n\tHostName 1\n\nHost lab/db\n\tHostName 2\n")
	if h := s.FindHost("lab"); h == nil || h.IsFolder() {
		t.Fatalf("FindHost: %+v", h)
	}
	if f := s.FindFolder("lab"); f == nil || !f.IsFolder() {
		t.Fatalf("FindFolder: %+v", f)
	}
	if err := s.Remove(s.FindHost("lab")); err != nil {
		t.Fatal(err)
	}
	if got := saved(t, s); got != "Host lab/db\n\tHostName 2\n" {
		t.Fatalf("removing the host lab took more: %q", got)
	}
}

func TestUnreadableFileCountsAsChanged(t *testing.T) {
	s := load(t, "")
	os.Remove(s.Path)
	if err := os.Mkdir(s.Path, 0o700); err != nil { // a directory cannot be read as a file
		t.Fatal(err)
	}
	if !s.ChangedOnDisk() {
		t.Fatal("an unreadable file must count as changed")
	}
	if err := s.Save(); err == nil {
		t.Fatal("save over an unreadable file must fail")
	}
}

func TestConcurrentSavesDoNotLoseEdits(t *testing.T) {
	a := load(t, fixture)
	b, err := Load(a.Path)
	if err != nil {
		t.Fatal(err)
	}
	a.AddHost("from-a", dirs("HostName", "1"))
	b.AddHost("from-b", dirs("HostName", "2"))
	errs := make(chan error, 2)
	go func() { errs <- a.Save() }()
	go func() { errs <- b.Save() }()
	e1, e2 := <-errs, <-errs
	// Exactly one wins; the other is told the file changed.
	if (e1 == nil) == (e2 == nil) || (!errors.Is(e1, ErrChanged) && !errors.Is(e2, ErrChanged)) {
		t.Fatalf("errors: %v, %v", e1, e2)
	}
	got, _ := os.ReadFile(a.Path)
	if strings.Contains(string(got), "from-a") == strings.Contains(string(got), "from-b") {
		t.Fatalf("file:\n%s", got)
	}
}

func TestAddressIncludesFolderSettings(t *testing.T) {
	s := load(t, "Host work/*\n\tUser deploy\n\tPort 2222\n\nHost work/web\n\tHostName 10.0.0.1\n\nHost work/db\n\tHostName \"10.0.0.2\"\n\tPort 22\n")
	if got := s.Address(s.Find("work/web")); got != "deploy@10.0.0.1:2222" {
		t.Fatalf("web: %q", got)
	}
	if got := s.Address(s.Find("work/db")); got != "deploy@10.0.0.2" {
		t.Fatalf("db: %q", got)
	}
}

func TestRenameFolderWithCommentedDefaults(t *testing.T) {
	s := load(t, "Host work/* # defaults\n\tProxyJump bastion\n\nHost work/web\n\tHostName 1\n")
	if _, err := s.RenameFolder(s.FindFolder("work"), "job"); err != nil {
		t.Fatal(err)
	}
	b := s.FolderSettings("job")
	if b == nil {
		t.Fatalf("defaults lost:\n%s", s.File.Bytes())
	}
	if got := string(s.File.Bytes()); !strings.Contains(got, "Host job/* # defaults\n") {
		t.Fatalf("header:\n%s", got)
	}
	inherited := false
	for _, in := range s.Inherited(s.Find("job/web")) {
		if strings.EqualFold(in.Key, "ProxyJump") {
			inherited = true
		}
	}
	if !inherited {
		t.Error("renamed host no longer inherits ProxyJump")
	}
}

func TestMalformedHeaderIsNotAHost(t *testing.T) {
	s := load(t, "Host good \"unclosed\n\tHostName 1\n\nHost ok\n\tHostName 2\n")
	if s.Find("good") != nil {
		t.Error("a header ssh rejects shows up as a host")
	}
	if s.Find("ok") == nil {
		t.Error("the valid host is missing")
	}
}

func TestTopLevelOptionsCounted(t *testing.T) {
	s := load(t, "Port 2200\n# c\nUser x\n\nHost a\n\tHostName 1\n")
	if s.TopLevel() != 2 {
		t.Errorf("TopLevel = %d", s.TopLevel())
	}
}

func TestCheckStopsSave(t *testing.T) {
	s := load(t, "Host a\n\tHostName 1\n")
	s.Check = func() error { return errors.New("clone is broken") }
	if _, err := s.AddHost("b", []sshconfig.DirectiveKV{{Key: "HostName", Value: "2"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("save went through: %v", err)
	}
	if b, _ := os.ReadFile(s.Path); string(b) != "Host a\n\tHostName 1\n" {
		t.Fatalf("file written: %q", b)
	}
}

func TestExistingIncludeDoesNotBlockEdits(t *testing.T) {
	s := load(t, "Host a\n\tHostName 1\n\tInclude ~/.ssh/work.conf\n\nHost w/*\n\tInclude ~/.ssh/w.conf\n\nHost w/x\n\tHostName 2\n")
	n := s.Find("a")
	dirs := append(n.Block.Directives(), sshconfig.DirectiveKV{Key: "User", Value: "me"})
	if _, err := s.EditHost(n, "a", dirs); err != nil {
		t.Fatalf("edit refused: %v", err)
	}
	f := s.FindFolder("w")
	fd := append(s.FolderSettings("w").Directives(), sshconfig.DirectiveKV{Key: "User", Value: "me"})
	if err := s.SetFolderSettings(f, fd); err != nil {
		t.Fatalf("folder edit refused: %v", err)
	}
	// A new Include is still refused.
	n = s.Find("a")
	if _, err := s.EditHost(n, "a", append(n.Block.Directives(), sshconfig.DirectiveKV{Key: "Include", Value: "/etc/x"})); err == nil {
		t.Error("new Include accepted")
	}
}

func TestDuplicateNamesGoWithTheirHost(t *testing.T) {
	const dup = "Host work/api\n\tHostName 192.0.2.1\n\nHost work/db\n\tHostName 192.0.2.2\n\nHost work/api\n\tHostName 192.0.2.9\n\nHost top\n\tHostName 192.0.2.3\n"
	s := load(t, dup)
	if err := s.Remove(s.Find("work/api")); err != nil {
		t.Fatal(err)
	}
	if s.Find("work/api") != nil {
		t.Fatal("the duplicate came back after removing work/api")
	}

	s = load(t, dup)
	if _, err := s.RenameFolder(s.Find("work"), "prod"); err != nil {
		t.Fatal(err)
	}
	if s.Find("work") != nil {
		t.Fatalf("work is still there:\n%s", tree(s))
	}
	if n := strings.Count(saved(t, s), "Host prod/api\n"); n != 2 {
		t.Fatalf("%d prod/api blocks:\n%s", n, saved(t, s))
	}

	s = load(t, dup)
	if err := s.Remove(s.Find("work")); err != nil {
		t.Fatal(err)
	}
	if got := saved(t, s); got != "Host top\n\tHostName 192.0.2.3\n" {
		t.Fatalf("left:\n%s", got)
	}
}

func TestRenameHostTakesDuplicates(t *testing.T) {
	s := load(t, "Host work/api\n\tHostName 192.0.2.1\n\nHost work/api\n\tHostName 192.0.2.9\n")
	n := s.Find("work/api")
	if _, err := s.EditHost(n, "work/api-v2", n.Block.Directives()); err != nil {
		t.Fatal(err)
	}
	if s.Find("work/api") != nil {
		t.Fatalf("the old name came back:\n%s", saved(t, s))
	}
}

func TestRawRenameTakesDuplicates(t *testing.T) {
	s := load(t, "Host work/api\n\tHostName 192.0.2.1\n\nHost work/api\n\tHostName 192.0.2.9\n")
	src := sshconfig.Parse([]byte("Host work/api-v2\n\tHostName 192.0.2.1\n"))
	if _, err := s.ReplaceHost(s.Find("work/api"), src.Hosts()[0]); err != nil {
		t.Fatal(err)
	}
	if s.Find("work/api") != nil {
		t.Fatalf("the old name came back:\n%s", saved(t, s))
	}
}
