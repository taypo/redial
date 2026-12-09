package importer

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"

	"github.com/taypo/redial/internal/connect"
	"github.com/taypo/redial/internal/session"
)

// userConfig is a ~/.ssh/config in the shape the issue describes: wildcard
// blocks carry the user, key and bastion, concrete ones a few overrides.
const userConfig = `# my ssh config
Host *.corp
    User me
    IdentityFile ~/.ssh/corp
    ProxyJump bastion

Host web1.corp
    Port 2222
    # first value wins: User me above
    User other

Host db db-replica
    HostName %h.internal
    User postgres

Host pct
    HostName 192.0.2.77
    LocalCommand echo 100%%

Host !legacy* old-*
    ForwardAgent yes

Host bastion
    HostName 203.0.113.1
    User jump

Host *
    ServerAliveInterval 30
    IdentityFile ~/.ssh/id_ed25519
`

func write(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func loadConfig(t *testing.T, home, content string) *Config {
	t.Helper()
	p := write(t, filepath.Join(home, ".ssh", "config"), content)
	c, err := LoadConfig(p, home)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func options(c Candidate) []string {
	var out []string
	for _, o := range c.Options {
		out = append(out, o.Key+" "+o.Value)
	}
	return out
}

func byName(cands []Candidate, name string) Candidate {
	for _, c := range cands {
		if c.Name == name {
			return c
		}
	}
	return Candidate{}
}

func TestFromConfigResolvesLikeSSH(t *testing.T) {
	home := t.TempDir()
	c := loadConfig(t, home, userConfig)
	var names []string
	for _, n := range c.Names() {
		names = append(names, n.Name)
	}
	if want := []string{"web1.corp", "db", "db-replica", "pct", "bastion"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("names %v, want %v (patterns and negations are not names)", names, want)
	}

	cands := FromConfig(c, true, c)
	for name, want := range map[string][]string{
		// HostName added; User from *.corp wins (it comes first); Host * is
		// left to ssh, which still reads the file, except for the keys
		// that add up, which keep their order once the host has its own.
		"web1.corp":  {"HostName web1.corp", "User me", "Port 2222", "IdentityFile ~/.ssh/corp", "ProxyJump bastion", "IdentityFile ~/.ssh/id_ed25519"},
		"db":         {"HostName db.internal", "User postgres"},
		"db-replica": {"HostName db-replica.internal", "User postgres"},
		"bastion":    {"HostName 203.0.113.1", "User jump"},
	} {
		if got := options(byName(cands, name)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if from := byName(cands, "web1.corp").Options[1].From; from != "~/.ssh/config:3 (Host *.corp)" {
		t.Errorf("User from %q", from)
	}

	// Another file: ssh will not read it, so what it gives every host is
	// carried too.
	other := FromConfig(c, false, nil)
	want := []string{"HostName web1.corp", "User me", "Port 2222", "IdentityFile ~/.ssh/corp", "ProxyJump bastion", "ServerAliveInterval 30", "IdentityFile ~/.ssh/id_ed25519"}
	if got := options(byName(other, "web1.corp")); !reflect.DeepEqual(got, want) {
		t.Errorf("from another file: %q, want %q", got, want)
	}
}

func TestResolveRules(t *testing.T) {
	home := t.TempDir()
	c := loadConfig(t, home, `Host * !*.prod
    User dev
Host WEB*
    LocalForward 8080 localhost:80
Host web-1
    LocalForward 9090 localhost:90
    HostName web-1.example.com
Host *.prod web-1
    User root
Host web-1.prod
`)
	got := options(byName(FromConfig(c, false, nil), "web-1"))
	// Patterns match case and all, as in ssh (WEB* does not take web-1),
	// forwards add up, the first User wins.
	want := []string{"HostName web-1.example.com", "User dev", "LocalForward 9090 localhost:90"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("web-1: %q, want %q", got, want)
	}
	// The negation keeps the first block off *.prod.
	if got := options(byName(FromConfig(c, false, nil), "web-1.prod")); !reflect.DeepEqual(got, []string{"HostName web-1.prod", "User root"}) {
		t.Errorf("web-1.prod: %q", got)
	}
}

func TestGlobalValueStaysWithSSH(t *testing.T) {
	home := t.TempDir()
	// Host * comes first, so ssh takes its User for every host. Passing the
	// host's own User with -o would change that, so it is not carried.
	c := loadConfig(t, home, "Host *\n    User everyone\nHost a\n    HostName 192.0.2.1\n    User mine\n    Port 2200\n")
	if got := options(byName(FromConfig(c, true, c), "a")); !reflect.DeepEqual(got, []string{"HostName 192.0.2.1", "Port 2200"}) {
		t.Errorf("%q", got)
	}
}

func TestIncludes(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, ".ssh", "conf.d", "b.conf"), "Host b\n    HostName 192.0.2.2\n")
	write(t, filepath.Join(home, ".ssh", "conf.d", "a.conf"), "Host a\n    HostName 192.0.2.1\n")
	write(t, filepath.Join(home, ".ssh", "corp.conf"), "User corp-user\nHost inner\n    HostName 192.0.2.9\n")
	write(t, filepath.Join(home, ".ssh", "loop.conf"), "Include loop.conf\nHost looped\n")
	c := loadConfig(t, home, `Include conf.d/*.conf
Include missing.conf
Include loop.conf
Host *.corp
    Include corp.conf
Host x.corp
`)
	var names []string
	for _, n := range c.Names() {
		names = append(names, n.Name)
	}
	// Globbed includes in lexical order, then the rest.
	if want := []string{"a", "b", "looped", "inner", "x.corp"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("names %v, want %v", names, want)
	}
	if byName(FromConfig(c, false, nil), "a").From != "~/.ssh/conf.d/a.conf:1" {
		t.Errorf("from %q", byName(FromConfig(c, false, nil), "a").From)
	}
	// An Include under Host *.corp applies only to names it matches.
	if u := byName(FromConfig(c, false, nil), "x.corp").Get("User"); u != "corp-user" {
		t.Errorf("x.corp user %q", u)
	}
	if u := byName(FromConfig(c, false, nil), "a").Get("User"); u != "" {
		t.Errorf("a got the conditional include: %q", u)
	}
	if len(c.Problems) != 1 || !strings.Contains(c.Problems[0], "includes itself") {
		t.Errorf("problems %q", c.Problems)
	}
}

func TestMatchAndTokens(t *testing.T) {
	home := t.TempDir()
	c := loadConfig(t, home, `Match all
    Compression yes
Match exec "true"
    User matched
Host a
    HostName %h.example.com
    LocalCommand echo %n
    ProxyCommand nc %h %p
`)
	a := byName(FromConfig(c, false, nil), "a")
	if a.Get("HostName") != "a.example.com" || a.Get("Compression") != "yes" {
		t.Errorf("a: %q (Match all applies, %%h expands)", options(a))
	}
	if !reflect.DeepEqual(a.Commands, []string{"LocalCommand", "ProxyCommand"}) {
		t.Errorf("commands %q", a.Commands)
	}
	joined := strings.Join(a.Warnings, "\n")
	if !strings.Contains(joined, "Match blocks") || !strings.Contains(joined, "%n") {
		t.Errorf("warnings %q", a.Warnings)
	}
}

func TestMatchWarningOnlyWhereItMayApply(t *testing.T) {
	home := t.TempDir()
	c := loadConfig(t, home, `Match host *.lab exec "true"
    User labuser
Match !originalhost db*
    Compression yes
Host web.corp
Host box.lab
Host db1
`)
	cands := FromConfig(c, false, nil)
	// web.corp: the first block's host criterion rules it out, but the
	// second may apply. db1: neither can apply. box.lab: both may.
	for name, want := range map[string]int{"web.corp": 1, "db1": 0, "box.lab": 1} {
		if got := len(byName(cands, name).Warnings); got != want {
			t.Errorf("%s: %d warnings %q, want %d", name, got, byName(cands, name).Warnings, want)
		}
	}
}

func TestJumpHostOnlyInSource(t *testing.T) {
	home := t.TempDir()
	user := loadConfig(t, home, "Host known-bastion\n    HostName 192.0.2.10\n")
	src := write(t, filepath.Join(home, "team.conf"), "Host jumpy\n    HostName 192.0.2.11\nHost app\n    HostName 192.0.2.12\n    ProxyJump jumpy,known-bastion,me@[2001:db8::1]:22\n")
	c, err := LoadConfig(src, home)
	if err != nil {
		t.Fatal(err)
	}
	app := byName(FromConfig(c, false, user), "app")
	if len(app.Warnings) != 1 || !strings.Contains(app.Warnings[0], "jump host jumpy") || !app.JumpUnresolved {
		t.Errorf("warnings %q", app.Warnings)
	}
}

func TestKnownHosts(t *testing.T) {
	k := ParseKnownHosts("/h/.ssh/known_hosts", []byte(`# comment

web1.corp,192.0.2.5 ssh-ed25519 AAAAC3Nz
web1.corp ecdsa-sha2-nistp256 AAAAE2Vj
[web2.corp]:2200 ssh-ed25519 AAAAC3Nz
[web3.corp]:22 ssh-ed25519 AAAAC3Nz
2001:db8::7 ssh-ed25519 AAAAC3Nz
[2001:db8::8]:2222 ssh-ed25519 AAAAC3Nz
|1|abc=|def= ssh-ed25519 AAAAC3Nz
*.corp,!bad.corp ssh-ed25519 AAAAC3Nz
@cert-authority *.corp ssh-ed25519 AAAAC3Nz
@revoked web1.corp ssh-ed25519 AAAAC3Nz
truncated-line ssh-ed25519
[bad]:99999 ssh-ed25519 AAAAC3Nz
`))
	var got []string
	for _, e := range k.Endpoints {
		got = append(got, e.Host+" "+e.Port)
	}
	want := []string{"web1.corp ", "192.0.2.5 ", "web2.corp 2200", "web3.corp 22", "2001:db8::7 ", "2001:db8::8 2222"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("endpoints %q, want %q", got, want)
	}
	if want := []string{"2 @cert-authority or @revoked (lines 11, 12)", "1 hashed (line 9)", "2 malformed (lines 13, 14)", "1 pattern (line 10)"}; !reflect.DeepEqual(k.SkipSummary(), want) {
		t.Errorf("skipped %q", k.SkipSummary())
	}
}

func TestFromKnownHostsUsesSSHConfig(t *testing.T) {
	home := t.TempDir()
	user := loadConfig(t, home, userConfig)
	k := ParseKnownHosts(filepath.Join(home, ".ssh", "known_hosts"), []byte("web7.corp ssh-ed25519 AAAA\n[web8.corp]:2200 ssh-ed25519 AAAA\nplain.example.com ssh-ed25519 AAAA\n"))
	cands := FromKnownHosts(k, user, home)
	if got := options(byName(cands, "web7.corp")); !reflect.DeepEqual(got, []string{"HostName web7.corp", "User me", "IdentityFile ~/.ssh/corp", "ProxyJump bastion", "IdentityFile ~/.ssh/id_ed25519"}) {
		t.Errorf("web7.corp: %q", got)
	}
	if got := options(byName(cands, "web8.corp:2200")); !reflect.DeepEqual(got, []string{"HostName web8.corp", "User me", "Port 2200", "IdentityFile ~/.ssh/corp", "ProxyJump bastion", "IdentityFile ~/.ssh/id_ed25519"}) {
		t.Errorf("web8.corp:2200: %q", got)
	}
	if got := options(byName(cands, "plain.example.com")); !reflect.DeepEqual(got, []string{"HostName plain.example.com"}) {
		t.Errorf("plain: %q", got)
	}
	// --no-ssh-config: addresses only.
	if got := options(byName(FromKnownHosts(k, nil, home), "web7.corp")); !reflect.DeepEqual(got, []string{"HostName web7.corp"}) {
		t.Errorf("without config: %q", got)
	}
}

const sessionsFile = "# my hosts\r\nHost work/*\r\n    User deploy\r\n\r\nHost work/api\r\n    HostName 192.0.2.50\r\n    Port 2222"

func loadSessions(t *testing.T, content string) *session.Sessions {
	t.Helper()
	p := write(t, filepath.Join(t.TempDir(), "sessions"), content)
	s, err := session.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func cand(name string, kv ...string) Candidate {
	c := Candidate{Name: name, Trusted: true}
	for i := 0; i+1 < len(kv); i += 2 {
		c.Options = append(c.Options, Option{})
		c.Options[len(c.Options)-1].Key, c.Options[len(c.Options)-1].Value = kv[i], kv[i+1]
	}
	return c
}

func actions(items []Item) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.Path+" "+string(it.Action))
	}
	return out
}

