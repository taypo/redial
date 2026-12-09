package connect

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/taypo/redial/internal/sshconfig"
)

const block = `Host work/azure/ci-1
	HostName 10.0.0.4
	User azureuser
	Port 2222
	IdentityFile "~/.ssh/azure key.pem"
	ProxyJump bastion.example.com
	SetEnv FOO="a b"
	LocalForward 8080 localhost:80
	LocalForward 5432 db:5432
	DynamicForward 1080
	ServerAliveInterval 15
`

func target(t *testing.T) Target {
	t.Helper()
	f := sshconfig.Parse([]byte(block))
	return FromBlock("work/azure/ci-1", f.Find("work/azure/ci-1"))
}

func TestSSH(t *testing.T) {
	got := target(t).SSH().Args
	want := []string{"ssh",
		"-o", "HostName=10.0.0.4",
		"-o", "User=azureuser",
		"-o", "Port=2222",
		"-o", `IdentityFile="~/.ssh/azure key.pem"`,
		"-o", "ProxyJump=bastion.example.com",
		"-o", `SetEnv=FOO="a b"`,
		"-o", "LocalForward=8080 localhost:80",
		"-o", "LocalForward=5432 db:5432",
		"-o", "DynamicForward=1080",
		"-o", "ServerAliveInterval=15",
		"--", "work/azure/ci-1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if got := Alias("orb").SSH().Args; !reflect.DeepEqual(got, []string{"ssh", "--", "orb"}) {
		t.Fatalf("alias: %q", got)
	}
}

// TestSSHResolves asks the real ssh to resolve the options without connecting.
func TestSSHResolves(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh")
	}
	args := target(t).SSH().Args
	// -G prints the resolved config; -F /dev/null keeps the user's config out.
	cmd := exec.Command("ssh", append([]string{"-G", "-F", "/dev/null"}, args[1:]...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ssh -G: %v\n%s", err, out)
	}
	for _, want := range []string{
		"hostname 10.0.0.4",
		"user azureuser",
		"port 2222",
		"proxyjump bastion.example.com",
		"setenv FOO=a b",
		"identityfile ~/.ssh/azure key.pem",
		"localforward 8080 [localhost]:80",
		"localforward 5432 [db]:5432",
		"dynamicforward 1080",
		"serveraliveinterval 15",
	} {
		if !strings.Contains(string(out), want+"\n") {
			t.Errorf("ssh -G output lacks %q", want)
		}
	}
}

