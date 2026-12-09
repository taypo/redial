package importer

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/taypo/redial/internal/sshconfig"
)

// Candidate is a host that can be imported: a name and the settings that
// keep it connecting the way it did.
type Candidate struct {
	Name     string
	From     string // where the name was found, file:line
	Options  []Option
	Warnings []string
	// Deferred are values ~/.ssh/config gives every host (Host *) that win
	// for this name: ssh still applies them, so they are not written,
	// unless the target folder sets the same thing and would overrule them.
	Deferred []Option
	// Conflict says why the settings cannot be passed on as they are.
	Conflict string
	// Commands are the keys that run a program (ProxyCommand...).
	Commands []string
	// Trusted is set for hosts from the user's own ~/.ssh/config, whose
	// commands already run when they connect.
	Trusted bool
	// JumpUnresolved is set when a ProxyJump host will not be found when
	// connecting; the TUI leaves such a host unticked.
	JumpUnresolved bool

	// probe is how ssh -G shows the host before the import (arguments,
	// -F included); afterConfig is the config ssh reads after it ("none"
	// for a file that ssh does not read by itself). noProbe says why the
	// host cannot be checked that way.
	probe       []string
	afterConfig string
	noProbe     string
	// sourceSlots are the settings the source gives the name at all.
	sourceSlots map[string]bool
}

// Directives returns the settings to write.
func (c Candidate) Directives() []sshconfig.DirectiveKV {
	out := make([]sshconfig.DirectiveKV, 0, len(c.Options))
	for _, o := range c.Options {
		out = append(out, o.DirectiveKV)
	}
	return out
}

// Get returns the first value of key, unquoted.
func (c Candidate) Get(key string) string { return get(c.Options, key) }

func get(opts []Option, key string) string {
	for _, o := range opts {
		if strings.EqualFold(o.Key, key) {
			return unquote(o.Value)
		}
	}
	return ""
}

func matchWarning(c *Config) string {
	return "Match blocks in " + tilde(c.Path, c.home) + " were not evaluated and may change its settings"
}

// FromConfig makes a candidate of every concrete name in c. trusted marks
// the user's own ~/.ssh/config: ssh keeps reading it, so what it applies to
// every host is left to it. user is that config (nil when there is none),
// for checking that a jump host can still be found.
func FromConfig(c *Config, trusted bool, user *Config) []Candidate {
	var out []Candidate
	for _, n := range c.Names() {
		r := c.resolve(n.Name, trusted)
		cand := finish(n.Name, n.Name, r.opts, n.From)
		cand.Deferred, cand.sourceSlots = r.deferred, r.slots
		cand.Trusted = trusted
		if r.sendEnvDoubt != "" {
			cand.Warnings = append(cand.Warnings, r.sendEnvDoubt)
		}
		if r.matchSkipped {
			cand.Warnings = append(cand.Warnings, matchWarning(c))
		}
		if !trusted {
			w := jumpWarnings(cand, c, user)
			cand.Warnings = append(cand.Warnings, w...)
			cand.JumpUnresolved = len(w) > 0
			// ssh builds a shell command from ProxyJump when it reads it
			// from a file: anything but plain hops runs like ProxyCommand.
			if j := cand.Get("ProxyJump"); j != "" && !plainJump(j) {
				cand.Commands = append(cand.Commands, "ProxyJump")
			}
		}
		cand.probe = []string{"-F", c.Path, "--", n.Name}
		cand.afterConfig = "none"
		if trusted {
			cand.afterConfig = c.Path
		}
		if c.matchExec {
			cand.noProbe = "Match exec in " + tilde(c.Path, c.home)
		}
		if cand.hasNameToken() {
			cand.noProbe = "%n in a setting"
		}
		out = append(out, cand)
	}
	checkWithSSH(out)
	return out
}

var hopRE = regexp.MustCompile(`^(ssh://)?([A-Za-z0-9._][A-Za-z0-9._-]*@)?(\[[0-9A-Fa-f:.]+(%[A-Za-z0-9._-]+)?\]|[A-Za-z0-9._][A-Za-z0-9._-]*)(:[0-9]{1,5})?$`)

// plainJump reports a ProxyJump of plain [user@]host[:port] hops, or none.
func plainJump(v string) bool {
	if strings.EqualFold(v, "none") {
		return true
	}
	for _, hop := range strings.Split(v, ",") {
		if !hopRE.MatchString(hop) {
			return false
		}
	}
	return true
}

