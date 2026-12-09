// Package importer turns hosts from an ssh_config file or a known_hosts file
// into redial hosts. It resolves each name's settings the way ssh does,
// plans what to add or skip against the sessions file, and adds the result.
package importer

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/taypo/redial/internal/sshconfig"
)

// Option is a resolved directive and where it came from.
type Option struct {
	sshconfig.DirectiveKV
	From string // e.g. "~/.ssh/config:3 (Host *.corp)"
}

// entry is one directive of the config, with the conditions under which ssh
// applies it.
type entry struct {
	key, value string
	from       string
	conds      [][]string // Host pattern lists (lowercase) that must all match
	inMatch    bool       // under a Match block, which is not evaluated
	// matchHosts are the host and originalhost criteria of that Match
	// block: when one rules a name out, the block cannot apply to it.
	matchHosts []hostCriterion
}

type hostCriterion struct {
	patterns []string
	negated  bool
}

// global reports whether the entry applies to every host: lines above the
// first Host, Host *, Match all.
func (e entry) global() bool {
	for _, c := range e.conds {
		if len(c) != 1 || c[0] != "*" {
			return false
		}
	}
	return true
}

// Name is a concrete host name on a Host line.
type Name struct {
	Name string
	From string // file:line
}

// Config is an ssh_config file and the files it includes, in the order ssh
// reads them.
type Config struct {
	Path     string
	entries  []entry
	names    []Name
	byName   map[string]bool // lowercase concrete names
	hasMatch bool
	// Problems are includes that could not be read and the like: settings
	// from them are missing.
	Problems []string
	home     string
}

// Names returns the concrete host names, first occurrence of each, in file
// order. A pattern (with * or ?) or a negation is not a name.
func (c *Config) Names() []Name { return c.names }

// HasName reports whether name is a concrete host name in the config.
func (c *Config) HasName(name string) bool { return c != nil && c.byName[strings.ToLower(name)] }

const maxDepth = 16 // as in ssh

// LoadConfig reads path and the files it includes. home resolves ~ and
// Include paths that are not absolute (taken from ~/.ssh, as ssh does for a
// user config).
func LoadConfig(path, home string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &Config{Path: path, byName: map[string]bool{}, home: home}
	r := &reader{c: c, open: map[string]bool{}}
	r.file(path, data, nil, false, 0)
	return c, nil
}

type reader struct {
	c    *Config
	open map[string]bool // files being read, to stop include loops
}

func (r *reader) file(path string, data []byte, outer [][]string, outerMatch bool, depth int) {
	canon := canonical(path)
	if r.open[canon] {
		r.c.Problems = append(r.c.Problems, fmt.Sprintf("%s includes itself; the repeat was skipped", tilde(path, r.c.home)))
		return
	}
	r.open[canon] = true
	defer delete(r.open, canon)

	f := sshconfig.Parse(data)
	n := 0
	at := func() string { return fmt.Sprintf("%s:%d", tilde(path, r.c.home), n) }
	var matchHosts []hostCriterion
	line := func(l sshconfig.Line, conds [][]string, inMatch bool, block string) {
		n++
		if l.Kind != sshconfig.Directive {
			return
		}
		if strings.EqualFold(l.Key, "Include") {
			r.include(l.Value, conds, inMatch, depth, at())
			return
		}
		from := at()
		if block != "" {
			from += " (" + block + ")"
		}
		r.c.entries = append(r.c.entries, entry{key: l.Key, value: l.Value, from: from, conds: conds, inMatch: inMatch, matchHosts: matchHosts})
		if inMatch {
			r.c.hasMatch = true
		}
	}
	for _, l := range f.Preamble {
		line(l, outer, outerMatch, "")
	}
	for _, b := range f.Blocks {
		for _, l := range b.Leading {
			line(l, outer, outerMatch, "")
		}
		n++ // the header
		conds, inMatch := outer, outerMatch
		matchHosts = nil
		block := strings.TrimSpace(b.Header.Key + " " + b.Header.Value)
		if b.Kind == sshconfig.HostBlock {
			var pats []string
			for _, p := range b.Patterns() {
				p = strings.ToLower(strings.Trim(p, `"`))
				if p == "" {
					continue
				}
				pats = append(pats, p)
			}
			conds = append(append([][]string{}, outer...), pats)
			for _, p := range b.Patterns() {
				p = strings.Trim(p, `"`)
				if p == "" || strings.ContainsAny(p, "*?!") || r.c.byName[strings.ToLower(p)] {
					continue
				}
				r.c.byName[strings.ToLower(p)] = true
				r.c.names = append(r.c.names, Name{Name: p, From: at()})
			}
		} else if strings.EqualFold(strings.TrimSpace(b.Header.Value), "all") {
			conds = append(append([][]string{}, outer...), []string{"*"})
		} else {
			inMatch = true
			matchHosts = hostCriteria(b.Header.Value)
		}
		for _, l := range b.Body {
			line(l, conds, inMatch, block)
		}
	}
}