func TestCopyID(t *testing.T) {
	tg := target(t)
	pub := filepath.Join(t.TempDir(), "k.pub")
	os.WriteFile(pub, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEB me@host\n"), 0o600)
	c, err := tg.CopyID(pub, true)
	if err != nil {
		t.Fatal(err)
	}
	if c.Args[0] != "ssh-copy-id" || c.Args[1] != "-i" || c.Args[2] != pub || c.Args[len(c.Args)-2] != "--" || c.Args[len(c.Args)-1] != "work/azure/ci-1" {
		t.Fatalf("ssh-copy-id args %q", c.Args)
	}

	key := filepath.Join(t.TempDir(), "id.pub")
	os.WriteFile(key, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEB me@host\n"), 0o600)
	c, err = tg.CopyID(key, false)
	if err != nil {
		t.Fatal(err)
	}
	if c.Args[0] != "ssh" || c.Args[len(c.Args)-2] != "work/azure/ci-1" || !strings.Contains(c.Args[len(c.Args)-1], "authorized_keys") {
		t.Fatalf("fallback args %q", c.Args)
	}
	if c.Stdin != "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEB me@host\n" {
		t.Fatalf("stdin %q", c.Stdin)
	}
	if _, err := tg.CopyID(filepath.Join(t.TempDir(), "missing.pub"), false); err == nil {
		t.Fatal("missing key should fail")
	}
}

// TestCopyIDFallbackScript runs the fallback script locally against a fake
// home: it must add the key once and keep it once when run again.
func TestCopyIDFallbackScript(t *testing.T) {
	home := t.TempDir()
	key := filepath.Join(home, "id.pub")
	os.WriteFile(key, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEB me@host\n"), 0o600)
	c, err := Target{Name: "x"}.CopyID(key, false)
	if err != nil {
		t.Fatal(err)
	}
	script := c.Args[len(c.Args)-1]
	for range 2 {
		cmd := exec.Command("sh", "-c", script)
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
		cmd.Stdin = strings.NewReader(c.Stdin)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	b, _ := os.ReadFile(filepath.Join(home, ".ssh", "authorized_keys"))
	if string(b) != "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEB me@host\n" {
		t.Fatalf("authorized_keys = %q", b)
	}
	if fi, _ := os.Stat(filepath.Join(home, ".ssh")); fi.Mode().Perm() != 0o700 {
		t.Fatalf(".ssh mode %v", fi.Mode().Perm())
	}
}

func TestBrowse(t *testing.T) {
	tg := target(t)
	if got := tg.Browse(DefaultMCTemplate).Args; !reflect.DeepEqual(got, []string{"mc", ".", "sh://azureuser@10.0.0.4:2222"}) {
		t.Fatalf("mc: %q", got)
	}
	bare := Target{Name: "box", Options: []sshconfig.DirectiveKV{{Key: "HostName", Value: "h"}}}
	if got := bare.Browse(DefaultMCTemplate).Args; !reflect.DeepEqual(got, []string{"mc", ".", "sh://h"}) {
		t.Fatalf("mc without user and port: %q", got)
	}
	if got := tg.Browse("yazi sftp://{user}@{host}:{port} {name}").Args; !reflect.DeepEqual(got, []string{"yazi", "sftp://azureuser@10.0.0.4:2222", "work/azure/ci-1"}) {
		t.Fatalf("custom: %q", got)
	}
	got := tg.Browse("").Args
	if got[0] != "sftp" || got[len(got)-1] != "work/azure/ci-1" || !strings.Contains(strings.Join(got, " "), "-o Port=2222") {
		t.Fatalf("sftp: %q", got)
	}
}

func TestCommandString(t *testing.T) {
	c := Command{Args: []string{"ssh", "-o", "LocalForward=8080 localhost:80", "--", "it's"}}
	if got, want := c.String(), `ssh -o 'LocalForward=8080 localhost:80' -- 'it'\''s'`; got != want {
		t.Fatalf("got %s", got)
	}
}

func TestDestinationForOddNames(t *testing.T) {
	odd := Target{Name: "old/root@box", Options: []sshconfig.DirectiveKV{{Key: "HostName", Value: "10.1.1.1"}}}
	args := odd.SSH().Args
	if args[len(args)-1] != "10.1.1.1" {
		t.Fatalf("a name with @ must not reach ssh as the destination: %q", args)
	}
	if got := target(t).SSH().Args; got[len(got)-1] != "work/azure/ci-1" {
		t.Fatalf("normal names stay the destination: %q", got)
	}
}

func TestKeyScriptKeepsAnUnterminatedLastKey(t *testing.T) {
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".ssh"), 0o700)
	auth := filepath.Join(home, ".ssh", "authorized_keys")
	os.WriteFile(auth, []byte("ssh-ed25519 OLDKEY"), 0o600) // no comment, no final newline
	key := filepath.Join(home, "id.pub")
	os.WriteFile(key, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBC3NzaC1lZDI1NTE5AAAAIAICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgIC me@host\n"), 0o600)
	c, err := Target{Name: "x"}.CopyID(key, false)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", c.Args[len(c.Args)-1])
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	cmd.Stdin = strings.NewReader(c.Stdin)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	b, _ := os.ReadFile(auth)
	if string(b) != "ssh-ed25519 OLDKEY\nssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBC3NzaC1lZDI1NTE5AAAAIAICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgIC me@host\n" {
		t.Fatalf("authorized_keys = %q", b)
	}
}

func TestToolsDropSessionOptions(t *testing.T) {
	tg := Target{Name: "h", Options: []sshconfig.DirectiveKV{
		{Key: "HostName", Value: "10.0.0.1"},
		{Key: "RemoteCommand", Value: "tmux"},
		{Key: "RequestTTY", Value: "yes"},
		{Key: "LocalForward", Value: "8080 x:80"},
		{Key: "ProxyJump", Value: "bastion"},
	}}
	key := filepath.Join(t.TempDir(), "k.pub")
	os.WriteFile(key, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEB me@host\n"), 0o600)
	for name, c := range map[string]Command{"sftp": tg.Browse(""), "copy": func() Command { c, _ := tg.CopyID(key, true); return c }()} {
		all := strings.Join(c.Args, " ")
		if strings.Contains(all, "RemoteCommand=tmux") || strings.Contains(all, "RequestTTY=yes") || strings.Contains(all, "LocalForward") {
			t.Errorf("%s keeps session options: %s", name, all)
		}
		// ~/.ssh/config cannot add them back either: ssh takes the first value.
		if !strings.Contains(all, "RemoteCommand=none") || !strings.Contains(all, "ClearAllForwardings=yes") {
			t.Errorf("%s does not neutralize the user's config: %s", name, all)
		}
		if !strings.Contains(all, "ProxyJump=bastion") {
			t.Errorf("%s lost the route: %s", name, all)
		}
	}
	// The session itself keeps them.
	if !strings.Contains(strings.Join(tg.SSH().Args, " "), "RemoteCommand=tmux") {
		t.Error("ssh lost RemoteCommand")
	}
	if tg.PlainRoute() {
		t.Error("a ProxyJump host is not a plain route")
	}
	plain := Target{Name: "p", Options: []sshconfig.DirectiveKV{{Key: "HostName", Value: "h"}, {Key: "RemoteCommand", Value: "x"}, {Key: "ServerAliveInterval", Value: "5"}}}
	if !plain.PlainRoute() {
		t.Error("user, host and port are a plain route")
	}
}

func TestQuotedHostNameAsDestination(t *testing.T) {
	tg := Target{Name: "old/root@box", Options: []sshconfig.DirectiveKV{{Key: "HostName", Value: `"server.example"`}}}
	args := tg.SSH().Args
	if args[len(args)-1] != "server.example" {
		t.Fatalf("destination %q", args[len(args)-1])
	}
}

func TestUnsafeKeyPathAvoidsSSHCopyID(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, `my "key".pub`)
	os.WriteFile(key, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEB\n"), 0o600)
	c, err := Target{Name: "h"}.CopyID(key, true)
	if err != nil {
		t.Fatal(err)
	}
	if c.Args[0] != "ssh" || c.Stdin != "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEB\n" {
		t.Fatalf("args %q", c.Args)
	}
}

func TestBrowseProgramIsLiteral(t *testing.T) {
	tg := Target{Name: "h", Options: []sshconfig.DirectiveKV{{Key: "HostName", Value: "x"}}}
	if got := tg.Browse("{host} {host}").Args; got[0] != "{host}" || got[1] != "x" {
		t.Fatalf("%q", got)
	}
}

func TestPortable(t *testing.T) {
	tg := Target{Name: "acme/prod/api-1", Options: []sshconfig.DirectiveKV{
		{Key: "HostName", Value: "203.0.113.11"},
		{Key: "LocalForward", Value: "5432 db.example.com:5432"},
		{Key: "ServerAliveInterval", Value: "30"},
		{Key: "User", Value: "deploy"},
		{Key: "Port", Value: "2222"},
		{Key: "IdentityFile", Value: `"~/.ssh/acme key"`},
		{Key: "ProxyJump", Value: "bastion"},
		{Key: "ForwardAgent", Value: "yes"},
		{Key: "RemoteCommand", Value: "tmux new -A -s main"},
		{Key: "RequestTTY", Value: "yes"},
		{Key: "User", Value: "ignored"}, // ssh keeps the first User
	}}
	got := tg.Portable().String()
	want := `ssh -L 5432:db.example.com:5432 -o ServerAliveInterval=30 -p 2222 -i '~/.ssh/acme key' -J bastion -A -o 'RemoteCommand=tmux new -A -s main' -t -- deploy@203.0.113.11`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if got := (Target{Name: "orb"}).Portable().String(); got != "ssh -- orb" {
		t.Fatalf("alias: %s", got)
	}
	// An explicit Port 22 stays: it overrides a Port in the user's config.
	plain := Target{Name: "x", Options: []sshconfig.DirectiveKV{{Key: "HostName", Value: "h"}, {Key: "Port", Value: "22"}}}
	if got := plain.Portable().String(); got != "ssh -p 22 -- h" {
		t.Fatalf("explicit port: %s", got)
	}
	// A destination that starts with - is never read as an option.
	odd := Target{Name: "-oProxyCommand=evil"}
	if args := odd.Portable().Args; args[len(args)-2] != "--" {
		t.Fatalf("no -- before the destination: %q", args)
	}
}

// TestPortableResolves checks with ssh -G that the short form means the
// same as what redial runs.
func TestPortableResolves(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh")
	}
	tg := target(t)
	// ssh -i drops a key file that does not exist (with a warning), while
	// -o IdentityFile keeps it; use a key that exists.
	key := filepath.Join(t.TempDir(), "azure key.pem")
	os.WriteFile(key, []byte("x"), 0o600)
	for i, o := range tg.Options {
		if o.Key == "IdentityFile" {
			tg.Options[i].Value = `"` + key + `"`
		}
	}
	resolve := func(args []string) map[string]bool {
		// Drop a trailing remote command; ssh -G does not take one.
		out, err := exec.Command("ssh", append([]string{"-G", "-F", "/dev/null"}, args[1:]...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("ssh -G %q: %v\n%s", args, err, out)
		}
		lines := map[string]bool{}
		for _, l := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(l, "hostname ") || strings.HasPrefix(l, "user ") || strings.HasPrefix(l, "port ") ||
				strings.HasPrefix(l, "proxyjump ") || strings.HasPrefix(l, "localforward ") || strings.HasPrefix(l, "dynamicforward ") ||
				strings.HasPrefix(l, "identityfile ") || strings.HasPrefix(l, "serveraliveinterval ") || strings.HasPrefix(l, "setenv ") ||
				strings.HasPrefix(l, "proxycommand ") || strings.HasPrefix(l, "remotecommand ") || strings.HasPrefix(l, "requesttty ") {
				lines[l] = true
			}
		}
		return lines
	}
	a, b := resolve(tg.SSH().Args), resolve(tg.Portable().Args)
	// Order matters: ProxyCommand none before ProxyJump disables the jump.
	order := Target{Name: "o", Options: []sshconfig.DirectiveKV{
		{Key: "HostName", Value: "10.0.0.9"},
		{Key: "ProxyCommand", Value: "none"},
		{Key: "ProxyJump", Value: "bastion"},
		{Key: "RemoteCommand", Value: "tmux"},
	}}
	if x, y := resolve(order.SSH().Args), resolve(order.Portable().Args); len(x) != len(y) {
		t.Errorf("order changes the route:\nredial:   %v\nportable: %v", x, y)
	} else {
		for l := range x {
			if !y[l] {
				t.Errorf("order: portable command lacks %q", l)
			}
		}
	}
	if len(a) == 0 || len(a) != len(b) {
		t.Fatalf("redial: %v\nportable: %v", a, b)
	}
	for l := range a {
		if !b[l] {
			t.Errorf("portable command lacks %q", l)
		}
	}
}

func TestReadPublicKey(t *testing.T) {
	dir := t.TempDir()
	good := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEB me@host\n"
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(s), 0o600)
		return p
	}
	if k, err := ReadPublicKey(write("ok.pub", good)); err != nil || k != strings.TrimSpace(good) {
		t.Fatalf("good key: %q %v", k, err)
	}
	priv := write("id_ed25519", "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----\n")
	link := filepath.Join(dir, "evil.pub")
	os.Symlink(priv, link)
	for name, p := range map[string]string{
		"private key behind a .pub link": link,
		"two keys":                       write("two.pub", good+good),
		"not base64":                     write("bad.pub", "ssh-ed25519 !!!notbase64 x\n"),
		"unknown type":                   write("odd.pub", "hello "+"AAAAC3NzaC1lZDI1NTE5AAAAIAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEB"+"\n"),
		"type mismatch":                  write("rsa.pub", "ssh-rsa "+"AAAAC3NzaC1lZDI1NTE5AAAAIAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEB"+"\n"),
		"no key data":                    write("short.pub", "ssh-ed25519 YQ==\n"),
		"empty":                          write("empty.pub", ""),
		"directory":                      dir,
	} {
		if _, err := ReadPublicKey(p); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := (Target{Name: "h"}).CopyID(link, false); err == nil {
		t.Error("CopyID sent a private key")
	}
}

// TestToolCommandsBeatUserConfig checks with ssh -G that session settings in
// the user's ssh config cannot reach copy key: the tool's options come first.
func TestToolCommandsBeatUserConfig(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh")
	}
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config")
	os.WriteFile(cfg, []byte("Host box\n  RemoteCommand tmux\n  SessionType none\n  StdinNull yes\n  ClearAllForwardings no\n  LocalForward 8080 a:80\n"), 0o600)
	key := filepath.Join(dir, "k.pub")
	os.WriteFile(key, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEB me@host\n"), 0o600)
	c, err := Alias("box").CopyID(key, false)
	if err != nil {
		t.Fatal(err)
	}
	// ssh -G with the same options, minus the remote command after the host.
	args := []string{"-G", "-F", cfg}
	for i := 1; i < len(c.Args) && c.Args[i] != "--"; i++ {
		args = append(args, c.Args[i])
	}
	out, err := exec.Command("ssh", append(args, "box")...).CombinedOutput()
	if err != nil {
		t.Fatalf("ssh -G: %v\n%s", err, out)
	}
	got := string(out)
	for _, bad := range []string{"remotecommand tmux", "sessiontype none", "stdinnull yes", "localforward"} {
		if strings.Contains(got, bad) {
			t.Errorf("copy key still gets %q from the user's config", bad)
		}
	}
	if !strings.Contains(got, "clearallforwardings yes") {
		t.Error("forwards not cleared")
	}
}

// TestPortableTrickyValues checks with ssh -G that tokens, IdentityFile none
// and a socket path for ForwardAgent mean the same in the portable command.
func TestPortableTrickyValues(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh")
	}
	targets := []Target{
		{Name: "web", Options: []sshconfig.DirectiveKV{
			{Key: "HostName", Value: "%h.example.com"},
			{Key: "User", Value: "deploy"},
			{Key: "IdentityFile", Value: "none"},
			{Key: "ForwardAgent", Value: "yes"},
			{Key: "ForwardAgent", Value: "/tmp/agent.sock"},
		}},
		{Name: "db", Options: []sshconfig.DirectiveKV{
			{Key: "User", Value: "%u-admin"},
			{Key: "HostName", Value: "192.0.2.5"},
		}},
	}
	g := func(args []string) string {
		out, err := exec.Command("ssh", append([]string{"-G", "-F", "/dev/null"}, args[1:]...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("ssh -G %q: %v\n%s", args, err, out)
		}
		var keep []string
		for _, l := range strings.Split(string(out), "\n") {
			for _, p := range []string{"hostname ", "user ", "identityfile ", "forwardagent "} {
				if strings.HasPrefix(l, p) {
					keep = append(keep, l)
				}
			}
		}
		return strings.Join(keep, "\n")
	}
	for _, tg := range targets {
		if a, b := g(tg.SSH().Args), g(tg.Portable().Args); a != b {
			t.Errorf("%s: redial:\n%s\nportable:\n%s\n(%s)", tg.Name, a, b, tg.Portable())
		}
	}
}

// TestReadPublicKeyRealKeys generates every key type this ssh-keygen makes,
// plus a certificate, and checks each is accepted.
func TestReadPublicKeyRealKeys(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen")
	}
	dir := t.TempDir()
	made := 0
	for _, typ := range []string{"ed25519", "ecdsa", "rsa", "mldsa44-ed25519"} {
		k := filepath.Join(dir, "id_"+typ)
		if out, err := exec.Command("ssh-keygen", "-q", "-t", typ, "-N", "", "-C", "t", "-f", k).CombinedOutput(); err != nil {
			t.Logf("ssh-keygen -t %s: %v %s (skipped)", typ, err, out)
			continue
		}
		made++
		if _, err := ReadPublicKey(k + ".pub"); err != nil {
			t.Errorf("%s: %v", typ, err)
		}
		if _, err := ReadPublicKey(k); err == nil {
			t.Errorf("%s private key accepted", typ)
		}
	}
	if made == 0 {
		t.Skip("ssh-keygen made no keys")
	}
	ca := filepath.Join(dir, "id_ed25519")
	if out, err := exec.Command("ssh-keygen", "-q", "-s", ca, "-I", "t", ca+".pub").CombinedOutput(); err != nil {
		t.Fatalf("sign: %v %s", err, out)
	}
	if _, err := ReadPublicKey(ca + "-cert.pub"); err != nil {
		t.Errorf("certificate: %v", err)
	}
}
