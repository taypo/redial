package userhosts

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func names(hosts []Host) []string {
	var out []string
	for _, h := range hosts {
		out = append(out, h.Name)
	}
	return out
}

func TestLoad(t *testing.T) {
	home := t.TempDir()
	ssh := filepath.Join(home, ".ssh")
	write(t, filepath.Join(ssh, "config"), `Include ~/.orbstack/ssh/config
Include conf.d/*.conf
Include "/`+home+`/Library/App Support/sync config"
Include ~/.config/redial/sessions

Host *
	ServerAliveInterval 30

Host gx10 gx10-local !bad
	HostName 192.168.1.50

Host orb
	HostName duplicate
Match host x
	Include loop.conf
`)
	write(t, filepath.Join(home, ".orbstack/ssh/config"), "Host orb\n\tHostName 127.0.0.1\n")
	write(t, filepath.Join(ssh, "conf.d/a.conf"), "Host pi\n\tHostName pi.example.com\n")
	write(t, filepath.Join(ssh, "conf.d/b.conf"), "Host *.lan\n\tUser x\nHost nas\n")
	write(t, filepath.Join(home, "Library/App Support/sync config"), "Host spark\n")
	write(t, filepath.Join(home, ".config/redial/sessions"), "Host home/mini\n")
	write(t, filepath.Join(ssh, "loop.conf"), "Include config\nHost looped\n")

	got := names(Load(filepath.Join(ssh, "config"), home, filepath.Join(home, ".config/redial/sessions")))
	// loop.conf is included under "Match host x", a condition that cannot be
	// known here, so it is not followed.
	want := []string{"orb", "pi", "nas", "spark", "gx10", "gx10-local"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
}

func TestLoadMissing(t *testing.T) {
	if got := Load(filepath.Join(t.TempDir(), "none"), "/"); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}