// ForName resolves one name of the user's ~/.ssh/config as FromConfig
// would: what the copy action offers for a host it shows read-only.
func ForName(user *Config, name string) Candidate {
	r := user.resolve(name, true)
	c := finish(name, name, r.opts, "")
	c.Deferred = r.deferred
	c.Trusted = true
	if r.sendEnvDoubt != "" {
		c.Warnings = append(c.Warnings, r.sendEnvDoubt)
	}
	if r.matchSkipped {
		c.Warnings = append(c.Warnings, matchWarning(user))
	}
	cs := []Candidate{c}
	checkWithSSH(cs)
	return cs[0]
}

// FromKnownHosts makes a candidate of every endpoint. With user (the user's
// ~/.ssh/config), each name gets the settings ssh would use for it, such as
// the User and ProxyJump of a "Host *.corp" block: imported under a folder,
// the name no longer matches those patterns. A port in the entry wins over
// the config's, as ssh -p would.
func FromKnownHosts(k *KnownHosts, user *Config, home string) []Candidate {
	var out []Candidate
	for _, e := range k.Endpoints {
		var r resolved
		if user != nil {
			r = user.resolve(e.Host, true)
		}
		name := e.Host
		from := fmt.Sprintf("%s:%d", tilde(k.Path, home), e.Line)
		if e.Port != "" {
			name = e.Host + ":" + e.Port
			r.opts = without(r.opts, "Port")
			r.deferred = without(r.deferred, "Port")
			r.opts = append(r.opts, Option{DirectiveKV: sshconfig.DirectiveKV{Key: "Port", Value: e.Port}, From: from})
		}
		cand := finish(name, e.Host, r.opts, from)
		cand.Deferred, cand.sourceSlots = r.deferred, r.slots
		cand.Trusted = true
		if r.sendEnvDoubt != "" {
			cand.Warnings = append(cand.Warnings, r.sendEnvDoubt)
		}
		if r.matchSkipped {
			cand.Warnings = append(cand.Warnings, matchWarning(user))
		}
		cfg := "none"
		if user != nil {
			cfg = user.Path
			if user.matchExec {
				cand.noProbe = "Match exec in " + tilde(user.Path, home)
			}
		}
		cand.probe = []string{"-F", cfg}
		if e.Port != "" {
			cand.probe = append(cand.probe, "-p", e.Port)
		}
		cand.probe = append(cand.probe, "--", e.Host)
		cand.afterConfig = cfg
		if cand.hasNameToken() {
			cand.noProbe = "%n in a setting"
		}
		out = append(out, cand)
	}
	checkWithSSH(out)
	return out
}

// hasNameToken reports %n (the name typed) in a setting: ssh -G shows it
// as written, but it expands to another name once imported.
func (c Candidate) hasNameToken() bool {
	for _, o := range append(append([]Option{}, c.Options...), c.Deferred...) {
		if strings.Contains(strings.ReplaceAll(o.Value, "%%", ""), "%n") {
			return true
		}
	}
	return false
}

func without(opts []Option, key string) []Option {
	var out []Option
	for _, o := range opts {
		if !strings.EqualFold(o.Key, key) {
			out = append(out, o)
		}
	}
	return out
}

// finish puts HostName, User, Port and IgnoreUnknown first and makes
// HostName concrete: redial gives ssh the full redial name, so the old name
// no longer reaches the host by itself, and %h in HostName would expand to
// the redial name. IgnoreUnknown has to come before the options it covers,
// as ssh reads -o options in order. IdentityFile2 is written as
// IdentityFile, the name redial's form knows.
func finish(name, host string, opts []Option, from string) Candidate {
	c := Candidate{Name: name, From: from}
	if !has(opts, "HostName") {
		c.Options = append(c.Options, Option{DirectiveKV: sshconfig.DirectiveKV{Key: "HostName", Value: sshconfig.Quote(escapePercent(host))}, From: from})
	}
	first := []string{"hostname", "user", "port", "ignoreunknown"}
	for _, key := range first {
		for _, o := range opts {
			if strings.ToLower(o.Key) == key {
				if key == "hostname" {
					o.Value = expandHostName(o.Value, host)
				}
				c.Options = append(c.Options, o)
			}
		}
	}
	for _, o := range opts {
		k := strings.ToLower(o.Key)
		if k == "hostname" || k == "user" || k == "port" || k == "ignoreunknown" {
			continue
		}
		if k == "identityfile2" {
			o.Key = "IdentityFile"
		}
		c.Options = append(c.Options, o)
	}
	for _, o := range c.Options {
		if runsProgram(o.Key) {
			c.Commands = append(c.Commands, o.Key)
		}
		if strings.Contains(o.Value, "%n") {
			c.Warnings = append(c.Warnings, o.Key+" uses %n (the name typed), which becomes the redial name")
		}
	}
	return c
}

