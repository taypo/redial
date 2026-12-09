// Package connect builds the commands redial runs: ssh, ssh-copy-id and the
// browse command.
package connect

import (
	"encoding/base64"
	"fmt"
	"os"
	"strings"

	"github.com/taypo/redial/internal/sshconfig"
)

// Target is a host to run a command against.
//
// For a host from the sessions file, Options holds every directive of its
// block and the command gets them as -o Key=Value, so the block applies
// without the file being included in ~/.ssh/config, and the user's own config
// (Host *, agent, ControlMaster) still applies underneath. For a host from
// ~/.ssh/config, Options is empty and ssh resolves the alias itself.
type Target struct {
	Name    string
	Options []sshconfig.DirectiveKV
}

// FromBlock makes a target from a sessions file block.
func FromBlock(name string, b *sshconfig.Block) Target {
	return Target{Name: name, Options: b.Directives()}
}

// Alias makes a target from a ~/.ssh/config host.
func Alias(name string) Target { return Target{Name: name} }

// Command is a program with its arguments, and text to give it on stdin.
type Command struct {
	Args  []string
	Stdin string
}

// String renders the command for display, quoting arguments where needed.
func (c Command) String() string {
	q := make([]string, len(c.Args))
	for i, a := range c.Args {
		q[i] = shellQuote(a)
	}
	return strings.Join(q, " ")
}

// optionArgs returns -o Key=Value for every option, in order.
func (t Target) optionArgs() []string {
	var out []string
	for _, o := range t.Options {
		out = append(out, "-o", o.Key+"="+o.Value)
	}
	return out
}

func (t Target) get(key string) string {
	for _, o := range t.Options {
		if strings.EqualFold(o.Key, key) {
			return o.Value
		}
	}
	return ""
}

// destination is what ssh gets as the host argument: the name, so the
// user's own Host patterns match it. A name ssh would read as user@host or
// host:port (allowed by redial 0.x) is replaced by HostName.
func (t Target) destination() string {
	if strings.ContainsAny(t.Name, "@:") || strings.HasPrefix(t.Name, "-") {
		// The -o value may be quoted; the positional destination may not.
		if args, _, ok := sshconfig.Args(t.get("HostName")); ok && len(args) == 1 {
			return args[0]
		}
	}
	return t.Name
}

// sessionOnly are options that shape an interactive session. Copying a key
// or browsing files runs a command or subsystem of its own, which these
// would break (RemoteCommand, RequestTTY) or burden (forwards that may
// already be bound by an open session).
var sessionOnly = map[string]bool{
	"remotecommand": true, "requesttty": true, "sessiontype": true,
	"localforward": true, "remoteforward": true, "dynamicforward": true,
	"forwardx11": true, "forwardx11trusted": true, "forwardagent": true,
	"localcommand": true, "permitlocalcommand": true,
	"forkafterauthentication": true, "stdinnull": true, "tunnel": true, "tunneldevice": true,
	"clearallforwardings": true, "exitonforwardfailure": true,
}

// forTool returns the target without session-only options, keeping
// authentication and routing (User, IdentityFile, ProxyJump...).
func (t Target) forTool() Target {
	out := Target{Name: t.Name}
	for _, o := range t.Options {
		if !sessionOnly[strings.ToLower(o.Key)] {
			out.Options = append(out.Options, o)
		}
	}
	return out
}

// neutral are options a tool command always gets, before anything from the
// user's ssh config: ssh takes the first value it sees, so a RemoteCommand,
// a forward or a TTY request set in ~/.ssh/config cannot break copying a key
// or browsing files.
var neutral = []sshconfig.DirectiveKV{
	{Key: "RemoteCommand", Value: "none"},
	{Key: "RequestTTY", Value: "no"},
	{Key: "ClearAllForwardings", Value: "yes"},
	{Key: "ForwardAgent", Value: "no"},
	{Key: "ForwardX11", Value: "no"},
	{Key: "PermitLocalCommand", Value: "no"},
}

// copyNeutral are what a key copy also needs: a session that runs the
// install command and reads the key from stdin.
var copyNeutral = []sshconfig.DirectiveKV{
	{Key: "SessionType", Value: "default"},
	{Key: "StdinNull", Value: "no"},
	{Key: "ForkAfterAuthentication", Value: "no"},
}

// toolArgs are the -o options for a tool command: the neutral ones first,
// so they win over anything (ssh takes the first value), then the target's
// own without session-only ones.
func (t Target) toolArgs(extra ...sshconfig.DirectiveKV) []string {
	var out []string
	for _, o := range append(append([]sshconfig.DirectiveKV(nil), neutral...), extra...) {
		out = append(out, "-o", o.Key+"="+o.Value)
	}
	return append(out, t.forTool().optionArgs()...)
}

