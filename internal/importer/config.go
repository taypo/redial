// Package importer turns hosts from an ssh_config file or a known_hosts file
// into redial hosts. It resolves each name's settings the way ssh does,
// plans what to add or skip against the sessions file, and adds the result.
package importer

import (
	"errors"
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
	conds      [][]string // Host pattern lists that must all match, as written
	inMatch    bool       // under a Match block, which is not evaluated
	// matchHosts are the host and originalhost criteria of that Match
	// block: when one rules a name out, the block cannot apply to it.
	matchHosts []hostCriterion
}

type hostCriterion struct {
	patterns []string // lowercase: ssh lowercases the name for Match
	negated  bool
	original bool // originalhost: the name typed; host is the HostName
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
	Path    string
	entries []entry
	names   []Name
	byName  map[string]bool // concrete names
	// Problems are includes that could not be read and the like: settings
	// from them are missing.
	Problems []string
	home     string
	userConf bool // ~/.ssh/config: its includes must pass ssh's permission check
}

// Names returns the concrete host names, first occurrence of each, in file
// order. A pattern (with * or ?) or a negation is not a name.
func (c *Config) Names() []Name { return c.names }

// HasName reports whether name is a concrete host name in the config.
func (c *Config) HasName(name string) bool { return c != nil && c.byName[name] }

const maxDepth = 16 // as in ssh

// LoadConfig reads path and the files it includes. home resolves ~ and
// Include paths that are not absolute (taken from ~/.ssh, as ssh does for a
// user config).
func LoadConfig(path, home string) (*Config, error) {
	data, err := readRegular(path)
	if err != nil {
		return nil, err
	}
	c := &Config{Path: path, byName: map[string]bool{}, home: home,
		userConf: canonical(path) == canonical(filepath.Join(home, ".ssh", "config"))}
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
			// ssh matches Host patterns against the name as typed, case
			// and all: Host WEB* takes WEB-1 but not web-1.
			var pats []string
			for _, p := range b.Patterns() {
				if p = strings.Trim(p, `"`); p != "" {
					pats = append(pats, p)
				}
			}
			conds = append(append([][]string{}, outer...), pats)
			for _, p := range pats {
				if strings.ContainsAny(p, "*?!") || r.c.byName[p] {
					continue
				}
				r.c.byName[p] = true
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
				out = append(out, hostCriterion{patterns: strings.Split(strings.ToLower(args[i+1]), ","), negated: neg, original: kw == "originalhost"})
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
			// glob(3), which ssh uses, does not let * match a leading dot.
			if strings.HasPrefix(filepath.Base(m), ".") && !strings.HasPrefix(filepath.Base(pattern), ".") {
				continue
			}
			if fi, err := os.Stat(m); err == nil && fi.IsDir() {
				continue
			}
			if depth+1 > maxDepth {
				r.c.Problems = append(r.c.Problems, fmt.Sprintf("%s: includes nested deeper than %d; %s skipped", at, maxDepth, tilde(m, r.c.home)))
				continue
			}
			data, err := readRegular(m)
			if err == nil && r.c.userConf {
				err = securePermissions(m)
			}
			if err != nil {
				r.c.Problems = append(r.c.Problems, fmt.Sprintf("%s: cannot use %s: %v", at, tilde(m, r.c.home), err))
				continue
			}
			r.file(m, data, conds, inMatch, depth+1)
		}
	}
}

