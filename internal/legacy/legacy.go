// Package legacy finds redial 0.x, the Python version installed with pip,
// so it can be removed once the Go version is in place.
package legacy

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Install is a pip-installed redial: its entry script and the Python it
// runs with.
type Install struct {
	Script string
	Python []string // e.g. ["/usr/bin/python3"] or ["/usr/bin/env", "python3"]
}

// Find looks through the directories of pathEnv (a PATH value) for redial
// scripts written by pip for redial 0.x: executable files whose text is a
// pip launcher for redial with a Python interpreter. self, the running
// executable, is skipped. Nothing is run here; Uninstall asks pip, after
// the user agreed, whether the script really is a file of an installed 0.x.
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
		if err != nil || info.IsDir() || info.Mode().Perm()&0o111 == 0 || (selfInfo != nil && os.SameFile(info, selfInfo)) {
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
	if bytes.HasPrefix(head, []byte("#!/bin/sh\n")) {
		// pip's launcher when the Python path has a space in it (quoted) or
		// is too long for a #! line (bare).
		m := trampoline.FindSubmatch(head)
		if m == nil {
			return nil
		}
		py := string(m[1])
		if py == "" {
			py = string(m[2])
		}
		if b := filepath.Base(py); !strings.HasPrefix(b, "python") && !strings.HasPrefix(b, "pypy") {
			return nil
		}
		return []string{py}
	}
	line, _, _ := bytes.Cut(head[2:], []byte("\n"))
	fields := strings.Fields(string(line))
	if j := strings.Join(fields, " "); len(fields) == 0 || !strings.Contains(j, "python") && !strings.Contains(j, "pypy") {
		return nil
	}
	return fields
}

var trampoline = regexp.MustCompile(`(?m)^'''exec' (?:"([^"]+)"|(\S+)) "\$0" "\$@"$`)

// ErrNotOwned means the script is not, or no longer, a file of a
// pip-installed redial 0.x, so Uninstall left everything as it was.
var ErrNotOwned = errors.New("not redial 0.x from pip")

// owned checks that the script is still a launcher for the same Python and
// asks that Python whether pip has redial 0.x installed with the script as
// one of its files.
func (i Install) owned() error {
	if py := pythonOf(i.Script); strings.Join(py, " ") != strings.Join(i.Python, " ") {
		return fmt.Errorf("%w: %s changed", ErrNotOwned, i.Script)
	}
	args := append(append([]string{}, i.Python[1:]...), "-m", "pip", "show", "-f", "redial")
	out, err := exec.Command(i.Python[0], args...).Output()
	if err != nil {
		return fmt.Errorf("%w: pip show redial: %v", ErrNotOwned, err)
	}
	// Read again after asking pip: a launcher replaced meanwhile is not
	// removed on the strength of the old one.
	if py := pythonOf(i.Script); strings.Join(py, " ") != strings.Join(i.Python, " ") {
		return fmt.Errorf("%w: %s changed", ErrNotOwned, i.Script)
	}
	version, location, files := parseShow(out)
	if !strings.HasPrefix(version, "0.") {
		return fmt.Errorf("%w: pip has redial %q, not 0.x", ErrNotOwned, version)
	}
	script, err := os.Stat(i.Script)
	if err != nil {
		return err
	}
	for _, f := range files {
		if fi, err := os.Stat(filepath.Join(location, f)); err == nil && os.SameFile(fi, script) {
			return nil
		}
	}
	return fmt.Errorf("%w: pip does not list %s as its file", ErrNotOwned, i.Script)
}

// parseShow reads the output of pip show -f.
func parseShow(out []byte) (version, location string, files []string) {
	sc := bufio.NewScanner(bytes.NewReader(out))
	inFiles := false
	for sc.Scan() {
		line := sc.Text()
		switch {
		case inFiles && strings.HasPrefix(line, " "):
			files = append(files, strings.TrimSpace(line))
		case strings.HasPrefix(line, "Version: "):
			version = strings.TrimSpace(strings.TrimPrefix(line, "Version: "))
		case strings.HasPrefix(line, "Location: "):
			location = strings.TrimSpace(strings.TrimPrefix(line, "Location: "))
		default:
			inFiles = line == "Files:"
		}
	}
	return version, location, files
}

// Uninstall checks again that the script belongs to redial 0.x, then
// removes the package with the Python that installed it.
func (i Install) Uninstall() ([]byte, error) {
	if err := i.owned(); err != nil {
		return nil, err
	}
	args := append(append([]string{}, i.Python[1:]...), "-m", "pip", "uninstall", "-y", "redial")
	return exec.Command(i.Python[0], args...).CombinedOutput()
}

// Command is the uninstall command, for showing to the user, quoted for a
// shell where a path needs it.
func (i Install) Command() string {
	var words []string
	for _, w := range i.Python {
		if strings.ContainsAny(w, " \t'\"$`\\") {
			w = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
		}
		words = append(words, w)
	}
	return strings.Join(append(words, "-m", "pip", "uninstall", "-y", "redial"), " ")
}
