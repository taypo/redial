package importer

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/taypo/redial/internal/session"
	"github.com/taypo/redial/internal/sshconfig"
)

// Candidate is a host that can be imported: a name and the settings that
// keep it connecting the way it did.
type Candidate struct {
	Name     string
	From     string // where the name was found, file:line
	Options  []Option
	Warnings []string
	// Commands are the keys that run a command (ProxyCommand...).
	Commands []string
	// Trusted is set for hosts from the user's own ~/.ssh/config, whose
	// commands already run when they connect.
	Trusted bool
	// JumpUnresolved is set when a ProxyJump host will not be found when
	// connecting; the TUI leaves such a host unticked.
	JumpUnresolved bool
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
func (c Candidate) Get(key string) string {
	for _, o := range c.Options {
		if strings.EqualFold(o.Key, key) {
			return unquote(o.Value)
		}
	}
	return ""
}

// FromConfig makes a candidate of every concrete name in c. trusted marks
// the user's own ~/.ssh/config: ssh keeps reading it, so what it applies to
// every host is left to it. user is that config (nil when there is none),
// for checking that a jump host can still be found.
func FromConfig(c *Config, trusted bool, user *Config) []Candidate {
	var out []Candidate
	for _, n := range c.Names() {
		opts, matchSkipped := c.resolve(n.Name, trusted)
		cand := finish(n.Name, n.Name, opts, n.From)
		cand.Trusted = trusted
		if matchSkipped {
			cand.Warnings = append(cand.Warnings, "Match blocks in "+tilde(c.Path, c.home)+" were not evaluated and may change its settings")
		}
		if !trusted {
			w := jumpWarnings(cand, c, user)
			cand.Warnings = append(cand.Warnings, w...)
			cand.JumpUnresolved = len(w) > 0
		}
		out = append(out, cand)
	}
	return out
}

// FromKnownHosts makes a candidate of every endpoint. With user (the user's
// ~/.ssh/config), each name gets the settings ssh would use for it, such as
// the User and ProxyJump of a "Host *.corp" block: imported under a folder,
// the name no longer matches those patterns.
func FromKnownHosts(k *KnownHosts, user *Config, home string) []Candidate {
	var out []Candidate
	for _, e := range k.Endpoints {
		var opts []Option
		matchSkipped := false
		if user != nil {
			opts, matchSkipped = user.resolve(e.Host, true)
		}
		name := e.Host
		if e.Port != "" {
			name = e.Host + ":" + e.Port
		}
		from := fmt.Sprintf("%s:%d", tilde(k.Path, home), e.Line)
		if e.Port != "" && !has(opts, "Port") {
			opts = append(opts, Option{DirectiveKV: sshconfig.DirectiveKV{Key: "Port", Value: e.Port}, From: from})
		}
		cand := finish(name, e.Host, opts, from)
		cand.Trusted = true
		if matchSkipped {
			cand.Warnings = append(cand.Warnings, "Match blocks in "+tilde(user.Path, home)+" were not evaluated and may change its settings")
		}
		out = append(out, cand)
	}
	return out
}

// finish puts HostName, User and Port first and makes HostName concrete:
// redial gives ssh the full redial name, so the old name no longer reaches
// the host by itself, and %h in HostName would expand to the redial name.
func finish(name, host string, opts []Option, from string) Candidate {
	c := Candidate{Name: name, From: from}
	var hostName *Option
	for i := range opts {
		if strings.EqualFold(opts[i].Key, "HostName") {
			hostName = &opts[i]
			break
		}
	}
	first := []Option{}
	if hostName == nil {
		first = append(first, Option{DirectiveKV: sshconfig.DirectiveKV{Key: "HostName", Value: sshconfig.Quote(escapePercent(host))}, From: from})
	} else {
		h := *hostName
		h.Value = expandHostName(h.Value, host)
		first = append(first, h)
	}
	for _, key := range []string{"User", "Port"} {
		for _, o := range opts {
			if strings.EqualFold(o.Key, key) {
				first = append(first, o)
			}
		}
	}
	c.Options = first
	for _, o := range opts {
		k := strings.ToLower(o.Key)
		if k == "hostname" || k == "user" || k == "port" {
			continue
		}
		c.Options = append(c.Options, o)
	}
	for _, o := range c.Options {
		if commandKeys[strings.ToLower(o.Key)] {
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
			if src.HasName(h) && !user.HasName(h) {
				out = append(out, fmt.Sprintf("jump host %s is defined only in %s; ssh will not find it there when connecting", h, tilde(src.Path, src.home)))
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

// Action is what an import does with a candidate.
type Action string

// Actions, with the JSON names they are reported under.
const (
	Add       Action = "add"
	Present   Action = "present"    // already in redial with the same settings
	NameTaken Action = "name-taken" // the target name holds something else
	Duplicate Action = "duplicate"  // a redial host already reaches the address
	Commands  Action = "commands"   // runs a command and needs --allow-commands
	Invalid   Action = "invalid"    // redial cannot hold the name or a setting
)

// Item is a candidate and what the import does with it.
type Item struct {
	Candidate
	Path     string // the redial name it gets
	Action   Action
	Reason   string
	Existing string // the redial host it collides with
	// User is the user it connects as: its own User or the target folder's;
	// "" leaves it to ssh (the local login name).
	User string
}

// Address shows where the item connects: user@host:port via jump.
func (it Item) Address() string {
	s := it.Get("HostName")
	if it.User != "" {
		s = it.User + "@" + s
	}
	if p := it.Get("Port"); p != "" && p != "22" {
		s += ":" + p
	}
	if j := it.Get("ProxyJump"); j != "" && !strings.EqualFold(j, "none") {
		s += " via " + j
	}
	return s
}

// Skipped reports whether the item was left out for a reason other than
// being there already.
func (it Item) Skipped() bool { return it.Action != Add && it.Action != Present }

// Options say how a batch is imported.
type Options struct {
	Into              string   // target folder; "" is the top level
	Hosts             []string // only names matching one of these patterns; none means all
	Rename            bool     // give a taken name a free one (name-2...)
	IncludeDuplicates bool     // import hosts whose address redial already has
	AllowCommands     bool     // import hosts from other files that run commands
}

// Plan decides, for each candidate, whether it is added and under which
// name, or why not. Nothing is changed.
func Plan(s *session.Sessions, cands []Candidate, o Options) []Item {
	into := strings.Trim(strings.TrimSpace(o.Into), "/")
	endpoints := existingEndpoints(s)
	used := map[string]bool{}
	var out []Item
	for _, c := range cands {
		if !selected(c.Name, o.Hosts) {
			continue
		}
		it := Item{Candidate: c, Path: c.Name, Action: Add}
		if into != "" {
			it.Path = into + "/" + c.Name
		}
		it.User = c.Get("User")
		if it.User == "" {
			it.User = folderUser(s, it.Path)
		}
		switch {
		case session.ValidateName(it.Path) != nil:
			it.Action, it.Reason = Invalid, "redial cannot use this name: "+session.ValidateName(it.Path).Error()
		case session.CheckDirectives(c.Directives()) != nil:
			it.Action, it.Reason = Invalid, session.CheckDirectives(c.Directives()).Error()
		}
		if it.Action == Add {
			if n := s.Find(it.Path); n != nil || used[strings.ToLower(it.Path)] {
				switch {
				case n != nil && !n.IsFolder() && !n.ReadOnly && sameDirectives(n.Block.Directives(), c.Directives()):
					it.Action, it.Reason, it.Existing = Present, "already in redial", it.Path
				case o.Rename:
					it.Path = freeName(s, it.Path, used)
				default:
					it.Action, it.Existing = NameTaken, it.Path
					it.Reason = it.Path + " already exists; use --rename or another --into"
				}
			}
		}
		if it.Action == Add && !o.IncludeDuplicates {
			if p := endpoints.find(c.Get("HostName"), c.Get("Port"), c.Get("User")); p != "" {
				it.Action, it.Existing = Duplicate, p
				it.Reason = "already in redial as " + p + " (same address)"
			}
		}
		if it.Action == Add && len(c.Commands) > 0 && !c.Trusted && !o.AllowCommands {
			it.Action = Commands
			it.Reason = "runs a command (" + strings.Join(c.Commands, ", ") + "); use --allow-commands to import it"
		}
		if it.Action == Add {
			used[strings.ToLower(it.Path)] = true
		}
		out = append(out, it)
	}
	return out
}

// Apply adds the items planned to be added, in one batch: on any error none
// stays. It does not save.
func Apply(s *session.Sessions, items []Item) (int, error) {
	n := 0
	for _, it := range items {
		if it.Action != Add {
			continue
		}
		if _, err := s.AddHost(it.Path, it.Directives()); err != nil {
			s.Rollback()
			return 0, fmt.Errorf("%s: %w", it.Path, err)
		}
		n++
	}
	return n, nil
}

func selected(name string, patterns []string) bool {
	if len(patterns) == 0 {
		return true
	}
	return sshconfig.MatchList(lowerAll(patterns), strings.ToLower(name))
}

func lowerAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ToLower(s)
	}
	return out
}

func freeName(s *session.Sessions, path string, used map[string]bool) string {
	for i := 2; ; i++ {
		p := path + "-" + strconv.Itoa(i)
		if s.Find(p) == nil && !used[strings.ToLower(p)] {
			return p
		}
	}
}

func sameDirectives(a, b []sshconfig.DirectiveKV) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(a[i].Key, b[i].Key) || a[i].Value != b[i].Value {
			return false
		}
	}
	return true
}

// folderUser is the User the nearest folder above path sets, if any.
func folderUser(s *session.Sessions, path string) string {
	for p := parent(path); p != ""; p = parent(p) {
		if b := s.FolderSettings(p); b != nil {
			if u := b.Get("User"); u != "" {
				return unquote(u)
			}
		}
	}
	return ""
}

func parent(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i]
	}
	return ""
}

