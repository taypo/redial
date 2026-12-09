package importer

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"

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
		cand.Deferred, cand.Conflict = r.deferred, r.conflict
		cand.Trusted = trusted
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
		out = append(out, cand)
	}
	checkWithSSH(out)
	return out
}

var hopRE = regexp.MustCompile(`^(ssh://)?([A-Za-z0-9._-]+@)?(\[[0-9A-Fa-f:.]+(%[A-Za-z0-9._-]+)?\]|[A-Za-z0-9._-]+)(:[0-9]{1,5})?$`)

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
	c.Deferred, c.Conflict = r.deferred, r.conflict
	c.Trusted = true
	if r.matchSkipped {
		c.Warnings = append(c.Warnings, matchWarning(user))
	}
	return c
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
		cand.Deferred, cand.Conflict = r.deferred, r.conflict
		cand.Trusted = true
		if r.matchSkipped {
			cand.Warnings = append(cand.Warnings, matchWarning(user))
		}
		out = append(out, cand)
	}
	checkWithSSH(out)
	return out
}

// checkWithSSH has the ssh on this machine read each host's block as it
// would be written, on its own: an option it does not know or a value it
// refuses would stop ssh for every host once the sessions file is
// included in ~/.ssh/config. Options the source tells ssh to ignore, and
// this ssh does not know, are left out instead.
func checkWithSSH(cands []Candidate) {
	for i := range cands {
		c := &cands[i]
		ignore := c.Get("IgnoreUnknown")
		if ignore == "" {
			ignore = get(c.Deferred, "IgnoreUnknown")
		}
		if ignore == "" {
			continue
		}
		pats := lowerAll(strings.Split(ignore, ","))
		var kept []Option
		for _, o := range c.Options {
			k := strings.ToLower(o.Key)
			if !knownKeys[k] && sshconfig.MatchList(pats, k) && !sshKnows(k) {
				c.Warnings = append(c.Warnings, o.Key+" left out: this ssh does not know it, and the source ignores it")
				continue
			}
			kept = append(kept, o)
		}
		c.Options = kept
	}
	blocks := make([][]sshconfig.DirectiveKV, len(cands))
	for i, c := range cands {
		blocks[i] = c.Directives()
	}
	for i, err := range sshValidate(blocks) {
		if err != "" && cands[i].Conflict == "" {
			cands[i].Conflict = "ssh refuses it: " + err
		}
	}
}