// plainKeys can be expressed by a tool that only takes user, host and port,
// or do not matter to it.
var plainKeys = map[string]bool{
	"hostname": true, "user": true, "port": true,
	"serveraliveinterval": true, "serveralivecountmax": true, "connecttimeout": true,
	"compression": true, "loglevel": true,
}

// PlainRoute reports whether user, host and port are all it takes to reach
// the host, so a tool like mc, which cannot take ssh options, gets there.
func (t Target) PlainRoute() bool {
	for _, o := range t.forTool().Options {
		if !plainKeys[strings.ToLower(o.Key)] {
			return false
		}
	}
	return true
}

// SSH returns the command that opens a session.
func (t Target) SSH() Command {
	args := append([]string{"ssh"}, t.optionArgs()...)
	return Command{Args: append(args, "--", t.destination())}
}

// CopyID returns the command that installs the public key pubKeyPath on the
// host. ssh-copy-id is used when it is installed and the inputs are safe for
// it: it builds a shell string from the key path and drops "--" before the
// destination. Otherwise the key is piped to ssh.
func (t Target) CopyID(pubKeyPath string, haveSSHCopyID bool) (Command, error) {
	k, err := ReadPublicKey(pubKeyPath)
	if err != nil {
		return Command{}, err
	}
	dest := t.destination()
	if haveSSHCopyID && !strings.ContainsAny(pubKeyPath, "\"'`$\\\n") && !strings.HasPrefix(dest, "-") {
		args := append([]string{"ssh-copy-id", "-i", pubKeyPath}, t.toolArgs(copyNeutral...)...)
		return Command{Args: append(args, "--", dest)}, nil
	}
	args := append([]string{"ssh"}, t.toolArgs(copyNeutral...)...)
	return Command{Args: append(args, "--", dest, "sh -c "+shellQuote(installKeyScript)), Stdin: k + "\n"}, nil
}

