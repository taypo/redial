package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/taypo/redial/internal/session"
	"github.com/taypo/redial/internal/sshconfig"
)

const sessionsFile = `Host work/web-1
	HostName 10.0.0.1
	User deploy

Host work/web-2
	HostName 10.0.0.2
	Port 2222

Host work/*
	ProxyJump bastion

Host home/nas
	HostName 192.168.1.20
`

func newApp(t *testing.T) (*app, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "sessions")
	os.WriteFile(p, []byte(sessionsFile), 0o600)
	s, err := session.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	ext := sshconfig.Parse([]byte("Host orb\n\tHostName 127.0.0.1\n"))
	s.SetExternal([]session.External{{Name: "orb", Block: ext.Find("orb")}})
	var out bytes.Buffer
	return &app{s: s, statePath: filepath.Join(dir, "state.json"), out: &out, err: &out}, &out
}

func TestList(t *testing.T) {
	a, out := newApp(t)
	if err := a.list(nil); err != nil {
		t.Fatal(err)
	}
	want := "work/web-1  deploy@10.0.0.1\nwork/web-2  10.0.0.2:2222\nhome/nas    192.168.1.20\norb         127.0.0.1\n"
	if out.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", out, want)
	}

	out.Reset()
	a.list([]string{"--names"})
	if out.String() != "work/web-1\nwork/web-2\nhome/nas\norb\n" {
		t.Fatalf("names: %q", out)
	}

	out.Reset()
	if err := a.list([]string{"--json"}); err != nil {
		t.Fatal(err)
	}
	var hosts []hostInfo
	if err := json.Unmarshal(out.Bytes(), &hosts); err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 4 || hosts[0].User != "deploy" || hosts[0].Options["ProxyJump"] != "bastion" || hosts[3].Source != "ssh_config" || hosts[3].Name != "orb" {
		t.Fatalf("json: %+v", hosts)
	}
	if hosts[0].Command != "ssh -J bastion -- deploy@10.0.0.1" || hosts[3].Command != "ssh -- orb" {
		t.Fatalf("commands: %q %q", hosts[0].Command, hosts[3].Command)
	}
	if err := a.list([]string{"--bogus"}); err == nil {
		t.Fatal("unknown option accepted")
	}
}

func TestAddAndRm(t *testing.T) {
	a, _ := newApp(t)
	if err := a.add([]string{"lab/gpu", "--hostname", "10.9.9.9", "-u", "ml", "--port=2200", "-o", "ForwardAgent=yes"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(a.s.Path)
	if !strings.HasSuffix(string(b), "Host lab/gpu\n\tHostName 10.9.9.9\n\tUser ml\n\tPort 2200\n\tForwardAgent yes\n") {
		t.Fatalf("file:\n%s", b)
	}
	for _, bad := range [][]string{{"x"}, {"--hostname", "h"}, {"a b", "--hostname", "h"}, {"y", "--hostname"}, {"z", "-H", "h", "-o", "novalue"}, {"work/web-1", "-H", "h"}} {
		if err := a.add(bad); err == nil {
			t.Errorf("add %q should fail", bad)
		}
	}
	if err := a.rm([]string{"work"}); err == nil || !strings.Contains(err.Error(), "-r") {
		t.Fatalf("rm of a full folder without -r: %v", err)
	}
	if err := a.rm([]string{"-r", "work"}); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(a.s.Path)
	if strings.Contains(string(b), "work/") {
		t.Fatalf("folder and its settings should be gone:\n%s", b)
	}
	if err := a.rm([]string{"nope"}); err == nil {
		t.Fatal("rm of a missing host should fail")
	}
}

func TestResolve(t *testing.T) {
	a, _ := newApp(t)
	for q, want := range map[string]string{
		"home/nas": "home/nas",
		"nas":      "home/nas",
		"web-2":    "work/web-2",
		"orb":      "ssh config/orb",
		"web":      "", // two matches: open the TUI instead
		"zzz":      "",
	} {
		got := ""
		if n := a.resolve(q); n != nil {
			got = n.Path()
		}
		if got != want {
			t.Errorf("resolve(%q) = %q, want %q", q, got, want)
		}
	}
}

func TestCompletionScriptsParse(t *testing.T) {
	a, out := newApp(t)
	for shell, check := range map[string][]string{
		"bash": {"bash", "-n"},
		"zsh":  {"zsh", "-n"},
		"fish": {"fish", "--no-execute"},
	} {
		out.Reset()
		if err := a.completion([]string{shell}); err != nil {
			t.Fatal(err)
		}
		if _, err := exec.LookPath(check[0]); err != nil {
			t.Logf("%s not installed; skipping its syntax check", check[0])
			continue
		}
		f := filepath.Join(t.TempDir(), "c")
		os.WriteFile(f, out.Bytes(), 0o600)
		if b, err := exec.Command(check[0], append(check[1:], f)...).CombinedOutput(); err != nil {
			t.Errorf("%s script does not parse: %v\n%s", shell, err, b)
		}
	}
	if err := a.completion([]string{"pwsh"}); err == nil {
		t.Fatal("unknown shell accepted")
	}
	if got := a.completionNames(); strings.Join(got, ",") != "home/nas,orb,work/web-1,work/web-2" {
		t.Fatalf("names %v", got)
	}
}

func TestRunHelpAndVersion(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"--version"}, &out, &out); err != nil || !strings.HasPrefix(out.String(), "redial ") {
		t.Fatalf("%v %q", err, out.String())
	}
	out.Reset()
	if err := run([]string{"help"}, &out, &out); err != nil || !strings.Contains(out.String(), "Usage:") {
		t.Fatalf("%v %q", err, out.String())
	}
}

