package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	if c, err := Load(filepath.Join(dir, "none.toml")); err != nil || c != (Config{}) {
		t.Fatalf("missing file: %+v %v", c, err)
	}
	p := filepath.Join(dir, "config.toml")
	os.WriteFile(p, []byte("browse_command = \"yazi sftp://{user@}{host}\"\nsync = \"git@example.com:demo/hosts.git\"\n"), 0o600)
	c, err := Load(p)
	if err != nil || c.BrowseCommand != "yazi sftp://{user@}{host}" || c.Sync != "git@example.com:demo/hosts.git" {
		t.Fatalf("%+v %v", c, err)
	}
	os.WriteFile(p, []byte("browse_command = "), 0o600)
	if _, err := Load(p); err == nil {
		t.Fatal("broken file should fail")
	}
}

func TestSetSync(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "config.toml")
	if err := SetSync(p, "git@example.com:demo/hosts.git"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "sync = \"git@example.com:demo/hosts.git\"\n" {
		t.Fatalf("new file: %q", b)
	}
	os.WriteFile(p, []byte("# mine\nbrowse_command = \"mc\"\nsync = \"old\"\n"), 0o600)
	if err := SetSync(p, `C:\odd "repo"`); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil || c.Sync != `C:\odd "repo"` || c.BrowseCommand != "mc" {
		t.Fatalf("%+v %v", c, err)
	}
	if b, _ := os.ReadFile(p); !strings.HasPrefix(string(b), "# mine\nbrowse_command") {
		t.Fatalf("other lines changed: %q", b)
	}
	os.WriteFile(p, []byte("browse_command = \"mc\"\n[future]\nx = 1\n"), 0o600)
	if err := SetSync(p, "u"); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(p); err != nil || c.Sync != "u" {
		t.Fatalf("with a table: %+v %v", c, err)
	}
}

func TestSetSyncRefusesMultilineTrap(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	src := "browse_command = \"\"\"\nmc\n[not a table]\n\"\"\"\n"
	os.WriteFile(p, []byte(src), 0o600)
	if _, err := Load(p); err != nil {
		t.Fatalf("fixture does not parse: %v", err)
	}
	if err := SetSync(p, "u"); err == nil {
		c, _ := Load(p)
		t.Fatalf("accepted an edit inside a multi-line string: %+v", c)
	}
	if b, _ := os.ReadFile(p); string(b) != src {
		t.Fatal("file changed although the edit was refused")
	}
}