// endpointSet lists redial's own hosts by address (lowercase HostName and
// port), with their users.
type endpointSet map[string][]endpoint

type endpoint struct{ user, path string }

func addressKey(host, port string) string {
	if port == "" {
		port = "22"
	}
	return strings.ToLower(strings.TrimSuffix(host, ".")) + " " + port
}

// find returns a redial host that reaches the same address: the same
// HostName and port, and the same user when both say one.
func (e endpointSet) find(host, port, user string) string {
	for _, ep := range e[addressKey(host, port)] {
		if user == "" || ep.user == "" || ep.user == user {
			return ep.path
		}
	}
	return ""
}

func existingEndpoints(s *session.Sessions) endpointSet {
	out := endpointSet{}
	var walk func(n *session.Node)
	walk = func(n *session.Node) {
		for _, ch := range n.Children {
			if ch.ReadOnly {
				continue
			}
			if ch.IsFolder() {
				walk(ch)
				continue
			}
			var host, port, user string
			for _, d := range s.Options(ch) {
				switch strings.ToLower(d.Key) {
				case "hostname":
					if host == "" {
						host = unquote(d.Value)
					}
				case "port":
					if port == "" {
						port = unquote(d.Value)
					}
				case "user":
					if user == "" {
						user = unquote(d.Value)
					}
				}
			}
			if host == "" {
				host = ch.Path()
			}
			k := addressKey(host, port)
			out[k] = append(out[k], endpoint{user: user, path: ch.Path()})
		}
	}
	if s.Root != nil {
		walk(s.Root)
	}
	return out
}

// ForName resolves one name of the user's ~/.ssh/config as FromConfig
// would: what the copy action offers for a host it shows read-only.
func ForName(user *Config, name string) Candidate {
	opts, matchSkipped := user.resolve(name, true)
	c := finish(name, name, opts, "")
	c.Trusted = true
	if matchSkipped {
		c.Warnings = append(c.Warnings, "Match blocks in "+tilde(user.Path, user.home)+" were not evaluated and may change its settings")
	}
	return c
}