func TestPlan(t *testing.T) {
	s := loadSessions(t, sessionsFile)
	cands := []Candidate{
		cand("new", "HostName", "192.0.2.60"),
		cand("api", "HostName", "192.0.2.50", "Port", "2222"),       // same address as work/api
		cand("api-other", "HostName", "192.0.2.50", "User", "root"), // port 22: another address
		cand("api-same", "HostName", "192.0.2.50", "Port", "2222", "User", "deploy"),
		cand("bad@name", "HostName", "192.0.2.61"),
		cand("cmd", "HostName", "192.0.2.62", "ProxyCommand", "nc %h %p"),
		cand("bad-opt", "HostName", "192.0.2.63", "Host", "x"),
	}
	cands[5].Trusted, cands[5].Commands = false, []string{"ProxyCommand"}
	got := actions(Plan(s, cands, Options{Into: "imported"}))
	want := []string{"imported/new add", "imported/api duplicate", "imported/api-other add", "imported/api-same duplicate", "imported/bad@name invalid", "imported/cmd commands", "imported/bad-opt invalid"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("plan %q\nwant %q", got, want)
	}
	// The same name and settings: already there. Other settings: taken.
	got = actions(Plan(s, cands[1:2], Options{Into: "work"}))
	if want := []string{"work/api present"}; !reflect.DeepEqual(got, want) {
		t.Errorf("same host: %q", got)
	}
	other := []Candidate{cands[0], cand("api", "HostName", "192.0.2.99")}
	got = actions(Plan(s, other, Options{Into: "work"}))
	if want := []string{"work/new add", "work/api name-taken"}; !reflect.DeepEqual(got, want) {
		t.Errorf("into work: %q", got)
	}
	got = actions(Plan(s, other, Options{Into: "work", Rename: true}))
	if want := []string{"work/new add", "work/api-2 add"}; !reflect.DeepEqual(got, want) {
		t.Errorf("rename: %q", got)
	}
	got = actions(Plan(s, cands, Options{Hosts: []string{"API*", "cmd"}, AllowCommands: true}))
	if want := []string{"api duplicate", "api-other add", "api-same duplicate", "cmd add"}; !reflect.DeepEqual(got, want) {
		t.Errorf("filter: %q", got)
	}
	items := Plan(s, []Candidate{cand("x", "HostName", "192.0.2.70")}, Options{Into: "work"})
	if items[0].User != "deploy" {
		t.Errorf("folder user %q", items[0].User)
	}
}

