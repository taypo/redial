package legacy

import (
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
// to location), and writes any other arguments to log.
func fakePython(t *testing.T, path, log, version, location string, files ...string) {
	t.Helper()
	show := "Name: redial\nVersion: " + version + "\nLocation: " + location + "\nRequires: \nFiles:\n"
	for _, f := range files {
		show += "  " + f + "\n"
	}
	write(t, path, "#!/bin/sh\nif [ \"$3\" = show ]; then\ncat <<'EOF'\n"+show+"EOF\nexit 0\nfi\necho \"$@\" > '"+log+"'\n", 0o755)
}

func TestFindAndUninstall(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(root, "log")
	lib := filepath.Join(root, "lib")

	// redial 0.9 from pip: found.
	py := filepath.Join(root, "py", "python3")
	fakePython(t, py, log, "0.9", lib, "../pip/redial", "redial/__main__.py")
	pipDir := filepath.Join(root, "pip")
	write(t, filepath.Join(pipDir, "redial"), strings.Replace(pipScript, "%s", py, 1), 0o755)
	// The running binary and an unrelated script: skipped.
	goDir := filepath.Join(root, "go")
	self := filepath.Join(goDir, "redial")
	write(t, self, "\x7fELF binary", 0o755)
	otherDir := filepath.Join(root, "other")
	write(t, filepath.Join(otherDir, "redial"), "#!/bin/sh\necho not ours\n", 0o755)
	// redial 1.0 from PyPI: the wheel puts the binary itself in bin.
	wheelDir := filepath.Join(root, "venv", "bin")
	write(t, filepath.Join(wheelDir, "redial"), "\x7fELF another binary", 0o755)
	// A 0.x launcher left behind where pip now has 1.0: uninstalling would
	// remove 1.0, so it is skipped.
	newPy := filepath.Join(root, "newpy", "python3")
	fakePython(t, newPy, log, "1.0.0", lib, "../stale/redial")
	staleDir := filepath.Join(root, "stale")
	write(t, filepath.Join(staleDir, "redial"), strings.Replace(pipScript, "%s", newPy, 1), 0o755)
	// A copy pip does not list as its file: skipped.
	copyDir := filepath.Join(root, "copy")
	write(t, filepath.Join(copyDir, "redial"), strings.Replace(pipScript, "%s", py, 1), 0o755)
	// #!/usr/bin/env python3, resolved through PATH.
	envBin := filepath.Join(root, "envbin")
	fakePython(t, filepath.Join(envBin, "python3"), log, "0.8", lib, "../env/redial")
	envDir := filepath.Join(root, "env")
	write(t, filepath.Join(envDir, "redial"), strings.Replace(pipScript, "%s", "/usr/bin/env python3", 1), 0o755)
	// pip's /bin/sh launcher for a Python path with a space.
	spacePy := filepath.Join(root, "my venv", "bin", "python3")
	fakePython(t, spacePy, log, "0.9", lib, "../space/redial")
	spaceDir := filepath.Join(root, "space")
	body := strings.SplitN(pipScript, "\n", 2)[1]
	write(t, filepath.Join(spaceDir, "redial"), "#!/bin/sh\n'''exec' \""+spacePy+"\" \"$0\" \"$@\"\n' '''\n"+body, 0o755)

	t.Setenv("PATH", envBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	path := strings.Join([]string{goDir, pipDir, wheelDir, staleDir, copyDir, otherDir, envDir, spaceDir, pipDir, ""}, string(os.PathListSeparator))
	found := Find(path, self)
	var got []string
	for _, f := range found {
		got = append(got, f.Script+" "+strings.Join(f.Python, " "))
	}
	want := []string{
		filepath.Join(pipDir, "redial") + " " + py,
		filepath.Join(envDir, "redial") + " /usr/bin/env python3",
		filepath.Join(spaceDir, "redial") + " " + spacePy,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("found:\n%s", strings.Join(got, "\n"))
	}
	if _, err := found[0].Uninstall(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	if strings.TrimSpace(string(b)) != "-m pip uninstall -y redial" {
		t.Fatalf("python got %q", b)
	}
	if found[0].Command() != py+" -m pip uninstall -y redial" {
		t.Fatalf("command %q", found[0].Command())
	}

	// Uninstall checks again: if pip has 1.0 by then, it does nothing.
	os.Remove(log)
	fakePython(t, py, log, "1.0.0", lib, "../pip/redial")
	if _, err := found[0].Uninstall(); err == nil || !strings.Contains(err.Error(), "not 0.x") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("pip uninstall ran for 1.0")
	}
}
