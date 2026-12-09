package importer

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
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
		// left to ssh, which still reads the file.
		"web1.corp":  {"HostName web1.corp", "User me", "Port 2222", "IdentityFile ~/.ssh/corp", "ProxyJump bastion"},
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
	// Case-insensitive patterns, forwards add up, the first User wins.
	want := []string{"HostName web-1.example.com", "User dev", "LocalForward 8080 localhost:80", "LocalForward 9090 localhost:90"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("web-1: %q, want %q", got, want)
	}
	// The negation keeps the first block off *.prod; WEB* matches it too.
	if got := options(byName(FromConfig(c, false, nil), "web-1.prod")); !reflect.DeepEqual(got, []string{"HostName web-1.prod", "User root", "LocalForward 8080 localhost:80"}) {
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
	want := []string{"web1.corp ", "192.0.2.5 ", "web2.corp 2200", "web3.corp ", "2001:db8::7 ", "2001:db8::8 2222"}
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
	if got := options(byName(cands, "web7.corp")); !reflect.DeepEqual(got, []string{"HostName web7.corp", "User me", "IdentityFile ~/.ssh/corp", "ProxyJump bastion"}) {
		t.Errorf("web7.corp: %q", got)
	}
	if got := options(byName(cands, "web8.corp:2200")); !reflect.DeepEqual(got, []string{"HostName web8.corp", "User me", "Port 2200", "IdentityFile ~/.ssh/corp", "ProxyJump bastion"}) {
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
