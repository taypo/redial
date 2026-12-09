// Package importer turns hosts from an ssh_config file or a known_hosts file
// into redial hosts. It resolves each name's settings the way ssh does,
// plans what to add or skip against the sessions file, and adds the result.
package importer

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	file string // canonical path of the file it is in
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
	userConf bool   // ~/.ssh/config: its files must pass ssh's permission check
	skip     string // canonical path of a file whose names are not offered
	// matchExec is set when a Match block runs a command (exec): ssh -G
	// would run it, so the config is not probed with ssh.
	matchExec bool
}

// Names returns the concrete host names, first occurrence of each, in file
// order. A pattern (with * or ?) or a negation is not a name.
func (c *Config) Names() []Name {
	var out []Name
	seen := map[string]bool{}
	for _, n := range c.names {
		if (c.skip != "" && n.file == c.skip) || seen[n.Name] {
			continue
		}
		seen[n.Name] = true
		out = append(out, n)
	}
	return out
}

// SkipFile leaves the names of path out of Names, while its settings still
// count: the redial sessions file, when ~/.ssh/config includes it, holds
// hosts already imported.
func (c *Config) SkipFile(path string) { c.skip = canonical(path) }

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
	if c.userConf {
		if err := securePermissions(path); err != nil {
			return nil, err
		}
	}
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

	// ssh -G runs a Match exec. Where the raw text holds exec at all, or
	// a carriage return that ssh may split differently, the config is not
	// shown to ssh.
	if bytes.ContainsRune(data, '\r') || bytes.Contains(bytes.ToLower(data), []byte("exec")) {
		r.c.matchExec = true
	}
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
			// ssh expands tokens in Include paths, which redial does not:
			// such a config is not shown to ssh, as it could reach files
			// redial never read.
			// ~user/... is another user's home, which redial does not
			// resolve either.
			if strings.Contains(l.Value, "%") || strings.Contains(l.Value, "~") && !strings.Contains(l.Value, "~/") {
				r.c.matchExec = true
			}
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
				if strings.ContainsAny(p, "*?!") {
					continue
				}
				// Every occurrence is kept: Names drops the skipped file's
				// before it takes the first of each name.
				r.c.byName[p] = true
				r.c.names = append(r.c.names, Name{Name: p, From: at(), file: canon})
			}
		} else if strings.EqualFold(strings.TrimSpace(b.Header.Value), "all") {
			conds = append(append([][]string{}, outer...), []string{"*"})
		} else {
			inMatch = true
			matchHosts = hostCriteria(b.Header.Value)
			if hasExec(b.Header.Value) {
				r.c.matchExec = true
			}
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

// hasExec reports an exec criterion on a Match line.
func hasExec(v string) bool {
	args, _, _ := sshconfig.Args(v)
	for _, a := range args {
		if strings.EqualFold(strings.TrimPrefix(a, "!"), "exec") {
			return true
		}
	}
	return false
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
			// glob(3), which ssh uses, does not let a wildcard match a
			// leading dot, in any part of the path.
			if hiddenMatch(pattern, m) {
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
				// ssh would open it all the same (a FIFO would hang it).
				r.c.matchExec = true
				continue
			}
			r.file(m, data, conds, inMatch, depth+1)
		}
	}
}

