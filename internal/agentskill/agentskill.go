// Package agentskill installs the redial skill where coding agents look for
// skills, and keeps track of what it wrote so it never overwrites a file the
// user changed.
package agentskill

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/taypo/redial/internal/atomicfile"
)

// Name is the skill's directory name.
const Name = "redial"

// Agents an install can target. Codex, Cursor, Copilot and Gemini CLI all
// read ~/.agents/skills, so they share "universal"; Claude Code reads only
// ~/.claude/skills.
var agentDirs = map[string]string{
	"universal":   ".agents",
	"codex":       ".agents",
	"cursor":      ".agents",
	"copilot":     ".agents",
	"gemini-cli":  ".agents",
	"claude-code": ".claude",
	"claude":      ".claude",
}

// Target is one place the skill goes.
type Target struct {
	Agent string // "universal" or "claude-code"
	Dir   string // .../skills/redial
}

// Targets lists where to install for the given agent names. With none, it is
// ~/.agents/skills, plus ~/.claude/skills when ~/.claude exists.
func Targets(home string, agents []string) ([]Target, error) {
	if len(agents) == 0 {
		agents = []string{"universal"}
		if fi, err := os.Stat(filepath.Join(home, ".claude")); err == nil && fi.IsDir() {
			agents = append(agents, "claude-code")
		}
	}
	var out []Target
	seen := map[string]bool{}
	for _, a := range agents {
		d, ok := agentDirs[a]
		if !ok {
			return nil, fmt.Errorf("unknown agent %q (want universal, claude-code, codex, cursor, copilot or gemini-cli)", a)
		}
		if seen[d] {
			continue
		}
		seen[d] = true
		name := "universal"
		if d == ".claude" {
			name = "claude-code"
		}
		out = append(out, Target{Agent: name, Dir: filepath.Join(home, d, "skills", Name)})
	}
	return out, nil
}

// Manifest records the files an install wrote and their hashes.
type Manifest struct {
	Version string            `json:"version"`
	Files   map[string]string `json:"files"` // absolute path -> sha256
}

// LoadManifest reads the manifest; a missing one is empty.
func LoadManifest(p string) (Manifest, error) {
	m := Manifest{Files: map[string]string{}}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("%s: %w", p, err)
	}
	if m.Files == nil {
		m.Files = map[string]string{}
	}
	return m, nil
}

func (m Manifest) save(p string) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(p, append(data, '\n'), 0o600)
}

// Files returns the skill's files by path relative to the skill directory,
// with the version filled in.
func Files(fsys fs.FS, version string) (map[string][]byte, error) {
	out := map[string][]byte{}
	err := fs.WalkDir(fsys, Name, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(p, Name+"/")
		if rel == "SKILL.md" {
			data = []byte(strings.ReplaceAll(string(data), "{{VERSION}}", version))
		}
		out[rel] = data
		return nil
	})
	return out, err
}

func hash(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// State of a target.
const (
	StateMissing  = "not installed"
	StateCurrent  = "up to date"
	StateOutdated = "outdated"
	StateModified = "modified"
)

// Report is what happened, or would happen, to one target.
type Report struct {
	Target   Target   `json:"-"`
	Agent    string   `json:"agent"`
	Dir      string   `json:"dir"`
	State    string   `json:"state"`              // before the install
	Action   string   `json:"action,omitempty"`   // installed, updated, up to date, skipped
	Modified []string `json:"modified,omitempty"` // files the user changed
}

// fileState compares a file on disk with the new content and the manifest.
func fileState(p string, want []byte, man Manifest) string {
	fi, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return StateMissing
	}
	if err != nil || !fi.Mode().IsRegular() || linkedDir(filepath.Dir(p)) {
		// Unreadable, a link, or anything but a plain file: not ours to
		// touch.
		return StateModified
	}
	have, err := os.ReadFile(p)
	if err != nil {
		return StateModified
	}
	h := hash(have)
	switch {
	case h == hash(want):
		return StateCurrent
	case man.Files[p] == h:
		return StateOutdated
	default:
		return StateModified
	}
}

// linkedDir reports whether dir, or its parent up to the skills directory,
// is a symbolic link, which would send writes outside the target.
func linkedDir(dir string) bool {
	for d := dir; d != filepath.Dir(d); d = filepath.Dir(d) {
		if fi, err := os.Lstat(d); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return true
		}
		if filepath.Base(d) == "skills" {
			break // the skills directory itself is checked too
		}
	}
	return false
}