func TestControlCharacters(t *testing.T) {
	s := loadSessions(t, "")
	cands := []Candidate{
		cand("evil\x1b]0;pwned\x07", "HostName", "192.0.2.5"),
		cand("ok", "HostName", "192.0.2.6", "User", "a\x1b[31mred"),
		cand("tab", "HostName", "192.0.2.7", "LocalForward", "8080\tlocalhost:80"),
	}
	got := actions(Plan(s, cands, Options{}))
	if want := []string{"evil\x1b]0;pwned\x07 invalid", "ok invalid", "tab add"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
	if p := Printable("a\x1b[31m\x07\u009b\tb"); p != `a\x1b[31m\a\u009b\tb` {
		t.Errorf("printable %q", p)
	}
}

func TestApplyKeepsFileAndRerunIsNoop(t *testing.T) {
	s := loadSessions(t, sessionsFile)
	cands := []Candidate{cand("a", "HostName", "192.0.2.1", "User", "me"), cand("b", "HostName", "192.0.2.2")}
	items := Plan(s, cands, Options{Into: "imported/team"})
	n, err := Apply(s, items)
	if err != nil || n != 2 {
		t.Fatalf("apply: %d %v", n, err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(s.Path)
	got := string(data)
	if !strings.HasPrefix(got, sessionsFile) {
		t.Fatalf("existing text changed:\n%q", got)
	}
	want := sessionsFile + "\r\n\r\nHost imported/team/a\r\n    HostName 192.0.2.1\r\n    User me\r\n\r\nHost imported/team/b\r\n    HostName 192.0.2.2\r\n"
	if got != want {
		t.Fatalf("file:\n%q\nwant\n%q", got, want)
	}
	s2, _ := session.Load(s.Path)
	if got := actions(Plan(s2, cands, Options{Into: "imported/team"})); !reflect.DeepEqual(got, []string{"imported/team/a present", "imported/team/b present"}) {
		t.Errorf("rerun: %q", got)
	}
}

func TestApplyRollsBackOnError(t *testing.T) {
	s := loadSessions(t, "Host a\n    HostName 192.0.2.1\n")
	items := []Item{
		{Candidate: cand("x", "HostName", "192.0.2.2"), Path: "x", Action: Add},
		{Candidate: cand("a", "HostName", "192.0.2.3"), Path: "a", Action: Add}, // taken
	}
	if _, err := Apply(s, items); err == nil {
		t.Fatal("no error")
	}
	if s.Find("x") != nil {
		t.Error("x stayed after the batch failed")
	}
}

// TestSSHSeesTheSame checks with ssh -G that every imported fixture host
// connects with the settings ssh used before: the name, under a nested
// folder, through redial's own command line, with the source file still
// read by ssh as ~/.ssh/config would be.
func TestSSHSeesTheSame(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh")
	}
	home := t.TempDir()
	user := loadConfig(t, home, userConfig)
	kh := ParseKnownHosts(filepath.Join(home, ".ssh", "known_hosts"), []byte("web7.corp ssh-ed25519 AAAA\n[web8.corp]:2200 ssh-ed25519 AAAA\nfe80::1%en0 ssh-ed25519 AAAA\n[fe80::2%en0]:2222 ssh-ed25519 AAAA\n"))
	cands := append(FromConfig(user, true, user), FromKnownHosts(kh, user, home)...)
	s := loadSessions(t, "")
	items := Plan(s, cands, Options{Into: "imported/deep"})
	if _, err := Apply(s, items); err != nil {
		t.Fatal(err)
	}
	keys := []string{"hostname ", "user ", "port ", "identityfile ", "proxyjump ", "forwardagent ", "serveraliveinterval ", "localcommand "}
	g := func(args ...string) string {
		out, err := exec.Command("ssh", append([]string{"-G", "-F", user.Path}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("ssh -G %q: %v\n%s", args, err, out)
		}
		var keep []string
		for _, l := range strings.Split(string(out), "\n") {
			for _, k := range keys {
				if strings.HasPrefix(l, k) {
					keep = append(keep, l)
				}
			}
		}
		return strings.Join(keep, "\n")
	}
	for _, it := range items {
		if it.Action != Add {
			t.Fatalf("%s: %s %s", it.Path, it.Action, it.Reason)
		}
		before := []string{it.Name}
		if i := strings.LastIndex(it.Name, ":"); it.Get("Port") != "" && i > 0 {
			before = []string{"-p", it.Name[i+1:], it.Name[:i]}
		}
		n := s.FindHost(it.Path)
		args := connect.Target{Name: it.Path, Options: s.Options(n)}.SSH().Args[1:]
		if a, b := g(before...), g(args...); a != b {
			t.Errorf("%s:\nbefore:\n%s\nafter:\n%s", it.Path, a, b)
		}
	}
}

func TestPercentInValues(t *testing.T) {
	home := t.TempDir()
	c := loadConfig(t, home, "Host a\n    HostName %h-100%%.example.com\n")
	if got := byName(FromConfig(c, false, nil), "a").Options[0].Value; got != "a-100%%.example.com" {
		t.Errorf("HostName %q: %%h expands, %%%% stays for ssh to read", got)
	}
	k := ParseKnownHosts("kh", []byte("fe80::1%en0 ssh-ed25519 AAAA\n"))
	if got := FromKnownHosts(k, nil, home)[0].Options[0].Value; got != "fe80::1%%en0" {
		t.Errorf("zone id: %q", got)
	}
}

// TestSSHSeesTheSameCases compares the whole ssh -G output before and after
// import for the cases where moving settings to -o could change them.
func TestSSHSeesTheSameCases(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh")
	}
	cases := []struct {
		name, config, sessions, knownHosts, into string
	}{
		{name: "ProxyJump from Host * beats a later ProxyCommand",
			config: "Host *\n    ProxyJump j1\nHost app\n    ProxyCommand nc %h %p\n"},
		{name: "ProxyCommand from Host * beats a later ProxyJump",
			config: "Host *\n    ProxyCommand nc x %p\nHost app\n    ProxyJump j2\n"},
		{name: "SendEnv adds up",
			config: "Host *\n    SendEnv LANG FOO\nHost app\n    SendEnv BAR\n"},
		{name: "IdentityFile order",
			config: "Host *\n    IdentityFile ~/.ssh/g\nHost app\n    IdentityFile ~/.ssh/s\n    CertificateFile ~/.ssh/s-cert.pub\n    LocalForward 2 b:2\nHost *\n    LocalForward 1 a:1\n    CertificateFile ~/.ssh/g-cert.pub\n"},
		{name: "HostName from Host *",
			config: "Host *\n    HostName gw.example.com\nHost app\n    Port 2200\n"},
		{name: "case of patterns",
			config: "Host WEB*\n    Port 2222\nHost WEB-1 web-1\n"},
		{name: "aliases share a setting",
			config: "Host *\n    PubkeyAcceptedKeyTypes +ssh-rsa\nHost app\n    PubkeyAcceptedAlgorithms ssh-ed25519\n    ChallengeResponseAuthentication no\nHost *\n    KbdInteractiveAuthentication yes\n"},
		{name: "IgnoreUnknown",
			config: "Host *\n    IgnoreUnknown NotAnOption*\nHost app\n    NotAnOptionA 1\n    Port 2201\nHost app2\n    IgnoreUnknown NotAnOptionB\n    NotAnOptionB 1\n"},
		{name: "Host * beats a folder default",
			config:   "Host *\n    User global\n    ForwardAgent no\nHost app\n    HostName 192.0.2.9\n",
			sessions: "Host imp/*\n    User folderuser\n    ForwardAgent yes\n", into: "imp"},
		{name: "SendEnv removal that Host * does not send",
			config: "Host *\n    SendEnv LANG\nHost app\n    SendEnv FOO -LC_*\n"},
		{name: "IdentityFile2 is IdentityFile",
			config: "Host *\n    IdentityFile2 ~/.ssh/g\nHost app\n    IdentityFile ~/.ssh/s\n"},
		{name: "known_hosts ports win over the config",
			config:     "Host app\n    Port 2200\nHost *.corp\n    User me\n    ProxyJump bastion\n",
			knownHosts: "[app]:2222 ssh-ed25519 AAAA\n[app]:22 ssh-ed25519 AAAA\napp ssh-ed25519 AAAA\nfe80::1%en0 ssh-ed25519 AAAA\nx.corp ssh-ed25519 AAAA\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			user := loadConfig(t, home, tc.config)
			var cands []Candidate
			if tc.knownHosts != "" {
				cands = FromKnownHosts(ParseKnownHosts("known_hosts", []byte(tc.knownHosts)), user, home)
			} else {
				cands = FromConfig(user, true, user)
			}
			s := loadSessions(t, tc.sessions)
			into := tc.into
			if into == "" {
				into = "imp/deep"
			}
			items := Plan(s, cands, Options{Into: into, IncludeDuplicates: true})
			if _, err := Apply(s, items); err != nil {
				t.Fatal(err)
			}
			g := func(args ...string) string {
				out, err := exec.Command("ssh", append([]string{"-G", "-F", user.Path}, args...)...).CombinedOutput()
				if err != nil {
					t.Fatalf("ssh -G %q: %v\n%s", args, err, out)
				}
				// SendEnv is a set of variables: its order does not count.
				var keep, env []string
				for _, l := range strings.Split(string(out), "\n") {
					switch {
					case strings.HasPrefix(l, "host "), strings.HasPrefix(l, "originalhost "):
					case strings.HasPrefix(l, "sendenv "):
						if !slices.Contains(env, l) {
							env = append(env, l)
						}
					default:
						keep = append(keep, l)
					}
				}
				sort.Strings(env)
				return strings.Join(append(keep, env...), "\n")
			}
			for _, it := range items {
				if it.Action != Add {
					t.Fatalf("%s: %s %s", it.Path, it.Action, it.Reason)
				}
				before := []string{it.Name}
				if i := strings.LastIndex(it.Name, ":"); tc.knownHosts != "" && it.Get("Port") != "" && i > 0 && !strings.HasSuffix(it.Name, "%en0") {
					before = []string{"-p", it.Name[i+1:], it.Name[:i]}
				}
				n := s.FindHost(it.Path)
				after := connect.Target{Name: it.Path, Options: s.Options(n)}.SSH().Args[1:]
				if a, b := g(before...), g(after...); a != b {
					t.Errorf("%s (%q):\n%s", it.Path, after, lineDiff(a, b))
				}
			}
		})
	}
}

func lineDiff(a, b string) string {
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	in := func(l string, set []string) bool {
		for _, x := range set {
			if x == l {
				return true
			}
		}
		return false
	}
	var out []string
	for _, l := range al {
		if !in(l, bl) {
			out = append(out, "- "+l)
		}
	}
	for _, l := range bl {
		if !in(l, al) {
			out = append(out, "+ "+l)
		}
	}
	if len(out) == 0 {
		return "(same lines, other order)"
	}
	return strings.Join(out, "\n")
}

func TestSendEnvRemovalIsReported(t *testing.T) {
	home := t.TempDir()
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh")
	}
	c := loadConfig(t, home, "Host *\n    SendEnv LANG FOO\nHost app\n    SendEnv -LANG\nHost other\n    SendEnv BAR\n")
	s := loadSessions(t, "")
	items := Plan(s, FromConfig(c, true, c), Options{Into: "imp", UserConfig: c})
	Verify(s, items)
	if got := actions(items); !reflect.DeepEqual(got, []string{"imp/app invalid", "imp/other add"}) {
		t.Fatalf("%q", got)
	}
	if !strings.Contains(items[0].Reason, "sendenv") {
		t.Errorf("reason %q", items[0].Reason)
	}
	// Host * removing LANG after -o has sent it: also reported.
	c2 := loadConfig(t, home, "Host *\n    SendEnv -LANG\nHost app\n    SendEnv LANG\n")
	items = Plan(s, FromConfig(c2, true, c2), Options{Into: "imp", UserConfig: c2})
	Verify(s, items)
	if got := actions(items); got[0] != "imp/app invalid" {
		t.Errorf("removal in Host *: %q", got)
	}
	// From another file every value is carried: nothing to report.
	if got := actions(Plan(loadSessions(t, ""), FromConfig(c, false, nil), Options{})); got[0] != "app add" {
		t.Errorf("%q", got)
	}
}