// readRegular reads a regular file: a FIFO or a device named by an Include
// would hang or mislead the import.
func readRegular(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	return os.ReadFile(path)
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

// slots maps keywords that set the same thing to one name: aliases, and
// ProxyJump and ProxyCommand, of which the first one found wins.
var slots = map[string]string{
	"proxyjump": "proxy", "proxycommand": "proxy",
	"pubkeyacceptedkeytypes":          "pubkeyacceptedalgorithms",
	"hostbasedkeytypes":               "hostbasedacceptedalgorithms",
	"hostbasedacceptedkeytypes":       "hostbasedacceptedalgorithms",
	"challengeresponseauthentication": "kbdinteractiveauthentication",
	"skeyauthentication":              "kbdinteractiveauthentication",
	"tisauthentication":               "kbdinteractiveauthentication",
	"dsaauthentication":               "pubkeyauthentication",
}

// slot is the setting a keyword sets.
func slot(key string) string {
	k := strings.ToLower(key)
	if s, ok := slots[k]; ok {
		return s
	}
	return k
}

// commandKeys run a program on this machine (or, RemoteCommand, on the
// host) or load a library into ssh when it connects.
var commandKeys = map[string]bool{
	"proxycommand": true, "localcommand": true, "knownhostscommand": true, "remotecommand": true,
	"pkcs11provider": true, "securitykeyprovider": true, "xauthlocation": true,
}

// resolved is what ssh takes from a config for one name.
type resolved struct {
	opts []Option // to carry
	// deferred are values that a block for every host wins: ssh still
	// reads the file and applies them, so they are not carried, but a
	// folder default for the same setting has to be overruled with them.
	deferred     []Option
	matchSkipped bool // a Match block may apply but was not evaluated
	// conflict says why the settings cannot be passed on as they are.
	conflict string
}

// resolve returns what ssh takes from this config for name: walking the
// directives in order, the first value of each setting and every value of
// the keys that add up, from the blocks that match the name. With
// skipGlobal, what blocks for every host decide is left to ssh, which reads
// this file itself; HostName and IgnoreUnknown are carried all the same,
// and a key that adds up is carried whole, in order, once the name has a
// value of its own (ssh drops the repeats), except SendEnv, whose order
// does not matter.
func (c *Config) resolve(name string, skipGlobal bool) resolved {
	var r resolved
	var hits []entry
	own := map[string]bool{} // keys that add up and have a value for this name
	seen := map[string]bool{}
	hostName := name
	for _, e := range c.entries {
		if e.inMatch || !active(e.conds, name) {
			continue
		}
		k := strings.ToLower(e.key)
		if multiValued[k] {
			own[k] = own[k] || !e.global()
		} else {
			if seen[slot(k)] {
				continue
			}
			seen[slot(k)] = true
			if k == "hostname" {
				hostName = expandHostName(unquote(e.value), name)
			}
		}
		hits = append(hits, e)
	}
	for _, e := range c.entries {
		if e.inMatch && mayMatch(e.matchHosts, name, hostName) {
			r.matchSkipped = true
		}
	}
	if skipGlobal {
		r.conflict = sendEnvConflict(hits)
	}
	for _, e := range hits {
		k := strings.ToLower(e.key)
		o := Option{DirectiveKV: sshconfig.DirectiveKV{Key: e.key, Value: e.value}, From: e.from}
		switch {
		case !skipGlobal || !e.global() || k == "hostname" || k == "ignoreunknown":
			r.opts = append(r.opts, o)
		case multiValued[k]:
			// SendEnv names a set of variables, and ssh keeps repeats:
			// the host's own are enough.
			if own[k] && k != "sendenv" {
				r.opts = append(r.opts, o)
			}
		default:
			r.deferred = append(r.deferred, o)
		}
	}
	return r
}

// sendEnvConflict reports a SendEnv -VAR of the host's own while a block
// for every host sends variables too: ssh reads ~/.ssh/config again after
// the -o options and would send them after all.
func sendEnvConflict(hits []entry) string {
	global, remove := false, false
	for _, e := range hits {
		if !strings.EqualFold(e.key, "SendEnv") {
			continue
		}
		if e.global() {
			global = true
			continue
		}
		for _, v := range strings.Fields(unquote(e.value)) {
			remove = remove || strings.HasPrefix(v, "-")
		}
	}
	if global && remove {
		return "SendEnv removes a variable that Host * sends; redial cannot pass that on"
	}
	return ""
}

// mayMatch reports whether a Match block with these host criteria could
// apply: every criterion has to hold for it to apply. originalhost is
// matched against the name, host against the HostName it resolves to.
func mayMatch(hosts []hostCriterion, name, hostName string) bool {
	for _, h := range hosts {
		n := hostName
		if h.original {
			n = name
		}
		if sshconfig.MatchList(h.patterns, strings.ToLower(n)) == h.negated {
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
