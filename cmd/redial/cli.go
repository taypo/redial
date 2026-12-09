package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/sahilm/fuzzy"

	"github.com/taypo/redial/internal/connect"
	"github.com/taypo/redial/internal/gitsync"
	"github.com/taypo/redial/internal/session"
	"github.com/taypo/redial/internal/sshconfig"
	"github.com/taypo/redial/internal/state"
)

const usage = `redial: SSH connection manager

Usage:
  redial                    open the TUI
  redial <query>            connect when one host matches, else open the TUI searching for it
  redial list [--json | --names]
  redial add <name> --hostname H [--user U] [--port P] [-o Key=Value]...
  redial rm [-r] <name>     remove a host, or a folder and its hosts with -r
  redial import ssh-config|known-hosts [FILE] [--into F] [--apply]
                            preview, then import hosts (redial import --help)
  redial sync               pull and push the sessions file now
  redial sync init <url>    keep the sessions file in a (private) git repository
  redial agent install      teach coding agents (Claude Code, Codex, Cursor...) to use redial
  redial completion bash|zsh|fish
  redial version

Hosts live in ~/.config/redial/sessions, in ssh_config format.
`

// app holds what the commands work on, so tests can point it at temp files.
type app struct {
	s         *session.Sessions
	statePath string
	sync      *gitsync.Repo // nil when sync is not set up
	// legacyState is redial 0.x's state file, migrated on first use.
	legacyState string
	home        string // for the default import files
	out, err    io.Writer
}

// hostInfo is a host as list --json prints it.
type hostInfo struct {
	Name     string            `json:"name"`
	HostName string            `json:"hostname,omitempty"`
	User     string            `json:"user,omitempty"`
	Port     string            `json:"port,omitempty"`
	Source   string            `json:"source"` // "sessions" or "ssh_config"
	Options  map[string]string `json:"options,omitempty"`
	Command  string            `json:"command"` // plain ssh, works without redial
}

func (a *app) list(args []string) error {
	mode := ""
	for _, arg := range args {
		switch arg {
		case "--json", "--names":
			mode = arg
		default:
			return fmt.Errorf("list: unknown option %s", arg)
		}
	}
	hosts := a.s.Root.Hosts()
	switch mode {
	case "--names":
		for _, h := range hosts {
			fmt.Fprintln(a.out, displayName(h))
		}
	case "--json":
		out := []hostInfo{}
		for _, h := range hosts {
			info := hostInfo{Name: h.Path(), Source: "sessions"}
			if h.ReadOnly {
				info.Name, info.Source = h.Name, "ssh_config"
			}
			opts := map[string]string{}
			seen := map[string]bool{} // ssh keywords ignore case
			for _, d := range a.s.Options(h) {
				switch strings.ToLower(d.Key) {
				case "hostname":
					info.HostName = first(info.HostName, d.Value)
				case "user":
					info.User = first(info.User, d.Value)
				case "port":
					info.Port = first(info.Port, d.Value)
				default:
					if k := strings.ToLower(d.Key); !seen[k] {
						seen[k] = true
						opts[d.Key] = d.Value
					}
				}
			}
			if len(opts) > 0 {
				info.Options = opts
			}
			info.Command = a.target(h).Portable().String()
			out = append(out, info)
		}
		enc := json.NewEncoder(a.out)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	default:
		w := 0
		for _, h := range hosts {
			w = max(w, len(displayName(h)))
		}
		for _, h := range hosts {
			fmt.Fprintf(a.out, "%-*s  %s\n", w, displayName(h), a.s.Address(h))
		}
	}
	return nil
}

func first(cur, v string) string {
	if cur != "" {
		return cur
	}
	return v
}

func displayName(h *session.Node) string {
	if h.ReadOnly {
		return h.Name
	}
	return h.Path()
}