// TestBashCompletionDoesNotExpandNames runs the bash completion against a fake
// redial that prints hostile names: none may run, and they come back quoted.
func TestBashCompletionDoesNotExpandNames(t *testing.T) {
	a, out := newApp(t)
	if err := a.completion([]string{"bash"}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "pwned")
	fake := "#!/bin/sh\necho 'web-$((6*7))'\necho 'x$(touch${IFS}" + marker + ")'\necho 'db-1'\necho 'prod:db'\necho \"o'brien\"\n"
	os.WriteFile(filepath.Join(dir, "redial"), []byte(fake), 0o700)
	os.WriteFile(filepath.Join(dir, "c.bash"), out.Bytes(), 0o600)
	complete := func(line string) string {
		script := `source c.bash
COMP_WORDBREAKS=$' \t\n"'"'"'><=;|&(:'
COMP_LINE=$1; COMP_POINT=${#1}; _redial; printf '%s\n' "${COMPREPLY[@]}"`
		for _, bash := range []string{"/bin/bash", "bash"} {
			if _, err := exec.LookPath(bash); err != nil {
				continue
			}
			cmd := exec.Command(bash, "-c", script, "x", line)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "HOME=" + dir}
			b, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s: %v\n%s", bash, err, b)
			}
			return string(b)
		}
		t.Skip("bash not installed")
		return ""
	}
	all := complete("redial ")
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a host name ran a command")
	}
	for _, want := range []string{"list\n", "sync\n", `web-\$\(\(6\*7\)\)`, "db-1\n"} {
		if !strings.Contains(all, want) {
			t.Errorf("output lacks %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "web-42") {
		t.Errorf("arithmetic expanded:\n%s", all)
	}
	if got := complete("redial rm we"); !strings.HasPrefix(got, `web-\$`) {
		t.Errorf("rm we: %q", got)
	}
	// After "prod:" readline keeps "prod:" and replaces only what follows.
	if got := strings.TrimSpace(complete("redial prod:")); got != "db" {
		t.Errorf("prod: completed to %q, want db", got)
	}
	// A quote typed so far still matches.
	if got := strings.TrimSpace(complete(`redial o\'`)); got != `o\'brien` {
		t.Errorf("o\\' completed to %q", got)
	}
}

func TestAddRefusesMalformedValues(t *testing.T) {
	a, _ := newApp(t)
	before, _ := os.ReadFile(a.s.Path)
	for _, bad := range [][]string{
		{"x1", "-H", "10.0.0.1\nHost evil"},
		{"x2", "-H", "h", "-o", "Host=evil"},
		{"x3", "-H", "h", "-o", "Match=all"},
		{"x4", "-H", "h", "-o", "Include=/etc/passwd"},
		{"x5", "-H", "h", "-o", "Bad Key=1"},
		{"x6", "-H", "h", "--port", "ssh"},
		{"x7", "-H", "h", "--port", "70000"},
		{"x8", "-H", "h", "-u", "a\rb"},
	} {
		if err := a.add(bad); err == nil {
			t.Errorf("add %q accepted", bad)
		}
	}
	if after, _ := os.ReadFile(a.s.Path); string(after) != string(before) {
		t.Fatalf("file changed:\n%s", after)
	}
}

func TestRmPrefersHostOverFolder(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sessions")
	os.WriteFile(p, []byte("Host lab\n\tHostName 1\n\nHost lab/db\n\tHostName 2\n\nHost -odd\n\tHostName 3\n"), 0o600)
	s, err := session.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	a := &app{s: s, statePath: filepath.Join(dir, "state.json"), out: &out, err: &out}
	if err := a.rm([]string{"lab"}); err != nil {
		t.Fatalf("rm lab: %v", err)
	}
	if a.s.FindHost("lab") != nil || a.s.Find("lab/db") == nil {
		t.Fatal("rm lab should remove the host only")
	}
	if err := a.rm([]string{"--", "-odd"}); err != nil {
		t.Fatalf("rm -- -odd: %v", err)
	}
	if err := a.rm([]string{"-r", "lab"}); err != nil || a.s.Find("lab/db") != nil {
		t.Fatalf("rm -r lab: %v", err)
	}
}

func TestAgentFlagsPerSubcommand(t *testing.T) {
	a, _ := newApp(t)
	for _, bad := range [][]string{
		{"uninstall", "--dry-run"},
		{"uninstall", "--agent", "codex"},
		{"status", "--force"},
		{"install", "--json"},
	} {
		if err := agentCmd(bad, a); err == nil {
			t.Errorf("agent %q accepted", bad)
		}
	}
}

func TestAddPortQuotedAndRmRFolderOnly(t *testing.T) {
	a, _ := newApp(t)
	if err := a.add([]string{"q1", "-H", "h", "-o", `Port="2200"`}); err != nil {
		t.Errorf("quoted port refused: %v", err)
	}
	if err := a.rm([]string{"-r", "q1"}); err == nil {
		t.Error("rm -r removed a host")
	}
	if a.s.FindHost("q1") == nil {
		t.Error("host gone")
	}
}

func TestBuildVersion(t *testing.T) {
	info := func(v string) func() (*debug.BuildInfo, bool) {
		return func() (*debug.BuildInfo, bool) { return &debug.BuildInfo{Main: debug.Module{Version: v}}, true }
	}
	none := func() (*debug.BuildInfo, bool) { return nil, false }
	for _, c := range []struct {
		v    string
		info func() (*debug.BuildInfo, bool)
		want string
	}{
		{"1.0.0", info("v9.9.9"), "1.0.0"}, // set by goreleaser
		{"dev", info("v1.0.1"), "1.0.1"},   // go install ...@v1.0.1
		{"dev", info("(devel)"), "dev"},    // go build in a checkout without VCS info
		{"dev", none, "dev"},
	} {
		if got := buildVersion(c.v, c.info); got != c.want {
			t.Errorf("buildVersion(%q) = %q, want %q", c.v, got, c.want)
		}
	}
}

func importApp(t *testing.T) (*app, *bytes.Buffer) {
	t.Helper()
	a, out := newApp(t)
	a.home = t.TempDir()
	os.MkdirAll(filepath.Join(a.home, ".ssh"), 0o700)
	os.WriteFile(filepath.Join(a.home, ".ssh", "config"), []byte("Host *.corp\n    User me\nHost app.corp\n    Port 2200\nHost nas\n    HostName 192.168.1.20\n"), 0o600)
	os.WriteFile(filepath.Join(a.home, ".ssh", "known_hosts"), []byte("db.corp ssh-ed25519 AAAA\n|1|a=|b= ssh-ed25519 AAAA\n"), 0o600)
	return a, out
}

func exitCode(err error) int {
	var ee *exitError
	if errors.As(err, &ee) {
		return ee.code
	}
	if err != nil {
		return 1
	}
	return 0
}

func TestImportPreviewApplyRerun(t *testing.T) {
	a, out := importApp(t)
	before, _ := os.ReadFile(a.s.Path)
	// nas has the address of home/nas: skipped, so the exit code is 2.
	if code := exitCode(a.importCmd([]string{"ssh-config"})); code != 2 {
		t.Fatalf("preview exit %d\n%s", code, out)
	}
	for _, want := range []string{"Preview", "+ imported/app.corp  me@app.corp:2200", "User me    from ~/.ssh/config:2 (Host *.corp)", "- imported/nas", "already in redial as home/nas", "1 to import, 0 already there, 1 skipped."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("preview lacks %q:\n%s", want, out)
		}
	}
	if after, _ := os.ReadFile(a.s.Path); string(after) != string(before) {
		t.Fatal("a preview wrote the file")
	}

	out.Reset()
	if code := exitCode(a.importCmd([]string{"ssh-config", "--apply", "--host", "app*"})); code != 0 {
		t.Fatalf("apply exit %d\n%s", code, out)
	}
	data, _ := os.ReadFile(a.s.Path)
	if !strings.HasPrefix(string(data), sessionsFile) || !strings.HasSuffix(string(data), "Host imported/app.corp\n\tHostName app.corp\n\tUser me\n\tPort 2200\n") {
		t.Fatalf("file:\n%s", data)
	}
	out.Reset()
	if code := exitCode(a.importCmd([]string{"ssh-config", "--apply", "--host", "app*", "--json"})); code != 0 {
		t.Fatalf("rerun exit %d", code)
	}
	var r jsonReport
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if len(r.Items) != 1 || r.Items[0].Action != "present" || r.Summary["present"] != 1 || !r.Applied {
		t.Fatalf("rerun report %+v", r)
	}
}