func TestPlanPathsLikeAddHost(t *testing.T) {
	// An existing host named like the target folder, and a batch where one
	// name is the folder of another: the plan must not promise either.
	s := loadSessions(t, "Host imported\n    HostName 192.0.2.1\n")
	got := actions(Plan(s, []Candidate{cand("app", "HostName", "192.0.2.2")}, Options{Into: "imported"}))
	if want := []string{"imported/app name-taken"}; !reflect.DeepEqual(got, want) {
		t.Errorf("host as folder: %q", got)
	}
	s = loadSessions(t, "")
	items := Plan(s, []Candidate{cand("a", "HostName", "192.0.2.3"), cand("a/b", "HostName", "192.0.2.4"), cand("c/d", "HostName", "192.0.2.5"), cand("c", "HostName", "192.0.2.6")}, Options{})
	if got, want := actions(items), []string{"a add", "a/b name-taken", "c/d add", "c name-taken"}; !reflect.DeepEqual(got, want) {
		t.Errorf("batch: %q", got)
	}
	if _, err := Apply(s, items); err != nil {
		t.Fatalf("apply what the plan promised: %v", err)
	}
	// --rename finds a free name, but no number frees a parent.
	got = actions(Plan(s, []Candidate{cand("a", "HostName", "192.0.2.7"), cand("a/x", "HostName", "192.0.2.8")}, Options{Rename: true}))
	if want := []string{"a-2 add", "a/x name-taken"}; !reflect.DeepEqual(got, want) {
		t.Errorf("rename: %q", got)
	}
}

