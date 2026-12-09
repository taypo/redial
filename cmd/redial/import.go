package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/taypo/redial/internal/importer"
)

const importUsage = `usage: redial import ssh-config|known-hosts [FILE] [--into FOLDER] [--apply]
       [--host PATTERN]... [--json] [--rename] [--include-duplicates]
       [--allow-commands] [--no-ssh-config]

Shows what would be imported; --apply writes it. FILE defaults to
~/.ssh/config or ~/.ssh/known_hosts. --into defaults to imported
(--into "" is the top level).`

// errImportHelp asks for the usage text on stdout.
var errImportHelp = errors.New("help")

type importFlags struct {
	source, file string
	opts         importer.Options
	apply, json  bool
	noSSHConfig  bool
}

func parseImport(args []string) (importFlags, error) {
	f := importFlags{opts: importer.Options{Into: "imported"}}
	var rest []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		value := func() (string, error) {
			if k, v, ok := strings.Cut(arg, "="); ok && strings.HasPrefix(k, "--") {
				return v, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("import: %s needs a value", arg)
			}
			i++
			return args[i], nil
		}
		key, _, hasValue := strings.Cut(arg, "=")
		switch key {
		case "--apply", "--json", "--rename", "--include-duplicates", "--allow-commands", "--no-ssh-config", "-h", "--help":
			if hasValue {
				return f, fmt.Errorf("import: %s takes no value", key)
			}
		}
		switch key {
		case "--into":
			v, err := value()
			if err != nil {
				return f, err
			}
			f.opts.Into = v
		case "--host":
			v, err := value()
			if err != nil {
				return f, err
			}
			f.opts.Hosts = append(f.opts.Hosts, v)
		case "--apply":
			f.apply = true
		case "--json":
			f.json = true
		case "--rename":
			f.opts.Rename = true
		case "--include-duplicates":
			f.opts.IncludeDuplicates = true
		case "--allow-commands":
			f.opts.AllowCommands = true
		case "--no-ssh-config":
			f.noSSHConfig = true
		case "-h", "--help":
			return f, errImportHelp
		default:
			if strings.HasPrefix(arg, "-") {
				return f, fmt.Errorf("import: unknown option %s\n%s", importer.Printable(arg), importUsage)
			}
			rest = append(rest, arg)
		}
	}
	if len(rest) == 0 || len(rest) > 2 {
		return f, errors.New(importUsage)
	}
	f.source = rest[0]
	if len(rest) == 2 {
		f.file = rest[1]
	}
	if f.source != "ssh-config" && f.source != "known-hosts" {
		return f, fmt.Errorf("import: unknown source %q\n%s", importer.Printable(f.source), importUsage)
	}
	if f.noSSHConfig && f.source != "known-hosts" {
		return f, errors.New("import: --no-ssh-config is for known-hosts")
	}
	return f, nil
}

// candidates reads the source and returns its hosts, and notes about what
// it could not use.
// candidates reads the source; it returns its hosts, notes about what it
// could not use, the number of lines of the source skipped, and
// ~/.ssh/config when it is read.
func (a *app) candidates(f importFlags) ([]importer.Candidate, []string, int, *importer.Config, error) {
	home := a.home
	userPath := filepath.Join(home, ".ssh", "config")
	var user *importer.Config
	if !f.noSSHConfig {
		var err error
		user, err = importer.LoadConfig(userPath, home)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				return nil, nil, 0, nil, err
			}
			user = nil
		}
	}
	if user != nil {
		// When ~/.ssh/config includes the sessions file, its hosts are
		// redial's own: offering them would import them again.
		user.SkipFile(a.s.Path)
	}
	var notes []string
	if f.source == "ssh-config" {
		file := f.file
		if file == "" {
			file = userPath
		}
		trusted := samePath(file, userPath)
		c := user
		if !trusted || c == nil {
			var err error
			if c, err = importer.LoadConfig(file, home); err != nil {
				return nil, nil, 0, nil, err
			}
			c.SkipFile(a.s.Path)
		}
		return importer.FromConfig(c, trusted, user), c.Problems, 0, user, nil
	}
	file := f.file
	if file == "" {
		file = filepath.Join(home, ".ssh", "known_hosts")
	}
	k, err := importer.LoadKnownHosts(file)
	if err != nil {
		return nil, nil, 0, nil, err
	}
	for _, s := range k.SkipSummary() {
		notes = append(notes, "skipped "+s)
	}
	if user != nil {
		notes = append(notes, user.Problems...)
	}
	return importer.FromKnownHosts(k, user, home), notes, k.SkippedLines(), user, nil
}

func samePath(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	if err1 != nil || err2 != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return ra == rb
}

type jsonOption struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	From  string `json:"from"`
}

type jsonItem struct {
	Name     string       `json:"name"`
	Path     string       `json:"path"`
	Action   string       `json:"action"`
	Reason   string       `json:"reason,omitempty"`
	Existing string       `json:"existing,omitempty"`
	User     string       `json:"user,omitempty"`
	From     string       `json:"from"`
	Options  []jsonOption `json:"options"`
	Warnings []string     `json:"warnings,omitempty"`
	Commands []string     `json:"commands,omitempty"`
}