func TestImportKnownHostsJSON(t *testing.T) {
	a, out := importApp(t)
	// The hashed line is skipped: exit status 2.
	if code := exitCode(a.importCmd([]string{"known-hosts", "--into", "", "--json"})); code != 2 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	var r jsonReport
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	it := r.Items[0]
	if it.Path != "db.corp" || it.User != "me" || it.Options[1].From != "~/.ssh/config:2 (Host *.corp)" {
		t.Fatalf("item %+v", it)
	}
	if len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "1 hashed (line 2)") {
		t.Fatalf("notes %q", r.Notes)
	}
	out.Reset()
	a.importCmd([]string{"known-hosts", "--no-ssh-config", "--json"})
	var plain jsonReport
	json.Unmarshal(out.Bytes(), &plain)
	if plain.Items[0].User != "" || len(plain.Items[0].Options) != 1 {
		t.Fatalf("--no-ssh-config %+v", plain.Items[0])
	}
}

func TestImportCommandsFromAnotherFile(t *testing.T) {
	a, out := importApp(t)
	other := filepath.Join(a.home, "team.conf")
	os.WriteFile(other, []byte("Host legacy\n    HostName 192.0.2.40\n    ProxyCommand nc %h %p\n"), 0o600)
	if code := exitCode(a.importCmd([]string{"ssh-config", other})); code != 2 || !strings.Contains(out.String(), "use --allow-commands") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	out.Reset()
	if code := exitCode(a.importCmd([]string{"ssh-config", other, "--allow-commands"})); code != 0 || !strings.Contains(out.String(), "runs a command: ProxyCommand") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

func TestImportShowsNoEscapes(t *testing.T) {
	a, out := importApp(t)
	other := filepath.Join(a.home, "team.conf")
	os.WriteFile(other, []byte("Host evil\x1b]0;pwned\x07\n    HostName 192.0.2.5\nHost ok\n    HostName 192.0.2.6\n    User a\x1b[31mred\n"), 0o600)
	before, _ := os.ReadFile(a.s.Path)
	if code := exitCode(a.importCmd([]string{"ssh-config", other, "--apply"})); code != 2 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if strings.ContainsRune(out.String(), 0x1b) || !strings.Contains(out.String(), `evil\x1b]0;pwned\a`) {
		t.Fatalf("output:\n%q", out)
	}
	if after, _ := os.ReadFile(a.s.Path); string(after) != string(before) {
		t.Fatalf("wrote:\n%s", after)
	}
}

func TestImportArguments(t *testing.T) {
	a, out := importApp(t)
	if err := a.importCmd([]string{"--help"}); err != nil || !strings.HasPrefix(out.String(), "usage: redial import") {
		t.Fatalf("help: %v %q", err, out)
	}
	for _, args := range [][]string{
		{},
		{"csv"},
		{"ssh-config", "--nope"},
		{"ssh-config", "--no-ssh-config"},
		{"ssh-config", "a", "b"},
		{"ssh-config", "--into"},
		{"ssh-config", filepath.Join(a.home, "missing")},
	} {
		if err := a.importCmd(args); err == nil || exitCode(err) != 1 {
			t.Errorf("%q: err %v", args, err)
		}
	}
}

func TestImportFlagsParsedOnce(t *testing.T) {
	// --host takes --apply as its pattern: a preview, which must not sync.
	f, err := parseImport([]string{"ssh-config", "--host", "--apply"})
	if err != nil || f.apply || len(f.opts.Hosts) != 1 || f.opts.Hosts[0] != "--apply" {
		t.Fatalf("%+v %v", f, err)
	}
	for _, args := range [][]string{{"ssh-config", "--apply=false"}, {"ssh-config", "--json=1"}} {
		if _, err := parseImport(args); err == nil || !strings.Contains(err.Error(), "takes no value") {
			t.Errorf("%q: %v", args, err)
		}
	}
	// run refuses a bad import before reading or syncing anything.
	var out, errOut bytes.Buffer
	if err := run([]string{"import", "ssh-config", "--apply=false"}, &out, &errOut); err == nil || !strings.Contains(err.Error(), "takes no value") {
		t.Fatalf("run: %v", err)
	}
	out.Reset()
	if err := run([]string{"import", "--help"}, &out, &errOut); err != nil || !strings.HasPrefix(out.String(), "usage: redial import") {
		t.Fatalf("run help: %v %q", err, out.String())
	}
}

func TestImportNoSSHConfigSkipsIt(t *testing.T) {
	a, out := importApp(t)
	cfg := filepath.Join(a.home, ".ssh", "config")
	os.Remove(cfg)
	os.Mkdir(cfg, 0o700) // unreadable as a file
	if err := a.importCmd([]string{"known-hosts"}); err == nil {
		t.Fatal("a broken ~/.ssh/config should stop a resolving import")
	}
	out.Reset()
	if code := exitCode(a.importCmd([]string{"known-hosts", "--no-ssh-config"})); code != 2 || !strings.Contains(out.String(), "+ imported/db.corp") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

func TestImportTwiceWithSessionsIncluded(t *testing.T) {
	a, out := importApp(t)
	os.WriteFile(filepath.Join(a.home, ".ssh", "config"), []byte("Include "+a.s.Path+"\nHost app\n    HostName 192.0.2.30\n"), 0o600)
	for run := 1; run <= 2; run++ {
		out.Reset()
		if code := exitCode(a.importCmd([]string{"ssh-config", "--apply", "--include-duplicates"})); code != 0 {
			t.Fatalf("run %d: exit %d\n%s", run, code, out)
		}
		s, _ := session.Load(a.s.Path)
		a.s = s
	}
	data, _ := os.ReadFile(a.s.Path)
	if strings.Count(string(data), "Host imported/") != 1 || !strings.Contains(out.String(), "0 imported, 1 already there") {
		t.Fatalf("file:\n%s\noutput:\n%s", data, out)
	}
}

func TestImportCountsSkippedLines(t *testing.T) {
	a, out := importApp(t)
	os.WriteFile(filepath.Join(a.home, ".ssh", "known_hosts"), []byte("|1|a=|b= ssh-ed25519 AAAA\n|1|c=|d= ssh-ed25519 AAAA\n"), 0o600)
	if code := exitCode(a.importCmd([]string{"known-hosts"})); code != 2 || !strings.Contains(out.String(), "0 to import, 0 already there, 0 skipped; 2 lines of the file skipped.") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	out.Reset()
	a.importCmd([]string{"known-hosts", "--json"})
	var r jsonReport
	json.Unmarshal(out.Bytes(), &r)
	if r.Summary["skipped-lines"] != 2 {
		t.Fatalf("summary %v", r.Summary)
	}
}

func TestImportEscapesFolder(t *testing.T) {
	a, out := importApp(t)
	a.importCmd([]string{"ssh-config", "--into", "x\x1b[2J"})
	if strings.ContainsRune(out.String(), 0x1b) {
		t.Fatalf("%q", out)
	}
}

func TestImportPreviewDoesNotSync(t *testing.T) {
	home := t.TempDir()
	for k, v := range map[string]string{"HOME": home, "XDG_CONFIG_HOME": filepath.Join(home, "c"), "XDG_STATE_HOME": filepath.Join(home, "s"), "XDG_DATA_HOME": filepath.Join(home, "d")} {
		t.Setenv(k, v)
	}
	os.MkdirAll(filepath.Join(home, "c", "redial"), 0o700)
	os.WriteFile(filepath.Join(home, "c", "redial", "config.toml"), []byte("sync = \"git@example.com:demo/hosts.git\"\n"), 0o600)
	os.MkdirAll(filepath.Join(home, ".ssh"), 0o700)
	os.WriteFile(filepath.Join(home, ".ssh", "config"), []byte("Host app\n    HostName 192.0.2.30\n"), 0o600)
	var out, errOut bytes.Buffer
	// --host takes --apply as its pattern: a preview, so no sync at all
	// (the sync clone is missing, which a sync would report).
	run([]string{"import", "ssh-config", "--host", "--apply"}, &out, &errOut)
	if strings.Contains(errOut.String(), "syncs with") {
		t.Fatalf("preview tried to sync: %s", errOut.String())
	}
	if _, err := os.Stat(filepath.Join(home, "c", "redial", "sessions")); err == nil {
		t.Fatal("preview wrote the sessions file")
	}
	errOut.Reset()
	run([]string{"import", "ssh-config", "--apply"}, &out, &errOut)
	if !strings.Contains(errOut.String(), "syncs with") {
		t.Fatalf("apply did not sync: %q", errOut.String())
	}
}
