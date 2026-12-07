// Package clipboard copies text with the system's clipboard tool.
package clipboard

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// ErrUseTerminal means no local tool should or can be used: inside an SSH
// session a local tool would fill the remote machine's clipboard, and
// without one there is nothing to run. The caller then asks the terminal
// to copy (OSC 52), which reaches the clipboard of the machine in front of
// the user.
var ErrUseTerminal = errors.New("copy through the terminal")

// tools lists the clipboard commands to try, in order, for this system.
func tools() [][]string {
	if os.Getenv("SSH_TTY") != "" || os.Getenv("SSH_CONNECTION") != "" {
		return nil
	}
	if runtime.GOOS == "darwin" {
		return [][]string{{"pbcopy"}}
	}
	var out [][]string
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		out = append(out, []string{"wl-copy"})
	}
	if os.Getenv("DISPLAY") != "" {
		out = append(out, []string{"xclip", "-selection", "clipboard"}, []string{"xsel", "--clipboard", "--input"})
	}
	return out
}

// Copy puts text on the clipboard with the first tool that works.
func Copy(text string) error {
	for _, t := range tools() {
		if _, err := exec.LookPath(t[0]); err != nil {
			continue
		}
		cmd := exec.Command(t[0], t[1:]...)
		cmd.Stdin = strings.NewReader(text)
		if cmd.Run() == nil {
			return nil
		}
	}
	return ErrUseTerminal
}