// hiddenMatch reports a match with a part that starts with a dot where the
// pattern's part does not.
func hiddenMatch(pattern, match string) bool {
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
	"identityfile2":                   "identityfile",
	"smartcarddevice":                 "pkcs11provider",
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

// runsProgram reports a keyword that runs a program or loads a library,
// under any of its names.
func runsProgram(key string) bool {
	return commandKeys[strings.ToLower(key)] || commandKeys[slot(key)]
}

// resolved is what ssh takes from a config for one name.
type resolved struct {
	opts []Option // to carry
	// deferred are values that a block for every host wins: ssh still
	// reads the file and applies them, so they are not carried, but a
	// folder default for the same setting has to be overruled with them.
	deferred     []Option
	matchSkipped bool // a Match block may apply but was not evaluated
	// sendEnvDoubt says the variables sent may change; the check with
	// ssh -G decides.
	sendEnvDoubt string
	// slots are the settings the config gives the name at all, carried
	// or not.
	slots map[string]bool
	// aliasToken is set when a setting for the name, carried or not, uses
	// %n or %k, which expand to another name once imported.
	aliasToken bool
}

// resolve returns what ssh takes from this config for name: walking the
// directives in order, the first value of each setting and every value of
// the keys that add up, from the blocks that match the name. With
// skipGlobal, what blocks for every host decide is left to ssh, which reads
// this file itself; HostName and IgnoreUnknown are carried all the same,
// and a key that adds up is carried whole, in order, once the name has a
// value of its own (ssh drops the repeats). SendEnv is carried so that the
// variables sent stay the same, or reported when no way does.
func (c *Config) resolve(name string, skipGlobal bool) resolved {
	r := resolved{slots: map[string]bool{}}
	var hits []entry
	own := map[string]bool{} // keys that add up and have a value for this name
	seen := map[string]bool{}
	hostName := name
	for _, e := range c.entries {
		if e.inMatch {
			// ssh checks Match host against the HostName known so far.
			if mayMatch(e.matchHosts, name, hostName) {
				r.matchSkipped = true
			}
			continue
		}
		if !active(e.conds, name) {
			continue
		}
		k := slot(e.key)
		if multiValued[k] {
			own[k] = own[k] || !e.global()
		} else {
			if seen[k] {
				continue
			}
			seen[k] = true
			if k == "hostname" {
				// As ssh matches it: tokens expanded, %% one %.
				hostName = strings.ReplaceAll(expandHostName(unquote(e.value), name), "%%", "%")
			}
		}
		hits = append(hits, e)
		r.slots[k] = true
		if v := strings.ReplaceAll(e.value, "%%", ""); strings.Contains(v, "%n") || strings.Contains(v, "%k") {
			r.aliasToken = true
		}
	}
	for _, e := range c.entries {
		if e.inMatch && mayMatch(e.matchHosts, name, hostName) {
			r.matchSkipped = true
		}
	}
	sendWhole := false
	if skipGlobal {
		sendWhole, r.sendEnvDoubt = sendEnvPlan(hits)
	}
	for _, e := range hits {
		k := slot(e.key)
		o := Option{DirectiveKV: sshconfig.DirectiveKV{Key: e.key, Value: e.value}, From: e.from}
		switch {
		case !skipGlobal || !e.global() || k == "hostname" || k == "ignoreunknown":
			r.opts = append(r.opts, o)
		case k == "sendenv":
			if sendWhole {
				r.opts = append(r.opts, o)
			}
		case multiValued[k]:
			if own[k] {
				r.opts = append(r.opts, o)
			}
		default:
			r.deferred = append(r.deferred, o)
		}
	}
	return r
}

// sendEnvPlan works out how to pass SendEnv on with -o, after which ssh
// reads the file again and applies its blocks for every host: with the
// host's own values, or with every value, whichever sends the same
// variables as before; when neither does, it says why.
func sendEnvPlan(hits []entry) (whole bool, conflict string) {
	var all, own, global []string
	for _, e := range hits {
		if slot(e.key) != "sendenv" {
			continue
		}
		vals := strings.Fields(unquote(e.value))
		all = append(all, vals...)
		if e.global() {
			global = append(global, vals...)
		} else {
			own = append(own, vals...)
		}
	}
	if len(own) == 0 {
		return false, ""
	}
	want := sendEnv(all)
	if sameSet(sendEnv(append(append([]string{}, own...), global...)), want) {
		return false, ""
	}
	if sameSet(sendEnv(append(append([]string{}, all...), global...)), want) {
		return true, ""
	}
	return false, "its SendEnv and the one for every host may not be passed on in an order that sends the same variables"
}

// sendEnv applies SendEnv values in order, as ssh does: a value adds a
// pattern, -pattern removes the patterns it matches.
func sendEnv(vals []string) []string {
	var out []string
	for _, v := range vals {
		if rm, ok := strings.CutPrefix(v, "-"); ok {
			kept := out[:0]
			for _, x := range out {
				if !sshconfig.MatchList([]string{rm}, x) {
					kept = append(kept, x)
				}
			}
			out = kept
			continue
		}
		out = append(out, v)
	}
	return out
}

func sameSet(a, b []string) bool {
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	for _, x := range b {
		if !slices.Contains(a, x) {
			return false
		}
	}
	return true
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