// sshValidate returns, for each block, what the ssh on this machine says
// against it, or "". All blocks are read at once first; only when that
// fails is each one read alone. Without ssh, nothing is checked.
var sshValidate = func(blocks [][]sshconfig.DirectiveKV) []string {
	out := make([]string, len(blocks))
	if _, err := exec.LookPath("ssh"); err != nil || len(blocks) == 0 {
		return out
	}
	check := func(bs [][]sshconfig.DirectiveKV) string {
		f, err := os.CreateTemp("", "redial-import-*")
		if err != nil {
			return ""
		}
		defer os.Remove(f.Name())
		var b strings.Builder
		for i, dirs := range bs {
			fmt.Fprintf(&b, "Host redial-import-check-%d\n", i)
			for _, d := range dirs {
				fmt.Fprintf(&b, "    %s %s\n", d.Key, d.Value)
			}
		}
		_, werr := f.WriteString(b.String())
		if cerr := f.Close(); werr != nil || cerr != nil {
			return ""
		}
		msg, err := exec.Command("ssh", "-G", "-F", f.Name(), "redial-import-unrelated").CombinedOutput()
		if err == nil {
			return ""
		}
		line := strings.TrimSpace(string(msg))
		if l, _, ok := strings.Cut(line, "\n"); ok {
			line = l
		}
		if _, after, ok := strings.Cut(line, ": line "); ok {
			if _, rest, ok := strings.Cut(after, ": "); ok {
				line = rest
			}
		}
		return strings.TrimSuffix(line, ".")
	}
	if check(blocks) == "" {
		return out
	}
	for i, b := range blocks {
		out[i] = check([][]sshconfig.DirectiveKV{b})
	}
	return out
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
// as ssh reads -o options in order.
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
	// User is the user it connects as: its own User, the target folder's,
	// or the one ~/.ssh/config gives every host; "" leaves it to ssh (the
	// local login name).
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
	// Defaults are what ~/.ssh/config gives every host (see Globals), for
	// telling which addresses redial already reaches.
	Defaults []Option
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

// Plan decides, for each candidate, whether it is added and under which
// name, or why not. Nothing is changed.
func Plan(s *session.Sessions, cands []Candidate, o Options) []Item {
	into := strings.Trim(strings.TrimSpace(o.Into), "/")
	endpoints := existingEndpoints(s, o.Defaults)
	pl := &planner{s: s, hosts: map[string]bool{}, folders: map[string]bool{}}
	var out []Item
	for _, c := range cands {
		if !selected(c.Name, o.Hosts) {
			continue
		}
		it := Item{Candidate: c, Path: c.Name, Action: Add}
		if into != "" {
			it.Path = into + "/" + c.Name
		}
		// A folder default would overrule what Host * decides for the
		// host: write that value on the host itself.
		inherited := inheritedAt(s, it.Path)
		it.Options = append([]Option(nil), c.Options...)
		for _, d := range c.Deferred {
			if hasSlot(inherited, d.Key) {
				it.Options = append(it.Options, d)
			}
		}
		effective := func(key string) string {
			if v := it.Get(key); v != "" {
				return v
			}
			if v := get(inherited, key); v != "" {
				return v
			}
			if v := get(c.Deferred, key); v != "" {
				return v
			}
			return get(o.Defaults, key)
		}
		it.User = effective("User")
		switch {
		case hasControl(it.Path) || controlValue(it.Options):
			it.Action, it.Reason = Invalid, "holds a control character"
		case c.Conflict != "":
			it.Action, it.Reason = Invalid, c.Conflict
		case session.ValidateName(it.Path) != nil:
			it.Action, it.Reason = Invalid, "redial cannot use this name: "+session.ValidateName(it.Path).Error()
		case session.CheckDirectives(it.Directives()) != nil:
			it.Action, it.Reason = Invalid, session.CheckDirectives(it.Directives()).Error()
		case unknownKey(it.Options, effective("IgnoreUnknown")) != "":
			it.Action, it.Reason = Invalid, unknownKey(it.Options, effective("IgnoreUnknown"))+" is not an option this ssh knows"
		}
		if it.Action == Add {
			if why := pl.problem(it.Path); why != "" {
				n := s.Find(it.Path)
				switch {
				case n != nil && !n.IsFolder() && !n.ReadOnly && sameDirectives(n.Block.Directives(), it.Directives()):
					it.Action, it.Reason, it.Existing = Present, "already in redial", it.Path
				case o.Rename && pl.free(it.Path) != "":
					it.Path = pl.free(it.Path)
				default:
					it.Action, it.Existing = NameTaken, it.Path
					it.Reason = why + "; use --rename or another --into"
				}
			}
		}
		if it.Action == Add && !o.IncludeDuplicates {
			if p := endpoints.find(it.Get("HostName"), effective("Port"), it.User); p != "" {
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
			endpoints.add(it.Get("HostName"), effective("Port"), it.User, it.Path)
		}
		out = append(out, it)
	}
	return out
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

// Globals are the values the config gives every host (Host *, Match all,
// lines above the first Host), first value of each setting.
func (c *Config) Globals() []Option {
	if c == nil {
		return nil
	}
	var out []Option
	seen := map[string]bool{}
	for _, e := range c.entries {
		if e.inMatch || !e.global() {
			continue
		}
		k := slot(e.key)
		if !multiValued[k] {
			if seen[k] {
				continue
			}
			seen[k] = true
		}
		out = append(out, Option{DirectiveKV: sshconfig.DirectiveKV{Key: e.key, Value: e.value}, From: e.from})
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

// knownKeys are ssh_config keywords (lowercase) of current OpenSSH. Others
// are checked with the ssh on this machine.
var knownKeys = map[string]bool{}

func init() {
	for _, k := range strings.Fields(`addkeystoagent addressfamily batchmode bindaddress bindinterface
		canonicaldomains canonicalizefallbacklocal canonicalizehostname canonicalizemaxdots
		canonicalizepermittedcnames casignaturealgorithms certificatefile channeltimeout checkhostip
		ciphers clearallforwardings compression connectionattempts connecttimeout controlmaster
		controlpath controlpersist dynamicforward enableescapecommandline enablesshkeysign escapechar
		exitonforwardfailure fingerprinthash forkafterauthentication forwardagent forwardx11
		forwardx11timeout forwardx11trusted gatewayports globalknownhostsfile gssapiauthentication
		gssapidelegatecredentials hashknownhosts hostbasedacceptedalgorithms hostbasedauthentication
		hostkeyalgorithms hostkeyalias hostname identitiesonly identityagent identityfile ignoreunknown
		ipqos kbdinteractiveauthentication kbdinteractivedevices kexalgorithms knownhostscommand
		localcommand localforward loglevel logverbose macs nohostauthenticationforlocalhost
		numberofpasswordprompts obscurekeystroketiming passwordauthentication permitlocalcommand
		permitremoteopen pkcs11provider port preferredauthentications proxycommand proxyjump
		proxyusefdpass pubkeyacceptedalgorithms pubkeyauthentication rekeylimit remotecommand
		remoteforward requesttty requiredrsasize revokedhostkeys securitykeyprovider sendenv
		serveralivecountmax serveraliveinterval sessiontype setenv stdinnull streamlocalbindmask
		streamlocalbindunlink stricthostkeychecking syslogfacility tag tcpkeepalive tunnel tunneldevice
		updatehostkeys user userknownhostsfile verifyhostkeydns visualhostkey warnweakcrypto
		xauthlocation`) {
		knownKeys[k] = true
	}
}

// sshKnows asks the ssh on this machine whether it knows key. Without ssh,
// every key counts as known.
var sshKnows = func() func(key string) bool {
	var mu sync.Mutex
	cache := map[string]bool{}
	return func(key string) bool {
		mu.Lock()
		defer mu.Unlock()
		if v, ok := cache[key]; ok {
			return v
		}
		out, err := exec.Command("ssh", "-G", "-F", "none", "-o", key+"=x", "redial-import-check").CombinedOutput()
		known := err == nil || !strings.Contains(strings.ToLower(string(out)), "bad configuration option")
		cache[key] = known
		return known
	}
}()

// unknownKey returns the first option ssh would refuse as unknown, when
// IgnoreUnknown does not cover it: written on a redial host it would stop
// ssh, and break ~/.ssh/config for every host when the sessions file is
// included there.
func unknownKey(opts []Option, ignore string) string {
	pats := lowerAll(strings.Split(ignore, ","))
	for _, o := range opts {
		k := strings.ToLower(o.Key)
		if knownKeys[k] || (ignore != "" && sshconfig.MatchList(pats, k)) || sshKnows(k) {
			continue
		}
		return o.Key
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

func (e endpointSet) add(host, port, user, path string) {
	k := addressKey(unquote(host), port)
	e[k] = append(e[k], endpoint{user: user, path: path})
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

func existingEndpoints(s *session.Sessions, defaults []Option) endpointSet {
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
			// What ~/.ssh/config gives every host fills in the rest.
			if port == "" {
				port = get(defaults, "Port")
			}
			if user == "" {
				user = get(defaults, "User")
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