func (a *app) add(args []string) error {
	var name string
	var dirs []sshconfig.DirectiveKV
	hostname := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		value := func() (string, error) {
			if k, v, ok := strings.Cut(arg, "="); ok && strings.HasPrefix(k, "--") {
				return v, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("add: %s needs a value", arg)
			}
			i++
			return args[i], nil
		}
		key, _, _ := strings.Cut(arg, "=")
		switch key {
		case "--hostname", "-H":
			v, err := value()
			if err != nil {
				return err
			}
			hostname = v
		case "--user", "-u":
			v, err := value()
			if err != nil {
				return err
			}
			dirs = append(dirs, sshconfig.DirectiveKV{Key: "User", Value: v})
		case "--port", "-p":
			v, err := value()
			if err != nil {
				return err
			}
			dirs = append(dirs, sshconfig.DirectiveKV{Key: "Port", Value: v})
		case "-o", "--option":
			v, err := value()
			if err != nil {
				return err
			}
			k, val, ok := strings.Cut(v, "=")
			if !ok || k == "" || val == "" {
				return fmt.Errorf("add: -o wants Key=Value, got %q", v)
			}
			dirs = append(dirs, sshconfig.DirectiveKV{Key: k, Value: val})
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("add: unknown option %s", arg)
			}
			if name != "" {
				return fmt.Errorf("add: one name only, got %q and %q", name, arg)
			}
			name = arg
		}
	}
	if name == "" || hostname == "" {
		return errors.New("add: usage: redial add <name> --hostname H [--user U] [--port P] [-o Key=Value]...")
	}
	for _, d := range dirs {
		if strings.EqualFold(d.Key, "Port") {
			v := d.Value
			if args, _, ok := sshconfig.Args(v); ok && len(args) == 1 {
				v = args[0] // Port="22" is valid ssh syntax
			}
			if p, err := strconv.Atoi(v); err != nil || p < 1 || p > 65535 {
				return fmt.Errorf("add: port must be a number from 1 to 65535, got %q", d.Value)
			}
		}
	}
	dirs = append([]sshconfig.DirectiveKV{{Key: "HostName", Value: hostname}}, dirs...)
	if _, err := a.s.AddHost(name, dirs); err != nil {
		return fmt.Errorf("add: %w", err)
	}
	if err := a.s.Save(); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Added", name)
	a.push("Added " + name)
	return nil
}

func (a *app) rm(args []string) error {
	recursive := false
	var name string
	endOfOptions := false
	for _, arg := range args {
		switch {
		case !endOfOptions && arg == "--":
			endOfOptions = true
		case !endOfOptions && (arg == "-r" || arg == "--recursive"):
			recursive = true
		case !endOfOptions && strings.HasPrefix(arg, "-"):
			return fmt.Errorf("rm: unknown option %s", arg)
		case name != "":
			return errors.New("rm: one name only")
		default:
			name = arg
		}
	}
	if name == "" {
		return errors.New("rm: usage: redial rm [-r] <name>")
	}
	path := strings.Trim(name, "/")
	// A plain rm means a host, even when a folder has the same name; -r
	// means the folder.
	n := a.s.FindHost(path)
	if recursive {
		// -r names a folder, never a host.
		n = nil
		if path != "" {
			n = a.s.FindFolder(path)
		}
		if n == nil && a.s.FindHost(path) != nil {
			return fmt.Errorf("rm: %s is a host, not a folder; use redial rm %s", name, name)
		}
	} else if n == nil && path != "" {
		n = a.s.FindFolder(path)
	}
	if n == nil || n.ReadOnly {
		return fmt.Errorf("rm: %s not found in %s", name, tilde(a.s.Path))
	}
	if n.IsFolder() && len(n.Hosts()) > 0 && !recursive {
		return fmt.Errorf("rm: %s is a folder with %d hosts; use -r to remove them all", name, len(n.Hosts()))
	}
	if err := a.s.Remove(n); err != nil {
		return fmt.Errorf("rm: %w", err)
	}
	if err := a.s.Save(); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Removed", name)
	a.push("Removed " + name)
	return nil
}

// resolve finds the host a query means: an exact name, else the only fuzzy
// match. It returns nil when there is none or more than one.
func (a *app) resolve(query string) *session.Node {
	hosts := a.s.Root.Hosts()
	for _, h := range hosts {
		if displayName(h) == query || h.Path() == query {
			return h
		}
	}
	keys := make([]string, len(hosts))
	for i, h := range hosts {
		keys[i] = displayName(h) + " " + a.s.Address(h)
	}
	matches := fuzzy.Find(query, keys)
	if len(matches) == 1 {
		return hosts[matches[0].Index]
	}
	return nil
}

func (a *app) target(n *session.Node) connect.Target {
	if n.ReadOnly {
		return connect.Alias(n.Name)
	}
	return connect.Target{Name: n.Path(), Options: a.s.Options(n)}
}

// connectNow saves the host as selected, then replaces this process with ssh.
func (a *app) connectNow(n *session.Node) error {
	st := state.Load(a.statePath, a.legacyState)
	st.Selected = n.Path()
	if err := state.Save(a.statePath, st); err != nil {
		fmt.Fprintln(a.err, "redial: cannot save state:", err)
	}
	c := a.target(n).SSH()
	bin, err := exec.LookPath(c.Args[0])
	if err != nil {
		return err
	}
	fmt.Fprintf(a.err, "redial: connecting to %s\n", displayName(n))
	return syscall.Exec(bin, c.Args, os.Environ())
}

// completionNames lists what the shell completes after "redial".
func (a *app) completionNames() []string {
	names := []string{}
	for _, h := range a.s.Root.Hosts() {
		names = append(names, displayName(h))
	}
	sort.Strings(names)
	return names
}
