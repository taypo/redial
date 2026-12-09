package main

import (
	"bytes"
	"encoding/json"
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
