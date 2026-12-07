// Package config reads redial's settings from config.toml.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/taypo/redial/internal/atomicfile"
)

// Config is the content of config.toml.
type Config struct {
	// BrowseCommand opens a file browser on a host; see connect.Target.Browse
	// for its placeholders. Empty: mc when installed, else sftp.
	BrowseCommand string `toml:"browse_command"`
	// Sync is the git repository the sessions file is synced with.
	Sync string `toml:"sync"`
}

// Load reads path. A missing file is an empty config.
func Load(path string) (Config, error) {
	var c Config
	_, err := toml.DecodeFile(path, &c)
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, nil
	}
	return c, err
}

// SetSync writes sync = url into the config file at path, keeping every other
// line as it is.
func SetSync(path, url string) error {
	write, err := PrepareSync(path, url)
	if err != nil {
		return err
	}
	return write()
}

// PrepareSync works out the change SetSync makes and checks it, without
// writing; the returned function writes it. Checking first lets sync init
// stop before it changes anything when config.toml cannot take the line.
func PrepareSync(path, url string) (write func() error, err error) {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	line := "sync = " + quote(url)
	lines := strings.Split(string(data), "\n")
	done := false
	for i, l := range lines {
		k, _, ok := strings.Cut(l, "=")
		if ok && strings.TrimSpace(k) == "sync" {
			lines[i] = line
			done = true
			break
		}
		if strings.HasPrefix(strings.TrimSpace(l), "[") {
			// Top-level keys must come before the first table.
			lines = append(lines[:i], append([]string{line}, lines[i:]...)...)
			done = true
			break
		}
	}
	out := strings.Join(lines, "\n")
	if !done {
		if out != "" && !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		out += line + "\n"
	}
	// The edit is line based; make sure it changed exactly the sync value,
	// and nothing inside a multi-line string or another key.
	var before, after map[string]any
	if _, err := toml.Decode(string(data), &before); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if _, err := toml.Decode(out, &after); err != nil {
		return nil, fmt.Errorf("%s would not parse after the change: %w", path, err)
	}
	if before == nil {
		before = map[string]any{}
	}
	before["sync"] = url
	if !reflect.DeepEqual(before, after) {
		return nil, fmt.Errorf("cannot add the sync line to %s safely; add sync = %s at its top by hand", path, quote(url))
	}
	return func() error {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		return atomicfile.Write(path, []byte(out), 0o600)
	}, nil
}

// quote writes s as a TOML basic string.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, "\\u%04X", r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
