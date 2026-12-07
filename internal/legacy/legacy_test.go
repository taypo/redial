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

func TestFindAndUninstall(t *testing.T) {
	root := t.TempDir()
	// A fake python that records its arguments.
	log := filepath.Join(root, "log")
	py := filepath.Join(root, "py", "python3")
	write(t, py, "#!/bin/sh\necho \"$@\" > "+log+"\n", 0o755)

	pipDir := filepath.Join(root, "pip")
	write(t, filepath.Join(pipDir, "redial"), strings.Replace(pipScript, "%s", py, 1), 0o755)
	goDir := filepath.Join(root, "go")
	self := filepath.Join(goDir, "redial")
	write(t, self, "\x7fELF binary", 0o755)
	otherDir := filepath.Join(root, "other")
	write(t, filepath.Join(otherDir, "redial"), "#!/bin/sh\necho not ours\n", 0o755)
	envDir := filepath.Join(root, "env")
	write(t, filepath.Join(envDir, "redial"), strings.Replace(pipScript, "%s", "/usr/bin/env python3", 1), 0o755)
	// redial 1.0 from PyPI: the wheel puts the binary itself in bin.
	wheelDir := filepath.Join(root, "venv", "bin")
	write(t, filepath.Join(wheelDir, "redial"), "\x7fELF another binary", 0o755)

	path := strings.Join([]string{goDir, pipDir, wheelDir, otherDir, envDir, pipDir, ""}, string(os.PathListSeparator))
	found := Find(path, self)
	if len(found) != 2 {
		t.Fatalf("found %+v", found)
	}
	if found[0].Script != filepath.Join(pipDir, "redial") || found[0].Python[0] != py {
		t.Fatalf("first %+v", found[0])
	}
	if strings.Join(found[1].Python, " ") != "/usr/bin/env python3" {
		t.Fatalf("env python %+v", found[1])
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
}
