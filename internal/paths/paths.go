// Package paths finds redial's files, following the XDG base directory
// specification.
package paths

import (
	"os"
	"path/filepath"
)

func home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

func xdg(env, fallback string) string {
	if d := os.Getenv(env); filepath.IsAbs(d) {
		return filepath.Join(d, "redial")
	}
	return filepath.Join(home(), fallback, "redial")
}

// ConfigDir is $XDG_CONFIG_HOME/redial, ~/.config/redial by default.
func ConfigDir() string { return xdg("XDG_CONFIG_HOME", ".config") }

// StateDir is $XDG_STATE_HOME/redial, ~/.local/state/redial by default.
func StateDir() string { return xdg("XDG_STATE_HOME", filepath.Join(".local", "state")) }

// DataDir is $XDG_DATA_HOME/redial, ~/.local/share/redial by default.
func DataDir() string { return xdg("XDG_DATA_HOME", filepath.Join(".local", "share")) }

// Sessions is the sessions file.
func Sessions() string { return filepath.Join(ConfigDir(), "sessions") }

// Config is the settings file.
func Config() string { return filepath.Join(ConfigDir(), "config.toml") }

// State is the state file.
func State() string { return filepath.Join(StateDir(), "state.json") }

// LegacyState is where redial 0.x kept its state.
func LegacyState() string { return filepath.Join(ConfigDir(), "state.json") }

// UserSSHConfig is ~/.ssh/config.
func UserSSHConfig() string { return filepath.Join(home(), ".ssh", "config") }

// Home is the user's home directory.
func Home() string { return home() }

// SyncDir is the clone of the sync repository.
func SyncDir() string { return filepath.Join(DataDir(), "sync") }

// AgentManifest records the agent skill files redial installed.
func AgentManifest() string { return filepath.Join(StateDir(), "agent.json") }
