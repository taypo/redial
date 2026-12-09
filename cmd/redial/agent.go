package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/taypo/redial/internal/agentskill"
	"github.com/taypo/redial/internal/paths"
	"github.com/taypo/redial/skills"
)

// exitError ends redial with a given status and no further message.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

const agentUsage = `usage:
  redial agent install [--agent NAME]... [--dry-run] [--force]
  redial agent uninstall
  redial agent status [--json]

Installs redial's skill for coding agents into ~/.agents/skills/redial (read by
Codex, Cursor, Copilot and Gemini CLI) and, when ~/.claude exists,
~/.claude/skills/redial (Claude Code). NAME: universal, claude-code, codex,
cursor, copilot, gemini-cli.`

func agentCmd(args []string, a *app) error {
	if len(args) == 0 {
		return errors.New("agent: " + agentUsage)
	}
	var agents []string
	dryRun, force, asJSON := false, false, false
	// Each subcommand takes only the flags it acts on, so a flag is never
	// accepted and then ignored (uninstall --dry-run must not uninstall).
	allowed := map[string][]string{
		"install":   {"--agent", "--dry-run", "--force"},
		"uninstall": {},
		"status":    {"--agent", "--json"},
	}[args[0]]
	rest := args[1:]
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		flag, _, _ := strings.Cut(arg, "=")
		if !slices.Contains(allowed, flag) {
			return fmt.Errorf("agent %s: unknown argument %s\n%s", args[0], arg, agentUsage)
		}
		switch {
		case arg == "--dry-run":
			dryRun = true
		case arg == "--force":
			force = true
		case arg == "--json":
			asJSON = true
		case arg == "--agent" && i+1 < len(rest):
			i++
			agents = append(agents, rest[i])
		case strings.HasPrefix(arg, "--agent="):
			agents = append(agents, strings.TrimPrefix(arg, "--agent="))
		default:
			return fmt.Errorf("agent %s: %s needs a value\n%s", args[0], arg, agentUsage)
		}
	}
	targets, err := agentskill.Targets(paths.Home(), agents)
	if err != nil {
		return fmt.Errorf("agent: %w", err)
	}
	files, err := agentskill.Files(skills.FS, version)
	if err != nil {
		return err
	}

	switch args[0] {
	case "install":
		reps, skipped, err := agentskill.Install(targets, files, version, paths.AgentManifest(), dryRun, force)
		for _, r := range reps {
			line := fmt.Sprintf("%-12s %s: %s", r.Agent, tilde(r.Dir), r.Action)
			if dryRun {
				line += " (dry run)"
			}
			if r.Action == "skipped" {
				line += fmt.Sprintf(" (you changed %s; --force overwrites)", strings.Join(r.Modified, ", "))
			}
			fmt.Fprintln(a.out, line)
		}
		if err != nil {
			return err
		}
		if skipped {
			return &exitError{code: 2}
		}
		return nil
	case "uninstall":
		removed, kept, err := agentskill.Uninstall(paths.AgentManifest())
		for _, p := range kept {
			fmt.Fprintf(a.out, "kept %s (you changed it)\n", tilde(p))
		}
		if err != nil {
			return err
		}
		fmt.Fprintf(a.out, "Removed %d files\n", len(removed))
		return nil
	case "status":
		man, err := agentskill.LoadManifest(paths.AgentManifest())
		if err != nil {
			return err
		}
		reps := agentskill.Check(targets, files, man)
		type status struct {
			agentskill.Report
			Installed string `json:"installed_version,omitempty"`
			Binary    string `json:"binary_version"`
		}
		var out []status
		for _, r := range reps {
			out = append(out, status{Report: r, Installed: agentskill.Version(r.Dir), Binary: version})
		}
		if asJSON {
			enc := json.NewEncoder(a.out)
			enc.SetIndent("", "  ")
			return enc.Encode(out)
		}
		for _, s := range out {
			line := fmt.Sprintf("%-12s %s: %s", s.Agent, tilde(s.Dir), s.State)
			if s.Installed != "" && s.Installed != version {
				line += fmt.Sprintf(" (installed %s, redial is %s)", s.Installed, version)
			}
			fmt.Fprintln(a.out, line)
		}
		return nil
	}
	return errors.New("agent: " + agentUsage)
}
