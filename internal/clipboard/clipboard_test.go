package clipboard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// fakeTools puts clipboard tools that write their input to a file first on
// PATH, and returns that file.
func fakeTools(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "clip")
	for _, name := range []string{"pbcopy", "wl-copy", "xclip", "xsel"} {
		os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\ncat > "+out+"\n"), 0o755)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return out
}

func TestCopyLocal(t *testing.T) {
	out := fakeTools(t)
	t.Setenv("SSH_TTY", "")
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("DISPLAY", ":0")
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	if err := Copy("deploy@203.0.113.11"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(out); string(b) != "deploy@203.0.113.11" {
		t.Fatalf("clipboard got %q", b)
	}
}

func TestCopyOverSSHUsesTheTerminal(t *testing.T) {
	out := fakeTools(t)
	t.Setenv("SSH_TTY", "/dev/pts/1")
	t.Setenv("DISPLAY", ":0")
	if err := Copy("x"); !errors.Is(err, ErrUseTerminal) {
		t.Fatalf("err %v", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a local tool ran inside an SSH session")
	}
}