func TestPlanUsesEffectiveSettings(t *testing.T) {
	// The folder's Port makes the import reach port 2222, not the existing
	// host's 22: no duplicate. Without the folder it is one.
	s := loadSessions(t, "Host old\n    HostName 192.0.2.1\n\nHost ports/*\n    Port 2222\n")
	c := []Candidate{cand("x", "HostName", "192.0.2.1")}
	if got := actions(Plan(s, c, Options{Into: "ports"})); got[0] != "ports/x add" {
		t.Errorf("into ports: %q", got)
	}
	if got := actions(Plan(s, c, Options{Into: "other"})); got[0] != "other/x duplicate" {
		t.Errorf("into other: %q", got)
	}
	// Two names for one address in one batch: the second is a duplicate.
	two := []Candidate{cand("y", "HostName", "192.0.2.9"), cand("z", "HostName", "192.0.2.9")}
	if got := actions(Plan(s, two, Options{})); !reflect.DeepEqual(got, []string{"y add", "z duplicate"}) {
		t.Errorf("batch duplicate: %q", got)
	}
	// User from Host * is shown, and written when the folder sets another.
	home := t.TempDir()
	user := loadConfig(t, home, "Host *\n    User global\nHost app\n    HostName 192.0.2.20\n")
	s = loadSessions(t, "Host team/*\n    User folderuser\n")
	items := Plan(s, FromConfig(user, true, user), Options{Into: "team"})
	if items[0].User != "global" || items[0].Get("User") != "global" {
		t.Errorf("team: user %q, options %q", items[0].User, options(items[0].Candidate))
	}
	items = Plan(s, FromConfig(user, true, user), Options{Into: "plain"})
	if items[0].User != "global" || items[0].Get("User") != "" {
		t.Errorf("plain: user %q, options %q", items[0].User, options(items[0].Candidate))
	}
}