type jsonReport struct {
	Source  string         `json:"source"`
	Into    string         `json:"into"`
	Applied bool           `json:"applied"`
	Items   []jsonItem     `json:"items"`
	Notes   []string       `json:"notes,omitempty"`
	Summary map[string]int `json:"summary"`
}

func (a *app) importCmd(args []string) error {
	f, err := parseImport(args)
	if errors.Is(err, errImportHelp) {
		fmt.Fprintln(a.out, importUsage)
		return nil
	}
	if err != nil {
		return err
	}
	return a.runImport(f)
}

func (a *app) runImport(f importFlags) error {
	cands, notes, lines, user, err := a.candidates(f)
	if err != nil {
		return errors.New("import: " + importer.Printable(err.Error()))
	}
	f.opts.UserConfig = user
	items, unchecked := importer.PlanVerified(a.s, cands, f.opts)
	if n := unchecked; n > 0 {
		notes = append(notes, fmt.Sprintf("%d not checked with ssh -G (no ssh, or a Match exec it would run)", n))
	}
	summary := map[string]int{}
	if lines > 0 {
		summary["skipped-lines"] = lines
	}
	skipped := lines > 0
	for _, it := range items {
		summary[string(it.Action)]++
		skipped = skipped || it.Skipped()
	}
	into := strings.Trim(f.opts.Into, "/")
	if f.apply && summary[string(importer.Add)] > 0 {
		n, err := importer.Apply(a.s, items)
		if err != nil {
			return errors.New("import: " + importer.Printable(err.Error()))
		}
		if err := a.s.Save(); err != nil {
			return err
		}
		a.push(fmt.Sprintf("Imported %d hosts into %s", n, displayFolder(into)))
	}
	if f.json {
		r := jsonReport{Source: f.source, Into: into, Applied: f.apply, Items: []jsonItem{}, Notes: notes, Summary: summary}
		for _, it := range items {
			ji := jsonItem{Name: it.Name, Path: it.Path, Action: string(it.Action), Reason: it.Reason, Existing: it.Existing,
				User: it.User, From: it.From, Options: []jsonOption{}, Warnings: it.Warnings, Commands: it.Commands}
			for _, o := range it.Options {
				ji.Options = append(ji.Options, jsonOption{Key: o.Key, Value: o.Value, From: o.From})
			}
			r.Items = append(r.Items, ji)
		}
		enc := json.NewEncoder(a.out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(r); err != nil {
			return err
		}
	} else {
		a.printImport(f, items, notes, summary)
	}
	if skipped {
		return &exitError{code: 2}
	}
	return nil
}

func displayFolder(into string) string {
	if into == "" {
		return "the top level"
	}
	return into + "/"
}

func (a *app) printImport(f importFlags, items []importer.Item, notes []string, summary map[string]int) {
	into := importer.Printable(displayFolder(strings.Trim(f.opts.Into, "/")))
	if !f.apply {
		fmt.Fprintf(a.out, "Preview: importing %s into %s (nothing is written; add --apply to import)\n\n", f.source, into)
	}
	width := 0
	for _, it := range items {
		width = max(width, len(importer.Printable(it.Path)))
	}
	for _, it := range items {
		mark := map[importer.Action]string{importer.Add: "+", importer.Present: "="}[it.Action]
		if mark == "" {
			mark = "-"
		}
		path := importer.Printable(it.Path)
		line := fmt.Sprintf("  %s %-*s  ", mark, width, path)
		switch it.Action {
		case importer.Add:
			line += importer.Printable(it.Address())
		default:
			line += importer.Printable(it.Reason)
		}
		fmt.Fprintln(a.out, strings.TrimRight(line, " "))
		if it.Action == importer.Add && !f.apply {
			for _, o := range it.Options {
				if strings.EqualFold(o.Key, "HostName") {
					continue
				}
				fmt.Fprintf(a.out, "      %s %s    from %s\n", importer.Printable(o.Key), importer.Printable(o.Value), importer.Printable(o.From))
			}
		}
		if it.Action == importer.Add {
			if len(it.Commands) > 0 {
				fmt.Fprintf(a.out, "      runs a command: %s\n", strings.Join(it.Commands, ", "))
			}
			for _, w := range it.Warnings {
				fmt.Fprintf(a.out, "      warning: %s\n", importer.Printable(w))
			}
		}
	}
	if len(items) == 0 {
		fmt.Fprintln(a.out, "  nothing to import")
	}
	fmt.Fprintln(a.out)
	verb := "to import"
	if f.apply {
		verb = "imported"
	}
	line := fmt.Sprintf("%d %s, %d already there, %d skipped", summary[string(importer.Add)], verb,
		summary[string(importer.Present)], len(items)-summary[string(importer.Add)]-summary[string(importer.Present)])
	if n := summary["skipped-lines"]; n > 0 {
		line += fmt.Sprintf("; %d lines of the file skipped", n)
	}
	fmt.Fprintln(a.out, line+".")
	for _, n := range notes {
		fmt.Fprintln(a.out, importer.Printable(n))
	}
}
