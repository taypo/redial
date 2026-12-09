// Command redial is a terminal SSH connection manager.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/taypo/redial/internal/config"
	"github.com/taypo/redial/internal/gitsync"
	"github.com/taypo/redial/internal/importer"
	"github.com/taypo/redial/internal/legacy"
	"github.com/taypo/redial/internal/paths"
	"github.com/taypo/redial/internal/session"
	"github.com/taypo/redial/internal/state"
	"github.com/taypo/redial/internal/ui"
	"github.com/taypo/redial/internal/userhosts"
)

// version is set at build time by goreleaser (-X needs a constant here);
// go install leaves it to the module version in the build info.
var version = "dev"

func init() { version = buildVersion(version, debug.ReadBuildInfo) }

// buildVersion returns v, or when v is "dev" the module version Go
// recorded (v1.2.3 for go install ...@v1.2.3), without the v.
func buildVersion(v string, info func() (*debug.BuildInfo, bool)) string {
	if v != "dev" {
		return v
	}
	if bi, ok := info(); ok && strings.HasPrefix(bi.Main.Version, "v") {
		return strings.TrimPrefix(bi.Main.Version, "v")
	}
	return v
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		var ee *exitError
		if errors.As(err, &ee) {
			if ee.msg != "" {
				fmt.Fprintln(os.Stderr, "redial:", importer.PrintableLines(ee.msg))
			}
			os.Exit(ee.code)
		}
		fmt.Fprintln(os.Stderr, "redial:", importer.PrintableLines(err.Error()))
		os.Exit(1)
	}
}

// loadSessions reads the sessions file and, with external, the read-only
// ~/.ssh/config hosts.
func loadSessions(external bool) (*session.Sessions, error) {
	s, err := session.Load(paths.Sessions())
	if err != nil {
		return nil, err
	}
	if !external {
		return s, nil
	}
	var ext []session.External
	for _, h := range userhosts.Load(paths.UserSSHConfig(), paths.Home(), paths.Sessions()) {
		ext = append(ext, session.External{Name: h.Name, Block: h.Block})
	}
	s.SetExternal(ext)
	return s, nil
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "-h", "--help", "help":
			fmt.Fprint(stdout, usage)
			return nil
		case "-v", "--version", "version":
			fmt.Fprintln(stdout, "redial", version)
			return nil
		}
	}
	a := &app{statePath: paths.State(), legacyState: paths.LegacyState(), home: paths.Home(), out: stdout, err: stderr}
	if len(args) > 0 && args[0] == "sync" {
		return syncCmd(args[1:], a)
	}
	if len(args) > 0 && args[0] == "agent" {
		return agentCmd(args[1:], a)
	}
	// Import's arguments are read before anything else happens, so a bad
	// one reads and changes nothing.
	var imp importFlags
	if len(args) > 0 && args[0] == "import" {
		var err error
		imp, err = parseImport(args[1:])
		if errors.Is(err, errImportHelp) {
			fmt.Fprintln(stdout, importUsage)
			return nil
		}
		if err != nil {
			return err
		}
	}
	cfg, cfgErr := config.Load(paths.Config())
	// A command that writes pulls first; an import preview writes nothing
	// and does not sync.
	writes := len(args) > 0 && (args[0] == "add" || args[0] == "rm" || args[0] == "import" && imp.apply)
	if writes && cfgErr == nil {
		r, err := openSync(cfg)
		if err != nil {
			fmt.Fprintln(stderr, "redial:", importer.PrintableLines(err.Error()))
		}
		a.sync = r
		a.pull()
	}
	// An address-only import has no use for ~/.ssh/config.
	s, err := loadSessions(!imp.noSSHConfig)
	if err != nil {
		return err
	}
	s.Check = cloneCheck
	a.s = s

	query := ""
	if len(args) > 0 {
		switch args[0] {
		case "list":
			return a.list(args[1:])
		case "add":
			return a.add(args[1:])
		case "rm":
			return a.rm(args[1:])
		case "import":
			return a.runImport(imp)
		case "completion":
			return a.completion(args[1:])
		case "__complete":
			for _, n := range a.completionNames() {
				fmt.Fprintln(stdout, n)
			}
			return nil
		case "--":
			query = strings.Join(args[1:], " ")
		default:
			if strings.HasPrefix(args[0], "-") {
				return fmt.Errorf("unknown option %s (see redial --help)", args[0])
			}
			query = strings.Join(args, " ")
		}
		if n := a.resolve(query); n != nil {
			return a.connectNow(n)
		}
	}
	if cfgErr != nil {
		return fmt.Errorf("%s: %w", paths.Config(), cfgErr)
	}
	return a.tui(query, cfg)
}

func (a *app) tui(query string, cfg config.Config) error {
	r, syncErr := openSync(cfg)
	st := state.Load(paths.State(), paths.LegacyState())
	a.s.SetEmptyFolders(st.EmptyFolders)
	var old []legacy.Install
	if !st.LegacyAsked {
		self, _ := os.Executable()
		old = legacy.Find(os.Getenv("PATH"), self)
	}
	m := ui.New(ui.Options{
		Sessions:      a.s,
		State:         st,
		StatePath:     paths.State(),
		Query:         query,
		BrowseCommand: cfg.BrowseCommand,
		Legacy:        old,
	})
	if r != nil {
		m.SetSync(r)
	} else if syncErr != nil {
		m.Warn(syncErr.Error())
	}
	_, err := tea.NewProgram(m).Run()
	if !m.WaitSync(10 * time.Second) {
		// A push that hangs (a slow network, a credential helper) is
		// stopped rather than left behind; the commit stays local and goes
		// out with the next sync.
		gitsync.Cancel()
		fmt.Fprintln(a.err, "redial: sync did not finish; it will push next time")
	}
	return err
}
