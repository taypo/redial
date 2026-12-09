package legacy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const pipScript = `#!%s
# -*- coding: utf-8 -*-
import re
import sys
from redial.__main__ import main
if __name__ == '__main__':
    sys.exit(main())
`

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// fakePython answers "pip show -f redial" with version and files (relative
// to location), writes any other arguments to log, and leaves a mark in
// ran so a test can tell it was run at all.
func fakePython(t *testing.T, path, log, version, location string, files ...string) {
	t.Helper()
	show := "Name: redial\nVersion: " + version + "\nLocation: " + location + "\nRequires: \nFiles:\n"
	for _, f := range files {
		show += "  " + f + "\n"
	}
	write(t, path, "#!/bin/sh\ntouch '"+path+".ran'\nif [ \"$3\" = show ]; then\ncat <<'EOF'\n"+show+"EOF\nexit 0\nfi\necho \"$@\" > '"+log+"'\n", 0o755)
}

func TestFindAndUninstall(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(root, "log")
	lib := filepath.Join(root, "lib")

	// redial 0.9 from pip.
	py := filepath.Join(root, "py", "python3")
	fakePython(t, py, log, "0.9", lib, "../pip/redial", "redial/__main__.py")
	pipDir := filepath.Join(root, "pip")
	write(t, filepath.Join(pipDir, "redial"), strings.Replace(pipScript, "%s", py, 1), 0o755)
	// The running binary, an unrelated script, a launcher that is not
	// executable, and redial 1.0 from PyPI (the wheel puts the binary in
	// bin): never candidates.
	goDir := filepath.Join(root, "go")
	self := filepath.Join(goDir, "redial")
	write(t, self, "\x7fELF binary", 0o755)
	otherDir := filepath.Join(root, "other")
	write(t, filepath.Join(otherDir, "redial"), "#!/bin/sh\necho not ours\n", 0o755)
	plainDir := filepath.Join(root, "plain")
	write(t, filepath.Join(plainDir, "redial"), strings.Replace(pipScript, "%s", py, 1), 0o644)
	wheelDir := filepath.Join(root, "venv", "bin")
	write(t, filepath.Join(wheelDir, "redial"), "\x7fELF another binary", 0o755)
	// A 0.x launcher left behind where pip now has 1.0.
	newPy := filepath.Join(root, "newpy", "python3")
	fakePython(t, newPy, log, "1.0.0", lib, "../stale/redial")
	staleDir := filepath.Join(root, "stale")
	write(t, filepath.Join(staleDir, "redial"), strings.Replace(pipScript, "%s", newPy, 1), 0o755)
	// A copy pip does not list as its file.
	copyDir := filepath.Join(root, "copy")
	write(t, filepath.Join(copyDir, "redial"), strings.Replace(pipScript, "%s", py, 1), 0o755)
	// #!/usr/bin/env python3, resolved through PATH.
	envBin := filepath.Join(root, "envbin")
	fakePython(t, filepath.Join(envBin, "python3"), log, "0.8", lib, "../env/redial")
	envDir := filepath.Join(root, "env")
	write(t, filepath.Join(envDir, "redial"), strings.Replace(pipScript, "%s", "/usr/bin/env python3", 1), 0o755)
	// pip's /bin/sh launchers: quoted for a path with a space, bare for a
	// path too long for #!. One naming something that is not Python is not
	// a candidate.
	body := strings.SplitN(pipScript, "\n", 2)[1]
	spacePy := filepath.Join(root, "my venv", "bin", "python3")
	fakePython(t, spacePy, log, "0.9", lib, "../space/redial")
	spaceDir := filepath.Join(root, "space")
	write(t, filepath.Join(spaceDir, "redial"), "#!/bin/sh\n'''exec' \""+spacePy+"\" \"$0\" \"$@\"\n' '''\n"+body, 0o755)
	longPy := filepath.Join(root, "long", "bin", "python3.13")
	fakePython(t, longPy, log, "0.9", lib, "../longdir/redial")
	longDir := filepath.Join(root, "longdir")
	write(t, filepath.Join(longDir, "redial"), "#!/bin/sh\n'''exec' "+longPy+" \"$0\" \"$@\"\n' '''\n"+body, 0o755)
	evilDir := filepath.Join(root, "evil")
	write(t, filepath.Join(evilDir, "redial"), "#!/bin/sh\n'''exec' /bin/rm \"$0\" \"$@\"\n' '''\n"+body, 0o755)

	t.Setenv("PATH", envBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	path := strings.Join([]string{goDir, pipDir, otherDir, plainDir, wheelDir, staleDir, copyDir, envDir, spaceDir, longDir, evilDir, pipDir, ""}, string(os.PathListSeparator))
	found := Find(path, self)
	var got []string
	for _, f := range found {
		got = append(got, f.Script+" "+strings.Join(f.Python, " "))
	}
	want := []string{
		filepath.Join(pipDir, "redial") + " " + py,
		filepath.Join(staleDir, "redial") + " " + newPy,
		filepath.Join(copyDir, "redial") + " " + py,
		filepath.Join(envDir, "redial") + " /usr/bin/env python3",
		filepath.Join(spaceDir, "redial") + " " + spacePy,
		filepath.Join(longDir, "redial") + " " + longPy,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("found:\n%s", strings.Join(got, "\n"))
	}
	// Finding runs nothing: no Python is asked before the user agrees.
	for _, p := range []string{py, newPy, spacePy, longPy, filepath.Join(envBin, "python3")} {
		if _, err := os.Stat(p + ".ran"); err == nil {
			t.Fatalf("%s ran during Find", p)
		}
	}

	// Uninstall asks pip first: the leftover launcher and the copy are left
	// alone, and pip uninstall never runs for them.
	for _, in := range found[1:3] {
		if _, err := in.Uninstall(); !errors.Is(err, ErrNotOwned) {
			t.Fatalf("%s: err = %v", in.Script, err)
		}
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("pip uninstall ran for a script pip does not own as 0.x")
	}
	for _, in := range []Install{found[0], found[3], found[4], found[5]} {
		os.Remove(log)
		if _, err := in.Uninstall(); err != nil {
			t.Fatalf("%s: %v", in.Script, err)
		}
		b, _ := os.ReadFile(log)
		if strings.TrimSpace(string(b)) != "-m pip uninstall -y redial" {
			t.Fatalf("%s: python got %q", in.Script, b)
		}
	}
	if found[0].Command() != py+" -m pip uninstall -y redial" {
		t.Fatalf("command %q", found[0].Command())
	}
	if got := found[4].Command(); got != "'"+spacePy+"' -m pip uninstall -y redial" {
		t.Fatalf("command for a path with a space: %q", got)
	}

	// Checked again at the time: pip has 1.0 by then, or the launcher was
	// replaced by a binary.
	os.Remove(log)
	fakePython(t, py, log, "1.0.0", lib, "../pip/redial")
	if _, err := found[0].Uninstall(); !errors.Is(err, ErrNotOwned) || !strings.Contains(err.Error(), "not 0.x") {
		t.Fatalf("err = %v", err)
	}
	fakePython(t, py, log, "0.9", lib, "../pip/redial")
	write(t, filepath.Join(pipDir, "redial"), "\x7fELF redial 1.x", 0o755)
	if _, err := found[0].Uninstall(); !errors.Is(err, ErrNotOwned) {
		t.Fatalf("replaced launcher: err = %v", err)
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("pip uninstall ran after the check failed")
	}
}
