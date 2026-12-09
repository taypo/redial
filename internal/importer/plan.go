package importer

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/taypo/redial/internal/session"
	"github.com/taypo/redial/internal/sshconfig"
)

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
	// User is the user it connects as: its own User, the target folder's,
	// or the one ~/.ssh/config gives it; "" leaves it to ssh (the local
	// login name).
	User string
	// Port is the port it connects to, and Jump the ProxyJump it goes
	// through, worked out the same way.
	Port, Jump string
	// folderOnly are settings (ssh -G names) the target folder gives the
	// host where the source had none: they change on purpose.
	folderOnly []string
}

// Address shows where the item connects: user@host:port via jump.
func (it Item) Address() string {
	s := it.Get("HostName")
	if it.User != "" {
		s = it.User + "@" + s
	}
	if it.Port != "" && it.Port != "22" {
		s += ":" + it.Port
	}
	if j := it.Jump; j != "" && !strings.EqualFold(j, "none") {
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
	// UserConfig is ~/.ssh/config, which ssh reads for every redial host
	// too: what it gives a name counts when telling where hosts connect.
	UserConfig *Config
	// Claim reports whether a host planned to be added takes its name and
	// address from the ones after it; nil means every one does. The TUI
	// claims only the ticked hosts.
	Claim func(name string) bool
}

// planner keeps what a batch has claimed so far, so that the plan never
// promises what AddHost would then refuse.
type planner struct {
	s       *session.Sessions
	hosts   map[string]bool // paths planned as hosts
	folders map[string]bool // folders those paths need
}

// problem says why path cannot become a host, or "" when it can.
func (p *planner) problem(path string) string {
	if n := p.s.Find(path); n != nil || p.hosts[path] || p.folders[path] {
		return path + " already exists"
	}
	parts := strings.Split(path, "/")
	for i := 1; i < len(parts); i++ {
		dir := strings.Join(parts[:i], "/")
		if n := p.s.Find(dir); (n != nil && !n.IsFolder()) || p.hosts[dir] {
			return dir + " is a host, not a folder"
		}
	}
	return ""
}

func (p *planner) claim(path string) {
	p.hosts[path] = true
	for d := parent(path); d != ""; d = parent(d) {
		p.folders[d] = true
	}
}

// free returns the first of path-2, path-3... that can be a host, or ""
// when the trouble is a parent, which no number fixes.
func (p *planner) free(path string) string {
	for i := 2; i < 10000; i++ {
		c := path + "-" + strconv.Itoa(i)
		why := p.problem(c)
		if why == "" {
			return c
		}
		if strings.HasSuffix(why, "not a folder") {
			return ""
		}
	}
	return ""
}

// at works out the item's settings at path from the candidate's own, base:
// a value Host * decides for the host is written on it when a folder
// default would overrule it.
func (it *Item) at(s *session.Sessions, path string, cfg *Config, base Candidate) {
	it.Path = path
	inherited := inheritedAt(s, path)
	it.Options = append([]Option(nil), base.Options...)
	for _, d := range it.Deferred {
		if hasSlot(inherited, d.Key) && !hasSlot(it.Options, d.Key) {
			it.Options = append(it.Options, d)
		}
	}
	it.folderOnly = nil
	for _, d := range inherited {
		if !hasSlot(it.Options, d.Key) && !hasSlot(it.Deferred, d.Key) && !it.sourceSlots[slot(d.Key)] {
			k := strings.ToLower(d.Key)
			if slot(k) == "proxy" {
				it.folderOnly = append(it.folderOnly, "proxyjump", "proxycommand")
			} else {
				it.folderOnly = append(it.folderOnly, slot(k))
			}
		}
	}
	var fromConfig []Option
	if cfg != nil {
		fromConfig = cfg.resolve(path, false).opts
	}
	effective := func(key string) string {
		for _, list := range [][]Option{it.Options, inherited, fromConfig, it.Deferred} {
			if v := get(list, key); v != "" {
				return v
			}
		}
		return ""
	}
	it.User, it.Port, it.Jump = effective("User"), normalPort(effective("Port")), effective("ProxyJump")
	it.Warnings = base.Warnings
	if slices.Contains(it.folderOnly, "identityfile") || slices.Contains(it.folderOnly, "certificatefile") {
		it.Warnings = append(slices.Clip(base.Warnings), "the folder's IdentityFile takes the place of the keys ssh tries by default")
	}
}

// normalPort writes a port as ssh reads it: a number without leading
// zeros, or the service name ssh resolves (ssh is 22).
func normalPort(p string) string {
	if strings.EqualFold(p, "ssh") {
		return "22"
	}
	if n, err := strconv.Atoi(p); err == nil {
		return strconv.Itoa(n)
	}
	return p
}

// Plan decides, for each candidate, whether it is added and under which
// name, or why not. Nothing is changed.
func Plan(s *session.Sessions, cands []Candidate, o Options) []Item {
	into := strings.Trim(strings.TrimSpace(o.Into), "/")
	endpoints := existingEndpoints(s, o.UserConfig)
	pl := &planner{s: s, hosts: map[string]bool{}, folders: map[string]bool{}}
	var out []Item
	for _, c := range cands {
		if !selected(c.Name, o.Hosts) {
			continue
		}
		it := Item{Candidate: c, Action: Add}
		path := c.Name
		if into != "" {
			path = into + "/" + c.Name
		}
		it.at(s, path, o.UserConfig, c)
		switch {
		case hasControl(it.Path) || controlValue(it.Options):
			it.Action, it.Reason = Invalid, "holds a control character"
		case c.Conflict != "":
			it.Action, it.Reason = Invalid, c.Conflict
		case session.ValidateName(it.Path) != nil:
			it.Action, it.Reason = Invalid, "redial cannot use this name: "+session.ValidateName(it.Path).Error()
		case session.CheckDirectives(it.Directives()) != nil:
			it.Action, it.Reason = Invalid, session.CheckDirectives(it.Directives()).Error()
		}
		if it.Action == Add {
			if why := pl.problem(it.Path); why != "" {
				n := s.Find(it.Path)
				switch {
				case n != nil && !n.IsFolder() && !n.ReadOnly && sameDirectives(n.Block.Directives(), it.Directives()):
					it.Action, it.Reason, it.Existing = Present, "already in redial", it.Path
				case o.Rename && pl.free(it.Path) != "":
					// The new name may sit under other wildcard blocks:
					// work its settings out again.
					it.at(s, pl.free(it.Path), o.UserConfig, c)
				default:
					it.Action, it.Existing = NameTaken, it.Path
					it.Reason = why + "; use --rename or another --into"
				}
			}
		}
		if it.Action == Add && !o.IncludeDuplicates {
			if p := endpoints.find(it.Get("HostName"), it.Port, it.User); p != "" {
				it.Action, it.Existing = Duplicate, p
				it.Reason = "already in redial as " + p + " (same address)"
			}
		}
		if it.Action == Add && len(c.Commands) > 0 && !c.Trusted && !o.AllowCommands {
			it.Action = Commands
			it.Reason = "runs a program (" + strings.Join(c.Commands, ", ") + "); use --allow-commands to import it"
		}
		if it.Action == Add && (o.Claim == nil || o.Claim(c.Name)) {
			pl.claim(it.Path)
			endpoints.add(it.Get("HostName"), it.Port, it.User, it.Path)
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

// inheritedAt is what a new host at path takes from folder defaults and
// other wildcard blocks of the sessions file, as redial passes it.
func inheritedAt(s *session.Sessions, path string) []Option {
	var out []Option
	for _, d := range s.InheritedAt(path) {
		out = append(out, Option{DirectiveKV: d})
	}
	return out
}

func parent(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i]
	}
	return ""
}

// endpointSet lists redial's own hosts by address (lowercase HostName and
// port), with the user they set ("" when none does).
type endpointSet map[string][]endpoint

type endpoint struct{ user, path string }

func addressKey(host, port string) string {
	if port == "" {
		port = "22"
	}
	return strings.ToLower(strings.TrimSuffix(host, ".")) + " " + port
}

func (e endpointSet) add(host, port, user, path string) {
	k := addressKey(unquote(host), port)
	e[k] = append(e[k], endpoint{user: user, path: path})
}

// find returns a redial host that reaches the same address: the same
// HostName and port, and the same user when both say one. A host without
// a user is the same address whoever logs in: two entries for one server
// are what an import should not make.
func (e endpointSet) find(host, port, user string) string {
	for _, ep := range e[addressKey(host, port)] {
		if user == "" || ep.user == "" || ep.user == user {
			return ep.path
		}
	}
	return ""
}

// existingEndpoints lists where redial's own hosts connect: their settings
// with folder defaults, then what ~/.ssh/config gives their names.
func existingEndpoints(s *session.Sessions, cfg *Config) endpointSet {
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
			var opts []Option
			for _, d := range s.Options(ch) {
				opts = append(opts, Option{DirectiveKV: d})
			}
			if cfg != nil {
				opts = append(opts, cfg.resolve(ch.Path(), false).opts...)
			}
			host := get(opts, "HostName")
			if host == "" {
				host = ch.Path()
			}
			out.add(host, normalPort(get(opts, "Port")), get(opts, "User"), ch.Path())
		}
	}
	if s.Root != nil {
		walk(s.Root)
	}
	return out
}
