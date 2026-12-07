// Package legacy finds redial 0.x, the Python version installed with pip,
// so it can be removed once the Go version is in place.
package legacy

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Install is a pip-installed redial: its entry script and the Python it
// runs with.
type Install struct {
	Script string
	Python []string // e.g. ["/usr/bin/python3"] or ["/usr/bin/env", "python3"]
}

// Find looks through the directories of pathEnv (a PATH value) for redial
// scripts written by pip. self, the running executable, is skipped.
func Find(pathEnv, self string) []Install {
	selfInfo, _ := os.Stat(self)
	seen := map[string]bool{}
	var out []Install
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, "redial")
		real, err := filepath.EvalSymlinks(p)
		if err != nil || seen[real] {
			continue
		}
		seen[real] = true
		info, err := os.Stat(real)
		if err != nil || info.IsDir() || (selfInfo != nil && os.SameFile(info, selfInfo)) {
			continue
		}
		if py := pythonOf(real); py != nil {
			out = append(out, Install{Script: p, Python: py})
		}
	}
	return out
}

// pythonOf returns the interpreter of a pip entry script for redial, or nil
// when the file is something else.
func pythonOf(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	head := make([]byte, 1024)
	n, _ := f.Read(head)
	head = head[:n]
	if !bytes.HasPrefix(head, []byte("#!")) || !bytes.Contains(head, []byte("from redial")) {
		return nil
	}
	line, _, _ := bytes.Cut(head[2:], []byte("\n"))
	fields := strings.Fields(string(line))
	if len(fields) == 0 || !strings.Contains(strings.Join(fields, " "), "python") {
		return nil
	}
	return fields
}

// Uninstall removes the package with the Python that installed it.
func (i Install) Uninstall() ([]byte, error) {
	args := append(append([]string{}, i.Python[1:]...), "-m", "pip", "uninstall", "-y", "redial")
	return exec.Command(i.Python[0], args...).CombinedOutput()
}

// Command is the uninstall command, for showing to the user.
func (i Install) Command() string {
	return strings.Join(append(append([]string{}, i.Python...), "-m", "pip", "uninstall", "-y", "redial"), " ")
}