// expandHostName replaces %h, the name, in a HostName from the config.
// The result is written into the sessions file, where ssh expands tokens
// again, so the name's own % are doubled and every other token (%% too) is
// kept as written (ssh_config(5), TOKENS).
func expandHostName(v, host string) string {
	if !strings.Contains(v, "%") {
		return v
	}
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] == '%' && i+1 < len(v) {
			if v[i+1] == 'h' {
				b.WriteString(escapePercent(host))
			} else {
				b.WriteString(v[i : i+2])
			}
			i++
			continue
		}
		b.WriteByte(v[i])
	}
	return b.String()
}

// escapePercent keeps ssh from reading a % in a literal value as a token,
// as in a link-local address with its zone: fe80::1%en0.
func escapePercent(s string) string { return strings.ReplaceAll(s, "%", "%%") }

// jumpWarnings flags ProxyJump hosts that only the source file defines: ssh
// looks a jump host up in ~/.ssh/config when it connects, not in that file.
func jumpWarnings(c Candidate, src, user *Config) []string {
	var out []string
	for _, o := range c.Options {
		if !strings.EqualFold(o.Key, "ProxyJump") {
			continue
		}
		for _, hop := range strings.Split(unquote(o.Value), ",") {
			h := jumpHost(hop)
			if h == "" || strings.EqualFold(h, "none") {
				continue
			}
			switch {
			case src.HasName(h) && !user.HasName(h):
				out = append(out, fmt.Sprintf("jump host %s is defined only in %s; ssh will not find it there when connecting", h, tilde(src.Path, src.home)))
			case src.HasName(h) && user != src:
				out = append(out, fmt.Sprintf("jump host %s is defined in %s and in ~/.ssh/config; ssh will use the latter", h, tilde(src.Path, src.home)))
			}
		}
	}
	return out
}

// jumpHost returns the host part of a ProxyJump hop: [user@]host[:port].
func jumpHost(hop string) string {
	hop = strings.TrimSpace(hop)
	hop = strings.TrimPrefix(hop, "ssh://")
	if i := strings.LastIndex(hop, "@"); i >= 0 {
		hop = hop[i+1:]
	}
	if strings.HasPrefix(hop, "[") {
		if end := strings.Index(hop, "]"); end > 0 {
			return hop[1:end]
		}
	}
	if strings.Count(hop, ":") == 1 {
		hop = hop[:strings.Index(hop, ":")]
	}
	return hop
}

func has(opts []Option, key string) bool {
	for _, o := range opts {
		if strings.EqualFold(o.Key, key) {
			return true
		}
	}
	return false
}

func unquote(v string) string {
	if a, _, ok := sshconfig.Args(v); ok && len(a) > 0 {
		return strings.Join(a, " ")
	}
	return v
}

// hasControl reports a control character other than tab: terminal escape
// sequences have no place in a host name or setting.
func hasControl(s string) bool {
	for _, r := range s {
		if r != '\t' && unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func controlValue(opts []Option) bool {
	for _, o := range opts {
		if hasControl(o.Key) || hasControl(o.Value) {
			return true
		}
	}
	return false
}

// Printable shows control characters of s as Go escapes (\x1b), so text
// from a file cannot drive the terminal it is shown on.
func Printable(s string) string {
	if !hasControl(s) && !strings.ContainsRune(s, '\t') {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// PrintableLines is Printable for text with line breaks, which it keeps.
func PrintableLines(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = Printable(l)
	}
	return strings.Join(lines, "\n")
}

func lowerAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ToLower(s)
	}
	return out
}

// Slot is the setting an ssh keyword sets: aliases, and ProxyJump with
// ProxyCommand, share one.
func Slot(key string) string { return slot(key) }

func hasSlot(opts []Option, key string) bool {
	for _, o := range opts {
		if slot(o.Key) == slot(key) {
			return true
		}
	}
	return false
}