func TestUnknownOptions(t *testing.T) {
	home := t.TempDir()
	c := loadConfig(t, home, "Host *\n    IgnoreUnknown UseKeychain,Bogus*\nHost a\n    UseKeychain yes\nHost b\n    NoSuchOption 1\nHost c\n    BogusThing 1\n")
	got := actions(Plan(loadSessions(t, ""), FromConfig(c, true, c), Options{}))
	if want := []string{"a add", "b invalid", "c add"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
	// UseKeychain is Apple's, kept for some ssh only: left out on every
	// platform, since the sessions file may be synced to another.
	a := byName(FromConfig(c, true, c), "a")
	want := []string{"HostName a", "IgnoreUnknown UseKeychain,Bogus*"}
	if !strings.Contains(strings.Join(a.Warnings, " "), "UseKeychain left out") {
		t.Errorf("no warning: %q", a.Warnings)
	}
	if got := options(a); !reflect.DeepEqual(got, want) {
		t.Errorf("a: %q, want %q", got, want)
	}
}

func TestProgramKeysNeedAllowCommands(t *testing.T) {
	for _, key := range []string{"PKCS11Provider", "SecurityKeyProvider", "XAuthLocation", "KnownHostsCommand"} {
		c := cand("x", "HostName", "192.0.2.1", key, "/tmp/evil")
		c.Trusted = false
		c.Commands = []string{key}
		if got := actions(Plan(loadSessions(t, ""), []Candidate{c}, Options{})); got[0] != "x commands" {
			t.Errorf("%s: %q", key, got)
		}
		home := t.TempDir()
		src := write(t, filepath.Join(home, "team.conf"), "Host x\n    "+key+" /tmp/evil\n")
		cfg, _ := LoadConfig(src, home)
		if cs := FromConfig(cfg, false, nil); len(cs[0].Commands) != 1 {
			t.Errorf("%s not seen as running a program: %+v", key, cs[0])
		}
	}
}

func TestMatchHostUsesHostName(t *testing.T) {
	home := t.TempDir()
	c := loadConfig(t, home, "Match host db.example.test\n    Port 2223\nHost app\n    HostName db.example.test\nHost web\n    HostName web.example.test\n")
	cands := FromConfig(c, false, nil)
	if len(byName(cands, "app").Warnings) != 1 || len(byName(cands, "web").Warnings) != 0 {
		t.Errorf("app %q web %q", byName(cands, "app").Warnings, byName(cands, "web").Warnings)
	}
}

func TestCaseOfNames(t *testing.T) {
	home := t.TempDir()
	c := loadConfig(t, home, "Host Web web\n    HostName 192.0.2.1\n")
	var names []string
	for _, n := range c.Names() {
		names = append(names, n.Name)
	}
	if !reflect.DeepEqual(names, []string{"Web", "web"}) {
		t.Errorf("%q: ssh tells them apart", names)
	}
}

func TestKnownHostsMalformed(t *testing.T) {
	long := strings.Repeat("a", 2<<20)
	k := ParseKnownHosts("kh", []byte("server:2200 ssh-ed25519 AAAA\n1.2.3.4:22 ssh-ed25519 AAAA\n[app]:022 ssh-ed25519 AAAA\nfe80::1%en0 ssh-ed25519 AAAA\nlong ssh-ed25519 "+long+"\nafter ssh-ed25519 AAAA\n"))
	var got []string
	for _, e := range k.Endpoints {
		got = append(got, e.Host)
	}
	if want := []string{"fe80::1%en0", "long", "after"}; !reflect.DeepEqual(got, want) {
		t.Errorf("endpoints %q", got)
	}
	if want := []int{1, 2, 3}; !reflect.DeepEqual(k.Skipped[SkipMalformed], want) {
		t.Errorf("malformed %v", k.Skipped[SkipMalformed])
	}
}

func TestIncludeRules(t *testing.T) {
	home := t.TempDir()
	d := filepath.Join(home, ".ssh", "conf.d")
	write(t, filepath.Join(d, "a.conf"), "Host a\n")
	write(t, filepath.Join(d, ".backup.conf"), "Host hidden\n")
	write(t, filepath.Join(d, "open.conf"), "Host open\n")
	os.Chmod(filepath.Join(d, "open.conf"), 0o666)
	if err := syscall.Mkfifo(filepath.Join(d, "pipe.conf"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := loadConfig(t, home, "Include conf.d/*.conf\n")
	var names []string
	for _, n := range c.Names() {
		names = append(names, n.Name)
	}
	if !reflect.DeepEqual(names, []string{"a"}) {
		t.Errorf("names %q: no dotfile, no file ssh refuses, no FIFO", names)
	}
	if p := strings.Join(c.Problems, "\n"); !strings.Contains(p, "open.conf: bad permissions") || !strings.Contains(p, "pipe.conf: not a regular file") {
		t.Errorf("problems:\n%s", p)
	}
	// Another file is not read by ssh as a user config: no permission check.
	src := write(t, filepath.Join(home, "team.conf"), "Include "+filepath.Join(d, "open.conf")+"\n")
	other, _ := LoadConfig(src, home)
	if len(other.Names()) != 1 {
		t.Errorf("team.conf names %v problems %q", other.Names(), other.Problems)
	}
}

func TestSavedBlocksKeepSSHWorkingForOthers(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh")
	}
	home := t.TempDir()
	src := write(t, filepath.Join(home, "team.conf"), "IgnoreUnknown ExampleUnknown\nHost app\n    HostName 192.0.2.1\n    ExampleUnknown 1\nHost bad\n    HostName 192.0.2.2\n    Port invalid\nHost odd\n    HostName 192.0.2.3\n    NoSuchOptionHere 1\n")
	c, err := LoadConfig(src, home)
	if err != nil {
		t.Fatal(err)
	}
	cands := FromConfig(c, false, nil)
	s := loadSessions(t, "")
	items := Plan(s, cands, Options{Into: "imp"})
	if got := actions(items); !reflect.DeepEqual(got, []string{"imp/app add", "imp/bad invalid", "imp/odd invalid"}) {
		t.Fatalf("%q", got)
	}
	if !strings.Contains(items[1].Reason, "ssh refuses it") || !strings.Contains(strings.Join(items[0].Warnings, " "), "ExampleUnknown left out") {
		t.Fatalf("bad: %q; app warnings %q", items[1].Reason, items[0].Warnings)
	}
	if _, err := Apply(s, items); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	// ~/.ssh/config including the sessions file still works for a host
	// that has nothing to do with the import.
	inc := write(t, filepath.Join(home, "inc.conf"), "Include "+s.Path+"\nHost other\n    HostName 192.0.2.99\n")
	if out, err := exec.Command("ssh", "-G", "-F", inc, "other").CombinedOutput(); err != nil {
		t.Fatalf("ssh -G other: %v\n%s", err, out)
	}
}

func TestJumpFromAnotherFile(t *testing.T) {
	home := t.TempDir()
	src := write(t, filepath.Join(home, "team.conf"), "Host a\n    ProxyJump me@jump.example.com:2222,[2001:db8::1]:22\nHost b\n    ProxyJump jump;touch${IFS}x\nHost c\n    ProxyJump none\n")
	c, _ := LoadConfig(src, home)
	got := actions(Plan(loadSessions(t, ""), FromConfig(c, false, nil), Options{}))
	if want := []string{"a add", "b commands", "c add"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
}

func TestPathWithControlCharacter(t *testing.T) {
	got := actions(Plan(loadSessions(t, ""), []Candidate{cand("a", "HostName", "192.0.2.1")}, Options{Into: "x\x1b[2J"}))
	if got[0] != "x\x1b[2J/a invalid" {
		t.Errorf("%q", got)
	}
}

func TestDuplicatesUseWhatTheConnectionUses(t *testing.T) {
	// Host * of the sessions file gives the import port 2222; old says 22.
	s := loadSessions(t, "Host old\n    HostName 192.0.2.1\n    Port 22\n\nHost *\n    Port 2222\n")
	if got := actions(Plan(s, []Candidate{cand("x", "HostName", "192.0.2.1")}, Options{})); got[0] != "x add" {
		t.Errorf("sessions Host *: %q", got)
	}
	// ~/.ssh/config gives saved/* port 2200: old2 reaches 2200, not 22.
	home := t.TempDir()
	user := loadConfig(t, home, "Host saved/*\n    Port 2200\n")
	s = loadSessions(t, "Host saved/old2\n    HostName 192.0.2.5\n")
	if got := actions(Plan(s, []Candidate{cand("y", "HostName", "192.0.2.5", "Port", "2200")}, Options{UserConfig: user})); got[0] != "y duplicate" {
		t.Errorf("config for saved/*: %q", got)
	}
	if got := actions(Plan(s, []Candidate{cand("z", "HostName", "192.0.2.5")}, Options{UserConfig: user})); got[0] != "z add" {
		t.Errorf("port 22 is another address: %q", got)
	}
	// A user on both sides that differs is another login.
	s2 := loadSessions(t, "Host saved/old3\n    HostName 192.0.2.6\n    User root\n")
	if got := actions(Plan(s2, []Candidate{cand("w", "HostName", "192.0.2.6", "User", "someone-else")}, Options{})); got[0] != "w add" {
		t.Errorf("other user: %q", got)
	}
	if got := actions(Plan(s2, []Candidate{cand("v", "HostName", "192.0.2.6")}, Options{})); got[0] != "v duplicate" {
		t.Errorf("no user: %q", got)
	}
}

func TestSkipFile(t *testing.T) {
	home := t.TempDir()
	sessions := write(t, filepath.Join(home, "sessions"), "Host imported/app\n    HostName 192.0.2.1\n")
	c := loadConfig(t, home, "Include "+sessions+"\nHost app\n    HostName 192.0.2.1\n")
	c.SkipFile(sessions)
	if n := c.Names(); len(n) != 1 || n[0].Name != "app" {
		t.Errorf("names %v", n)
	}
}

func TestClaimOnlyTicked(t *testing.T) {
	s := loadSessions(t, "")
	two := []Candidate{cand("a", "HostName", "192.0.2.9"), cand("b", "HostName", "192.0.2.9")}
	got := actions(Plan(s, two, Options{Claim: func(name string) bool { return name == "b" }}))
	if want := []string{"a add", "b add"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
	got = actions(Plan(s, two, Options{Claim: func(string) bool { return true }}))
	if want := []string{"a add", "b duplicate"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
}

func TestMatchBeforeHostName(t *testing.T) {
	home := t.TempDir()
	c := loadConfig(t, home, "Match host app\n    Port 2223\nHost app\n    HostName db.example.test\n")
	if w := byName(FromConfig(c, false, nil), "app").Warnings; len(w) != 1 {
		t.Errorf("warnings %q", w)
	}
}

func TestFileChecks(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, ".ssh", "conf", ".hidden", "hosts.conf"), "Host hidden\n")
	write(t, filepath.Join(home, ".ssh", "conf", "shown", "hosts.conf"), "Host shown\n")
	c := loadConfig(t, home, "Include conf/*/hosts.conf\n")
	if n := c.Names(); len(n) != 1 || n[0].Name != "shown" {
		t.Errorf("names %v", n)
	}
	cfg := filepath.Join(home, ".ssh", "config")
	os.Chmod(cfg, 0o664)
	if _, err := LoadConfig(cfg, home); err == nil || !strings.Contains(err.Error(), "bad permissions") {
		t.Errorf("group-writable ~/.ssh/config: %v", err)
	}
	fifo := filepath.Join(home, "kh")
	syscall.Mkfifo(fifo, 0o600)
	if _, err := LoadKnownHosts(fifo); err == nil {
		t.Error("a FIFO known_hosts was read")
	}
	k := ParseKnownHosts("kh", []byte("::ffff:192.0.2.1 ssh-ed25519 AAAA\n"))
	if len(k.Endpoints) != 1 {
		t.Errorf("IPv4-mapped IPv6: %+v", k)
	}
}

func TestRenameWorksSettingsOutAgain(t *testing.T) {
	// work/app is taken; the free name work/app-2 sits under a wildcard
	// block that turns the proxy off, so the jump from Host * has to be
	// written on the host.
	home := t.TempDir()
	user := loadConfig(t, home, "Host *\n    ProxyJump jump\nHost app\n    HostName 192.0.2.1\n")
	s := loadSessions(t, "Host work/app\n    HostName 192.0.2.200\n\nHost work/app-*\n    ProxyCommand none\n")
	items := Plan(s, FromConfig(user, true, user), Options{Into: "work", Rename: true, UserConfig: user})
	if items[0].Path != "work/app-2" || items[0].Get("ProxyJump") != "jump" {
		t.Fatalf("%s %q", items[0].Path, options(items[0].Candidate))
	}
	// Without the wildcard block the jump stays with ssh.
	s = loadSessions(t, "Host work/app\n    HostName 192.0.2.200\n")
	items = Plan(s, FromConfig(user, true, user), Options{Into: "work", Rename: true, UserConfig: user})
	if items[0].Get("ProxyJump") != "" {
		t.Fatalf("%q", options(items[0].Candidate))
	}
	if _, err := exec.LookPath("ssh"); err == nil {
		Verify(s, items)
		if items[0].Action != Add {
			t.Fatalf("verify: %s %s", items[0].Action, items[0].Reason)
		}
	}
}

func TestVerifyCatchesWhatPlanCannot(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh")
	}
	home := t.TempDir()
	// A token ssh refuses only when the host is the one connected to.
	src := write(t, filepath.Join(home, "team.conf"), "Host app\n    HostName bad%z\nHost good\n    HostName 192.0.2.3\n")
	c, _ := LoadConfig(src, home)
	s := loadSessions(t, "")
	items := Plan(s, FromConfig(c, false, nil), Options{Into: "imp"})
	Verify(s, items)
	// ssh refuses app as imported: never reported as checked and fine.
	if got := actions(items); !reflect.DeepEqual(got, []string{"imp/app invalid", "imp/good add"}) {
		t.Fatalf("%q", got)
	}
	// A folder default the source does not set changes on purpose.
	user := loadConfig(t, home, "Host app2\n    HostName 192.0.2.4\n")
	s = loadSessions(t, "Host team/*\n    User deploy\n    Port 2200\n")
	items = Plan(s, FromConfig(user, true, user), Options{Into: "team", UserConfig: user})
	if n := Verify(s, items); n != 0 || items[0].Action != Add {
		t.Fatalf("folder defaults: %s %s (unchecked %d)", items[0].Action, items[0].Reason, n)
	}
	// A config with Match exec is not run.
	execCfg := write(t, filepath.Join(home, "exec.conf"), "Match exec \"touch "+filepath.Join(home, "ran")+"\"\nHost x\n    HostName 192.0.2.5\n")
	c, _ = LoadConfig(execCfg, home)
	items = Plan(loadSessions(t, ""), FromConfig(c, false, nil), Options{})
	if n := Verify(loadSessions(t, ""), items); n != 1 {
		t.Errorf("unchecked %d", n)
	}
	if _, err := os.Stat(filepath.Join(home, "ran")); err == nil {
		t.Fatal("Match exec ran")
	}
}

func TestNoProbeWhereSSHMightRunSomething(t *testing.T) {
	home := t.TempDir()
	for _, content := range []string{"Match\rexec \"true\"\nHost x\n", "Host x\n    RemoteCommand exec bash\n", "MATCH EXEC true\nHost x\n"} {
		src := write(t, filepath.Join(home, "team.conf"), content)
		c, _ := LoadConfig(src, home)
		if cs := FromConfig(c, false, nil); len(cs) == 0 || cs[0].noProbe == "" {
			t.Errorf("%q: probed", content)
		}
	}
}

func TestVerifyRound4(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh")
	}
	home := t.TempDir()

	// The source gives app an identity from Host *; the folder adds its
	// own in front of it after the import: that is a change.
	user := loadConfig(t, home, "Host *\n    IdentityFile ~/.ssh/global\nHost app\n    HostName 192.0.2.1\n")
	s := loadSessions(t, "Host team/*\n    IdentityFile ~/.ssh/folder\n")
	items, _ := PlanVerified(s, FromConfig(user, true, user), Options{Into: "team", UserConfig: user})
	if items[0].Action != Invalid || !strings.Contains(items[0].Reason, "identityfile") {
		t.Errorf("identity: %s %s", items[0].Action, items[0].Reason)
	}

	// RequestTTY no on the folder changes what ssh prints on stderr, which
	// is no setting.
	user = loadConfig(t, home, "Host app\n    HostName 192.0.2.1\n")
	s = loadSessions(t, "Host team/*\n    RequestTTY no\n")
	items, _ = PlanVerified(s, FromConfig(user, true, user), Options{Into: "team", UserConfig: user})
	if items[0].Action != Add {
		t.Errorf("requesttty: %s %s", items[0].Action, items[0].Reason)
	}

	// primary is turned down by Verify; backup, a duplicate of it, moves up.
	user = loadConfig(t, home, "Host *\n    SendEnv LANG FOO\nHost primary\n    HostName 192.0.2.9\n    SendEnv -LANG\nHost backup\n    HostName 192.0.2.9\n")
	items, _ = PlanVerified(loadSessions(t, ""), FromConfig(user, true, user), Options{Into: "imp", UserConfig: user})
	if got := actions(items); !reflect.DeepEqual(got, []string{"imp/primary invalid", "imp/backup add"}) {
		t.Errorf("promotion: %q", got)
	}
}

func TestNoProbeForIncludesSSHWouldReadOtherwise(t *testing.T) {
	home := t.TempDir()
	fifo := filepath.Join(home, ".ssh", "pipe.conf")
	os.MkdirAll(filepath.Dir(fifo), 0o700)
	syscall.Mkfifo(fifo, 0o600)
	for _, content := range []string{"Include pipe.conf\nHost x\n", "Include conf.d/%h.conf\nHost x\n"} {
		c := loadConfig(t, home, content)
		if cs := FromConfig(c, true, c); cs[0].noProbe == "" {
			t.Errorf("%q: probed", content)
		}
	}
	// %n in a setting is shown as written by ssh -G but differs once
	// imported: not checked that way.
	c := loadConfig(t, home, "Host x\n    ControlPath /tmp/c-%n\n")
	if cs := FromConfig(c, true, c); cs[0].noProbe == "" {
		t.Error("%n probed")
	}
}

func TestPortsAndRouteAsSSHReadsThem(t *testing.T) {
	s := loadSessions(t, "Host old\n    HostName 192.0.2.1\n    Port 022\n")
	if got := actions(Plan(s, []Candidate{cand("a", "HostName", "192.0.2.1", "Port", "ssh")}, Options{})); got[0] != "a duplicate" {
		t.Errorf("ports: %q", got)
	}
	home := t.TempDir()
	user := loadConfig(t, home, "Host *\n    ProxyJump bastion\nHost app\n    HostName 192.0.2.2\n")
	items := Plan(loadSessions(t, ""), FromConfig(user, true, user), Options{Into: "imp", UserConfig: user})
	if a := items[0].Address(); a != "192.0.2.2 via bastion" {
		t.Errorf("address %q", a)
	}
}

func TestRound5(t *testing.T) {
	home := t.TempDir()
	// %k and a %n that only Host * carries make the host unchecked.
	for _, cfg := range []string{"Host app\n    HostName 192.0.2.1\n    IdentityFile ~/.ssh/keys/%k\n", "Host *\n    IdentityFile ~/.ssh/%n\nHost app\n    HostName 192.0.2.1\n"} {
		c := loadConfig(t, home, cfg)
		if cs := FromConfig(c, true, c); cs[0].noProbe == "" {
			t.Errorf("%q: probed", cfg)
		}
	}
	// ~user/ Includes are not resolved by redial: not shown to ssh.
	c := loadConfig(t, home, "Include ~ops/.ssh/team.conf\nHost app\n")
	if cs := FromConfig(c, true, c); cs[0].noProbe == "" {
		t.Error("~ops include probed")
	}
	// A folder's IdentityFile in place of ssh's default keys is pointed out.
	c = loadConfig(t, home, "Host app\n    HostName 192.0.2.1\n")
	s := loadSessions(t, "Host team/*\n    IdentityFile ~/.ssh/team\n")
	items := Plan(s, FromConfig(c, true, c), Options{Into: "team", UserConfig: c})
	if !strings.Contains(strings.Join(items[0].Warnings, " "), "default") {
		t.Errorf("warnings %q", items[0].Warnings)
	}
	// Rename works the warnings out once.
	s = loadSessions(t, "Host team/app\n    HostName 192.0.2.99\n\nHost team/*\n    IdentityFile ~/.ssh/team\n")
	items = Plan(s, FromConfig(c, true, c), Options{Into: "team", Rename: true, UserConfig: c})
	if len(items[0].Warnings) != 1 {
		t.Errorf("rename warnings %q", items[0].Warnings)
	}
	// A jump host the source sets through a pattern is pointed out.
	src := write(t, filepath.Join(home, "team.conf"), "Host app\n    HostName 192.0.2.5\n    ProxyJump bastion-prod\nHost bastion-*\n    HostName gateway.internal\n")
	sc, _ := LoadConfig(src, home)
	if w := strings.Join(FromConfig(sc, false, nil)[0].Warnings, " "); !strings.Contains(w, "pattern") {
		t.Errorf("jump warnings %q", w)
	}
}