// ReadPublicKey reads an OpenSSH public key file and checks that it holds
// exactly one public key, so a private key or any other file behind a .pub
// name is never sent to a host.
func ReadPublicKey(path string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() || fi.Size() > 64<<10 {
		return "", fmt.Errorf("%s is not a public key file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	k := strings.TrimSpace(string(data))
	fields := strings.Fields(k)
	if strings.Contains(k, "\n") || len(fields) < 2 || !wireKey(fields[0], fields[1]) {
		return "", fmt.Errorf("%s is not an OpenSSH public key", path)
	}
	return k, nil
}

// wireKey reports whether blob is the base64 of an SSH public key of type
// typ: it starts with the type name as an SSH string, and holds key data
// after it. Any type OpenSSH can name passes, including ones newer than
// redial; a private key or random text does not.
func wireKey(typ, blob string) bool {
	if typ == "" || strings.Trim(typ, "abcdefghijklmnopqrstuvwxyz0123456789-.@") != "" {
		return false
	}
	b, err := base64.StdEncoding.DecodeString(blob)
	if err != nil || len(b) < 4 {
		return false
	}
	n := int(b[0])<<24 | int(b[1])<<16 | int(b[2])<<8 | int(b[3])
	if n != len(typ) || len(b) < 4+n || string(b[4:4+n]) != typ {
		return false
	}
	// Then at least one more SSH string (the key material).
	rest := b[4+n:]
	if len(rest) < 4 {
		return false
	}
	m := int(rest[0])<<24 | int(rest[1])<<16 | int(rest[2])<<8 | int(rest[3])
	return m > 0 && len(rest) >= 4+m
}

// installKeyScript appends the key read from stdin to authorized_keys unless
// it is there. It runs under sh whatever the remote login shell is, and
// starts the key on a new line when the file does not end with one.
const installKeyScript = `umask 077; mkdir -p ~/.ssh && touch ~/.ssh/authorized_keys && read -r key && ` +
	`{ grep -qxF "$key" ~/.ssh/authorized_keys || { ` +
	`if [ -s ~/.ssh/authorized_keys ] && [ "$(tail -c 1 ~/.ssh/authorized_keys)" != "" ]; then echo >> ~/.ssh/authorized_keys; fi; ` +
	`printf '%s\n' "$key" >> ~/.ssh/authorized_keys; }; }`

// DefaultMCTemplate is the browse command used when mc is installed.
const DefaultMCTemplate = "mc . sh://{user@}{host}{:port}"

// Browse returns the browse command. template is split on spaces and each
// part gets these placeholders replaced:
//
//	{name}   the redial name, e.g. work/azure/ci-1
//	{host}   HostName, or the name when there is none
//	{user}   User;  {user@} is "User@" or nothing
//	{port}   Port;  {:port} is ":Port" or nothing
//
// An empty template means sftp with the host's options.
func (t Target) Browse(template string) Command {
	if strings.TrimSpace(template) == "" {
		args := append([]string{"sftp"}, t.toolArgs()...)
		return Command{Args: append(args, "--", t.destination())}
	}
	host := t.get("HostName")
	if host == "" {
		host = t.Name
	}
	user, port := t.get("User"), t.get("Port")
	r := strings.NewReplacer(
		"{name}", t.Name,
		"{host}", host,
		"{user@}", prefixIf(user, "", "@"),
		"{user}", user,
		"{:port}", prefixIf(port, ":", ""),
		"{port}", port,
	)
	fields := strings.Fields(template)
	args := []string{fields[0]} // the program itself is never a placeholder
	for _, part := range fields[1:] {
		args = append(args, r.Replace(part))
	}
	return Command{Args: args}
}

func prefixIf(v, pre, post string) string {
	if v == "" {
		return ""
	}
	return pre + v + post
}

func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("-_./:=@%+,~", r)
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Portable returns an ssh command that reaches the host on its own, without
// redial or its sessions file: ssh's short flags where they exist (-p -J -i
// -A -X -t -L -R -D), -o for the rest, then "--" and user@HostName. Options
// keep their order, because ssh takes the first value of each and some
// interact (ProxyJump and ProxyCommand); RemoteCommand stays an option, so
// TTY and remote command behave exactly as in the session. Meant for copying
// and pasting.
func (t Target) Portable() Command {
	var host, user string
	var hostOpt, userOpt []string // the same as -o, for a destination with %-tokens
	seen := map[string]bool{}
	words := func(v string) []string {
		if a, _, ok := sshconfig.Args(v); ok {
			return a
		}
		return []string{v}
	}
	// ssh refuses -J next to a ProxyCommand, while the two -o forms combine
	// (the first one wins), so -J is used only without ProxyCommand.
	shortJump := t.get("ProxyCommand") == ""
	args := []string{"ssh"}
	tokenDest := false
	agents := 0
	for _, o := range t.Options {
		if strings.EqualFold(o.Key, "ForwardAgent") {
			agents++
		}
	}
	for _, o := range t.Options {
		k := strings.ToLower(o.Key)
		w := words(o.Value)
		first := strings.Join(w, " ")
		if k == "forwardagent" {
			// A lone yes or no is -A or -a. Otherwise (a socket path, or
			// several values, which ssh keeps apart) every value is passed
			// as written and ssh decides, as in the session.
			switch v := strings.ToLower(first); {
			case agents == 1 && v == "yes":
				args = append(args, "-A")
			case agents == 1 && v == "no":
				args = append(args, "-a")
			default:
				args = append(args, "-o", o.Key+"="+o.Value)
			}
			continue
		}
		if !multiValuedKeys[k] {
			if seen[k] {
				continue // ssh keeps the first value
			}
			seen[k] = true
		}
		switch {
		case (k == "hostname" || k == "user") && strings.Contains(first, "%"):
			// %h and friends expand against the destination; keep the
			// option and the same destination the session uses.
			args = append(args, "-o", o.Key+"="+o.Value)
			tokenDest = true
			continue
		case k == "identityfile" && strings.EqualFold(first, "none"):
			args = append(args, "-o", o.Key+"="+o.Value)
			continue
		}
		switch k {
		case "hostname":
			host = first
			hostOpt = []string{"-o", o.Key + "=" + o.Value}
		case "user":
			user = first
			userOpt = []string{"-o", o.Key + "=" + o.Value}
		case "port":
			args = append(args, "-p", first)
		case "proxyjump":
			if shortJump {
				args = append(args, "-J", first)
			} else {
				args = append(args, "-o", o.Key+"="+o.Value)
			}
		case "identityfile":
			args = append(args, "-i", first)
		case "localforward":
			args = append(args, "-L", strings.Join(w, ":"))
		case "remoteforward":
			args = append(args, "-R", strings.Join(w, ":"))
		case "dynamicforward":
			args = append(args, "-D", first)
		case "forwardx11", "requesttty":
			short := map[string]string{
				"forwardx11=yes": "-X", "forwardx11=no": "-x",
				"requesttty=yes": "-t", "requesttty=force": "-tt", "requesttty=no": "-T",
			}[k+"="+strings.ToLower(first)]
			if short != "" {
				args = append(args, short)
			} else {
				args = append(args, "-o", o.Key+"="+o.Value)
			}
		default:
			args = append(args, "-o", o.Key+"="+o.Value)
		}
	}
	if tokenDest {
		// The alias stays the destination for the tokens, so a plain
		// HostName or User goes in as an option.
		args = append(append(args, hostOpt...), userOpt...)
		return Command{Args: append(args, "--", t.destination())}
	}
	if host == "" {
		host = t.Name
	}
	if user != "" {
		host = user + "@" + host
	}
	return Command{Args: append(args, "--", host)}
}

// multiValuedKeys add up instead of the first value winning.
var multiValuedKeys = map[string]bool{
	"localforward": true, "remoteforward": true, "dynamicforward": true,
	"identityfile": true, "certificatefile": true, "sendenv": true, "setenv": true,
}
