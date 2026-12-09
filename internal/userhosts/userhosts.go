// Package userhosts lists the concrete hosts of the user's ~/.ssh/config,
// following Include, so redial can show them read-only.
package userhosts

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/taypo/redial/internal/sshconfig"
)

// Host is a host alias and the block that defines it.
type Host struct {
	Name  string
	Block *sshconfig.Block
}

// Load reads the ssh config at path and returns its concrete hosts: every
// Host pattern without a wildcard or negation, first definition wins, in file
// order. Files in skip (such as redial's own sessions file, when it is
// included) are not read. A missing file gives no hosts.
func Load(path, home string, skip ...string) []Host {
	r := reader{home: home, seen: map[string]bool{}, names: map[string]bool{}}
	for _, s := range skip {
		r.seen[canonical(s)] = true
	}
	r.read(path, 0)
	return r.hosts
}

type reader struct {
	home  string
	seen  map[string]bool
	names map[string]bool
	hosts []Host
}

const maxDepth = 16 // as in ssh

func (r *reader) read(path string, depth int) {
	if depth > maxDepth {
		return
	}
	c := canonical(path)
	if r.seen[c] {
		return
	}
	r.seen[c] = true
	// Only regular files: an Include naming a FIFO would hang startup.
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	f := sshconfig.Parse(data)
	// Include may appear at top level or inside a block; either way the
	// included file's hosts are listed.
	for _, l := range f.Preamble {
		r.include(l, depth)
	}
	for _, b := range f.Blocks {
		if b.Kind == sshconfig.HostBlock {
			for _, p := range b.Patterns() {
				p = strings.Trim(p, `"`)
				if p == "" || strings.ContainsAny(p, "*?!") || r.names[p] {
					continue
				}
				r.names[p] = true
				r.hosts = append(r.hosts, Host{Name: p, Block: b})
			}
		}
		// An Include under Match or a specific Host applies only when that
		// condition holds, which cannot be known here; follow only those that
		// always apply.
		if p := b.Patterns(); b.Kind == sshconfig.HostBlock && len(p) == 1 && p[0] == "*" {
			for _, l := range b.Body {
				r.include(l, depth)
			}
		}
	}
}

func (r *reader) include(l sshconfig.Line, depth int) {
	if l.Kind != sshconfig.Directive || !strings.EqualFold(l.Key, "Include") {
		return
	}
	args, _, _ := sshconfig.Args(l.Value)
	for _, arg := range args {
		pattern := r.expand(arg)
		matches, err := filepath.Glob(pattern)
		if err != nil {
			continue
		}
		for _, m := range matches {
			if hidden(pattern, m) {
				continue
			}
			r.read(m, depth+1)
		}
	}
}

// expand resolves ~ and makes a relative path relative to ~/.ssh, as ssh does
// for the user config.
// hidden reports a match with a part that starts with a dot where the
// pattern's part does not: ssh's glob(3) does not let a wildcard match a
// leading dot.
func hidden(pattern, match string) bool {
	pp := strings.Split(filepath.Clean(pattern), "/")
	mp := strings.Split(filepath.Clean(match), "/")
	if len(pp) != len(mp) {
		return false
	}
	for i := range mp {
		if strings.HasPrefix(mp[i], ".") && !strings.HasPrefix(pp[i], ".") {
			return true
		}
	}
	return false
}

func (r *reader) expand(p string) string {
	if p == "~" {
		return r.home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(r.home, p[2:])
	}
	if !filepath.IsAbs(p) {
		return filepath.Join(r.home, ".ssh", p)
	}
	return p
}

func canonical(p string) string {
	if c, err := filepath.EvalSymlinks(p); err == nil {
		p = c
	}
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}