// hostCriteria reads the host and originalhost criteria of a Match line;
// the others (exec, user, localnetwork...) cannot be judged here.
func hostCriteria(v string) []hostCriterion {
	args, _, ok := sshconfig.Args(v)
	if !ok {
		return nil
	}
	var out []hostCriterion
	for i := 0; i < len(args); i++ {
		kw := strings.ToLower(args[i])
		neg := strings.HasPrefix(kw, "!")
		kw = strings.TrimPrefix(kw, "!")
		switch kw {
		case "all", "canonical", "final":
			continue // no argument
		case "host", "originalhost":
			if i+1 < len(args) {
				out = append(out, hostCriterion{patterns: strings.Split(strings.ToLower(args[i+1]), ","), negated: neg})
			}
		}
		i++ // the criterion's argument
	}
	return out
}

func (r *reader) include(value string, conds [][]string, inMatch bool, depth int, at string) {
	args, _, _ := sshconfig.Args(value)
	for _, arg := range args {
		pattern := expandPath(arg, r.c.home)
		matches, err := filepath.Glob(pattern)
		if err != nil {
			r.c.Problems = append(r.c.Problems, fmt.Sprintf("%s: Include %s: %v", at, arg, err))
			continue
		}
		sort.Strings(matches)
		for _, m := range matches {
			if depth+1 > maxDepth {
				r.c.Problems = append(r.c.Problems, fmt.Sprintf("%s: includes nested deeper than %d; %s skipped", at, maxDepth, tilde(m, r.c.home)))
				continue
			}
			data, err := os.ReadFile(m)
			if err != nil {
				if fi, serr := os.Stat(m); serr == nil && fi.IsDir() {
					continue
				}
				r.c.Problems = append(r.c.Problems, fmt.Sprintf("%s: cannot read %s: %v", at, tilde(m, r.c.home), err))
				continue
			}
			r.file(m, data, conds, inMatch, depth+1)
		}
	}
}

// expandPath resolves ~ and ${VAR} and makes a relative path relative to
// ~/.ssh, as ssh does for Include in a user config.
func expandPath(p, home string) string {
	p = os.Expand(p, func(k string) string {
		if k == "HOME" {
			return home
		}
		return os.Getenv(k)
	})
	switch {
	case p == "~":
		return home
	case strings.HasPrefix(p, "~/"):
		return filepath.Join(home, p[2:])
	case !filepath.IsAbs(p):
		return filepath.Join(home, ".ssh", p)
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

// tilde shows a path under home as ~/...
func tilde(p, home string) string {
	if home != "" && strings.HasPrefix(p, home+string(filepath.Separator)) {
		return "~" + p[len(home):]
	}
	return p
}

// multiValued keys add up across blocks instead of the first value winning.
var multiValued = map[string]bool{
	"localforward": true, "remoteforward": true, "dynamicforward": true,
	"identityfile": true, "certificatefile": true, "sendenv": true,
}

// commandKeys run a command on this machine (or, RemoteCommand, on the
// host) when ssh connects.
var commandKeys = map[string]bool{
	"proxycommand": true, "localcommand": true, "knownhostscommand": true, "remotecommand": true,
}

// resolve returns what ssh takes from this config for name: walking the
// directives in order, the first value of each key, every value of the keys
// that add up, from the blocks that match the name. With skipGlobal, values
// from blocks that apply to every host are left out, since ssh reads this
// file itself and still applies them; a key such a block wins is left out
// too, so it stays theirs. matchSkipped reports Match blocks that were not
// evaluated.
func (c *Config) resolve(name string, skipGlobal bool) (opts []Option, matchSkipped bool) {
	lname := strings.ToLower(name)
	seen := map[string]bool{}
	for _, e := range c.entries {
		if e.inMatch {
			if mayMatch(e.matchHosts, lname) {
				matchSkipped = true
			}
			continue
		}
		if !active(e.conds, lname) {
			continue
		}
		k := strings.ToLower(e.key)
		if !multiValued[k] {
			if seen[k] {
				continue
			}
			seen[k] = true
		}
		if skipGlobal && e.global() {
			continue
		}
		opts = append(opts, Option{DirectiveKV: sshconfig.DirectiveKV{Key: e.key, Value: e.value}, From: e.from})
	}
	return opts, matchSkipped
}

// mayMatch reports whether a Match block with these host criteria could
// apply to name: every criterion has to hold for it to apply.
func mayMatch(hosts []hostCriterion, name string) bool {
	for _, h := range hosts {
		if sshconfig.MatchList(h.patterns, name) == h.negated {
			return false
		}
	}
	return true
}

func active(conds [][]string, name string) bool {
	for _, c := range conds {
		if !sshconfig.MatchList(c, name) {
			return false
		}
	}
	return true
}