// Check reports the state of each target without changing anything.
func Check(targets []Target, files map[string][]byte, man Manifest) []Report {
	var out []Report
	for _, t := range targets {
		r := Report{Target: t, Agent: t.Agent, Dir: t.Dir}
		missing, current := 0, 0
		for _, rel := range sorted(files) {
			p := filepath.Join(t.Dir, filepath.FromSlash(rel))
			switch fileState(p, files[rel], man) {
			case StateMissing:
				missing++
			case StateCurrent:
				current++
			case StateModified:
				r.Modified = append(r.Modified, rel)
			}
		}
		switch {
		case missing == len(files):
			r.State = StateMissing
		case len(r.Modified) > 0:
			r.State = StateModified
		case current == len(files):
			r.State = StateCurrent
		default:
			r.State = StateOutdated
		}
		out = append(out, r)
	}
	return out
}

// Install writes the skill into each target. A file the user changed, or one
// redial did not write, is left alone unless force is set. With dryRun it
// only reports. It returns the reports and whether any target was skipped.
func Install(targets []Target, files map[string][]byte, version, manifestPath string, dryRun, force bool) ([]Report, bool, error) {
	man, err := LoadManifest(manifestPath)
	if err != nil {
		return nil, false, err
	}
	reports := Check(targets, files, man)
	skipped := false
	// Whatever happens to a later target, files already written are
	// recorded, so a retry or uninstall knows they are redial's.
	saveOnError := func(err error) ([]Report, bool, error) {
		if !dryRun {
			man.Version = version
			_ = man.save(manifestPath)
		}
		return reports, skipped, err
	}
	for i := range reports {
		r := &reports[i]
		switch {
		case r.State == StateCurrent:
			r.Action = "up to date"
		case r.State == StateModified && !force:
			r.Action = "skipped"
			skipped = true
		case r.State == StateMissing:
			r.Action = "installed"
		default:
			r.Action = "updated"
		}
		if dryRun || r.Action == "skipped" {
			continue
		}
		for _, rel := range sorted(files) {
			p := filepath.Join(r.Dir, filepath.FromSlash(rel))
			switch fileState(p, files[rel], man) {
			case StateCurrent:
				// Already right. Ours stays ours; a copy someone else put
				// there is left unclaimed, so uninstall never deletes it.
				continue
			case StateModified:
				if !force {
					continue
				}
			}
			if linkedDir(filepath.Dir(p)) {
				return saveOnError(fmt.Errorf("%s is under a symbolic link; not writing there", p))
			}
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return saveOnError(err)
			}
			if fi, err := os.Lstat(p); err == nil && !fi.Mode().IsRegular() {
				// --force replaces a link with a file, never writes through it.
				if err := os.Remove(p); err != nil {
					return saveOnError(err)
				}
			}
			if err := atomicfile.Write(p, files[rel], 0o644); err != nil {
				return saveOnError(err)
			}
			man.Files[p] = hash(files[rel])
		}
		// Files an older version wrote that this one no longer has.
		for p, h := range man.Files {
			if !strings.HasPrefix(p, r.Dir+string(filepath.Separator)) {
				continue
			}
			rel := filepath.ToSlash(strings.TrimPrefix(p, r.Dir+string(filepath.Separator)))
			if _, ok := files[rel]; ok {
				continue
			}
			if linkedDir(filepath.Dir(p)) {
				continue // never remove through a link
			}
			if have, err := os.ReadFile(p); err == nil && hash(have) == h {
				_ = os.Remove(p)
			}
			delete(man.Files, p)
		}
	}
	if dryRun {
		return reports, skipped, nil
	}
	man.Version = version
	return reports, skipped, man.save(manifestPath)
}

// Uninstall removes the files redial wrote, except those the user changed,
// and returns the paths it kept.
func Uninstall(manifestPath string) (removed, kept []string, err error) {
	man, err := LoadManifest(manifestPath)
	if err != nil {
		return nil, nil, err
	}
	dirs := map[string]bool{}
	for _, p := range sorted(man.Files) {
		if linkedDir(filepath.Dir(p)) {
			kept = append(kept, p) // never remove through a link
			continue
		}
		have, err := os.ReadFile(p)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil || hash(have) != man.Files[p]:
			kept = append(kept, p)
			continue
		default:
			if err := os.Remove(p); err != nil {
				return removed, kept, err
			}
			removed = append(removed, p)
		}
		for d := filepath.Dir(p); filepath.Base(d) != "skills" && d != "/" && d != "."; d = filepath.Dir(d) {
			dirs[d] = true
		}
		delete(man.Files, p)
	}
	// Deepest first, and only when empty.
	var ds []string
	for d := range dirs {
		ds = append(ds, d)
	}
	sort.Slice(ds, func(i, j int) bool { return len(ds[i]) > len(ds[j]) })
	for _, d := range ds {
		_ = os.Remove(d)
	}
	if len(man.Files) == 0 {
		if err := os.Remove(manifestPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, kept, err
		}
		return removed, kept, nil
	}
	return removed, kept, man.save(manifestPath)
}

func sorted[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Version reads metadata.redial-version from an installed SKILL.md.
func Version(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), ":"); ok && k == "redial-version" {
			return strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return ""
}
