// Package state keeps what redial remembers between runs on one machine: the
// selected node, collapsed folders and folders that have no host yet.
package state

import (
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/taypo/redial/internal/atomicfile"
)

// State is the content of state.json.
type State struct {
	Selected     string   `json:"selected,omitempty"`
	Collapsed    []string `json:"collapsed,omitempty"`
	EmptyFolders []string `json:"empty_folders,omitempty"`
	// LegacyAsked is set once the user was asked about removing redial 0.x.
	LegacyAsked bool `json:"legacy_asked,omitempty"`
}

// Load reads the state at path. When it does not exist, the redial 0.x state
// at legacy is read instead and moved to path. A missing or unreadable file
// gives an empty state: losing the cursor is better than refusing to start.
func Load(path, legacy string) State {
	if s, err := read(path); err == nil {
		return s
	}
	if legacy == "" {
		return State{}
	}
	s, err := read(legacy)
	if err != nil {
		return State{}
	}
	if Save(path, s) == nil {
		os.Remove(legacy)
	}
	return s
}

// Save writes the state atomically.
func Save(path string, s State) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, append(data, '\n'), 0o600)
}

// IsCollapsed reports whether the folder at path is collapsed.
func (s State) IsCollapsed(path string) bool {
	for _, c := range s.Collapsed {
		if c == path {
			return true
		}
	}
	return false
}

// SetCollapsed adds or removes path from the collapsed folders.
func (s *State) SetCollapsed(path string, collapsed bool) {
	var out []string
	for _, c := range s.Collapsed {
		if c != path {
			out = append(out, c)
		}
	}
	if collapsed {
		out = append(out, path)
	}
	s.Collapsed = out
}

func read(path string) (State, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return State{}, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return State{}, errors.New("empty")
	}
	var raw struct {
		Selected     json.RawMessage `json:"selected"`
		Collapsed    json.RawMessage `json:"collapsed"`
		EmptyFolders []string        `json:"empty_folders"`
		LegacyAsked  bool            `json:"legacy_asked"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return State{}, err
	}
	s := State{EmptyFolders: raw.EmptyFolders, LegacyAsked: raw.LegacyAsked}
	s.Selected = path0(raw.Selected)
	// collapsed is a list of paths now, a list of path lists in redial 0.x.
	var list []json.RawMessage
	if len(raw.Collapsed) > 0 && json.Unmarshal(raw.Collapsed, &list) == nil {
		for _, item := range list {
			if p := path0(item); p != "" {
				s.Collapsed = append(s.Collapsed, p)
			}
		}
	}
	return s, nil
}

// path0 reads a path written as "a/b" or, by redial 0.x, as [".", "a", "b"].
func path0(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []string
	if json.Unmarshal(raw, &parts) == nil {
		if len(parts) > 0 && parts[0] == "." {
			parts = parts[1:]
		}
		return strings.Join(parts, "/")
	}
	return ""
}
