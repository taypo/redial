package ui

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/taypo/redial/internal/clipboard"
	"github.com/taypo/redial/internal/connect"
	"github.com/taypo/redial/internal/importer"
	"github.com/taypo/redial/internal/legacy"
	"github.com/taypo/redial/internal/session"
	"github.com/taypo/redial/internal/sshconfig"
)

const readOnlyMsg = "Read-only: this host comes from ~/.ssh/config"

// currentFolder is the folder new things go into: the selected folder, or the
// selected host's folder. Never the read-only folder.
func (m *Model) currentFolder() string {
	n := m.current()
	if n == nil || n.ReadOnly {
		return ""
	}
	if n.IsFolder() {
		return n.Path()
	}
	return parentPath(n)
}

// saved writes the sessions file after a change, selects path and shows msg.
// It reports whether the save worked; on failure the change is rolled back.
func (m *Model) saved(path, msg string) bool {
	if err := m.s.Save(); err != nil {
		// Drop the change from memory first, or the next successful save
		// would write it after all. Rollback needs no read, so it works when
		// the reason the save failed also stops a reload.
		m.s.Rollback()
		m.refresh()
		if errors.Is(err, session.ErrChanged) {
			// Someone else wrote the file: never overwrite their change.
			m.reload()
			m.fail("Not saved: the sessions file changed on disk (another redial or sync). Reloaded; please do it again.")
			return false
		}
		m.fail("Not saved: " + err.Error())
		return false
	}
	m.reveal(path)
	m.refresh()
	m.selectPath(path)
	m.st.Selected = path
	m.saveState()
	m.status, m.statusErr = msg, false
	if msg == "" {
		msg = "Moved " + path
	}
	m.queueSync(msg)
	return true
}

// reload reads the sessions file again and keeps the selection when it can.
func (m *Model) reload() {
	sel := ""
	if n := m.current(); n != nil {
		sel = n.Path()
	}
	if err := m.s.Reload(); err != nil {
		m.fail("cannot reload: " + err.Error())
		return
	}
	m.refresh()
	m.selectPath(sel)
	if m.searching {
		// Matches hold nodes of the old tree; Enter must reach the new one,
		// and the highlighted host stays highlighted.
		prev := ""
		if m.mcursor < len(m.matches) {
			prev = m.matches[m.mcursor].path
		}
		m.search()
		for i, mt := range m.matches {
			if mt.path == prev {
				m.mcursor = i
				m.moveMatch(0)
				break
			}
		}
	}
}

// freshen reloads the file when it changed on disk, so an edit starts from
// what is really there. It reports whether it reloaded.
func (m *Model) freshen() bool {
	if !m.s.ChangedOnDisk() {
		return false
	}
	m.reload()
	m.status, m.statusErr = "Reloaded: the sessions file changed on disk", false
	return true
}

func (m *Model) fail(msg string) {
	m.status, m.statusErr = msg, true
}

func (m *Model) edit(n *session.Node) tea.Cmd {
	switch {
	case n == nil:
		return nil
	case n.ReadOnly && n.IsFolder():
		m.fail("The ssh config folder has no settings; edit ~/.ssh/config")
	case n.ReadOnly:
		m.overlay = newCopyForm(n, m.userConfig())
	case n.IsFolder():
		m.overlay = newFolderForm(n, m.s.FolderSettings(n.Path()))
	default:
		m.overlay = newHostForm(n, "")
	}
	return nil
}

func (m *Model) renameFolder(n *session.Node) {
	switch {
	case n == nil:
		return
	case n.ReadOnly:
		m.fail("The ssh config folder cannot be renamed")
		return
	case !n.IsFolder():
		return
	}
	path := n.Path()
	m.overlay = newInputDialog("Rename folder", "New path for "+path+"; every host in it moves along", path,
		func(m *Model, value string) error {
			f := m.s.FindFolder(path)
			if f == nil {
				return errors.New("the folder is gone")
			}
			value = strings.Trim(strings.TrimSpace(value), "/")
			moved, err := m.s.RenameFolder(f, value)
			if err != nil {
				return err
			}
			// Collapsed state follows the rename, and goes back if the save
			// fails (saved writes state.json only on success).
			before := append([]string(nil), m.st.Collapsed...)
			m.renameCollapsed(path, moved.Path())
			if !m.saved(moved.Path(), "Renamed "+path+" to "+moved.Path()) {
				m.st.Collapsed = before
			}
			return nil
		})
}

// renameCollapsed carries collapsed state over a folder rename.
func (m *Model) renameCollapsed(old, new string) {
	for i, c := range m.st.Collapsed {
		if c == old || strings.HasPrefix(c, old+"/") {
			m.st.Collapsed[i] = new + strings.TrimPrefix(c, old)
		}
	}
}

func (m *Model) newFolder() {
	prefix := m.currentFolder()
	if prefix != "" {
		prefix += "/"
	}
	m.overlay = newInputDialog("New folder", "Folder path, e.g. work/azure", prefix,
		func(m *Model, value string) error {
			value = strings.Trim(strings.TrimSpace(value), "/")
			f, err := m.s.AddFolder(value)
			if err != nil {
				return err
			}
			m.saved(f.Path(), "Added folder "+f.Path())
			return nil
		})
}

func (m *Model) remove(n *session.Node) {
	switch {
	case n == nil:
		return
	case n.ReadOnly:
		m.fail(readOnlyMsg)
		return
	}
	path, isFolder := n.Path(), n.IsFolder()
	title := "Remove host"
	msg := []string{"Remove " + path + "?"}
	if n.IsFolder() {
		title = "Remove folder"
		hosts := len(n.Hosts())
		msg = []string{"Remove " + path + "?"}
		if hosts > 0 {
			msg = []string{fmt.Sprintf("Remove %s and the %s in it?", path, plural(hosts, "host"))}
		}
	}
	m.overlay = &confirmDialog{title: title, message: msg, onYes: func(m *Model) error {
		// Find exactly what was confirmed: a host and a folder may share a
		// path in files written by hand.
		target := m.s.FindHost(path)
		if isFolder {
			target = m.s.FindFolder(path)
		}
		if target == nil {
			return errors.New("it is gone")
		}
		// Select the row above, or the next one, before it disappears.
		next := ""
		if m.cursor > 0 {
			next = m.rows[m.cursor-1].node.Path()
		} else if m.cursor+1 < len(m.rows) {
			next = m.rows[m.cursor+1].node.Path()
		}
		if err := m.s.Remove(target); err != nil {
			return err
		}
		if strings.HasPrefix(next, path+"/") {
			next = parentPath(target)
		}
		m.saved(next, "Removed "+path)
		return nil
	}}
}

func (m *Model) moveNode(n *session.Node, delta int) {
	if n == nil {
		return
	}
	if n.ReadOnly {
		m.fail(readOnlyMsg)
		return
	}
	path := n.Path()
	if m.s.Move(n, delta) {
		m.saved(path, "")
	}
}

// ---- raw edit in $EDITOR ----

type rawEditDoneMsg struct {
	path string
	file string
	orig string // the block when the editor opened
	err  error
}

func editor() string {
	for _, env := range []string{"VISUAL", "EDITOR"} {
		if e := strings.TrimSpace(os.Getenv(env)); e != "" {
			return e
		}
	}
	return "vi"
}

func (m *Model) rawEdit(n *session.Node) tea.Cmd {
	switch {
	case n == nil || n.IsFolder():
		return nil
	case n.ReadOnly:
		m.fail(readOnlyMsg)
		return nil
	}
	tmp, err := os.CreateTemp("", "redial-*.conf")
	if err != nil {
		m.fail(err.Error())
		return nil
	}
	// The block as it is in the file, comments and order included.
	orig := blockText(n)
	_, werr := tmp.WriteString(orig)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(tmp.Name())
		m.fail("cannot prepare the file for the editor: " + werr.Error())
		return nil
	}
	// Through sh, so an EDITOR such as code --wait --profile "Remote SSH"
	// keeps its quoting, as git does it.
	cmd := exec.Command("sh", "-c", editor()+` "$1"`, "redial-editor", tmp.Name())
	path, file := n.Path(), tmp.Name()
	return tea.ExecProcess(cmd, func(err error) tea.Msg { return rawEditDoneMsg{path: path, file: file, orig: orig, err: err} })
}

// blockText is a host's block as the editor shows it.
func blockText(n *session.Node) string {
	var b strings.Builder
	b.WriteString(strings.TrimRight(n.Block.Header.Raw, "\r\n") + "\n")
	for _, l := range n.Block.Body {
		b.WriteString(strings.TrimRight(l.Raw, "\r\n") + "\n")
	}
	return b.String()
}

func (m *Model) rawEditDone(msg rawEditDoneMsg) {
	// The editor's file goes only once the edit is saved; on any refusal
	// the user's text stays there and the message says where.
	refuse := func(why string) {
		m.fail(why + "; nothing saved. Your text is in " + msg.file)
	}
	if msg.err != nil {
		refuse("editor: " + msg.err.Error())
		return
	}
	data, err := os.ReadFile(msg.file)
	if err != nil {
		m.fail(err.Error())
		return
	}
	// Edit what is on disk now, and only if the host did not change while
	// the editor was open (a sync, another redial): never undo that change.
	m.freshen()
	n := m.s.FindHost(msg.path)
	if n == nil || blockText(n) != msg.orig {
		refuse(msg.path + " changed while you were editing")
		return
	}
	f := sshconfig.Parse(data)
	if len(f.Blocks) != 1 || f.Blocks[0].Kind != sshconfig.HostBlock {
		refuse("the file must hold exactly one Host block")
		return
	}
	for _, l := range append(f.Preamble, f.Blocks[0].Leading...) {
		if l.Kind != sshconfig.Blank {
			// A comment above Host would be dropped; say so instead.
			refuse("the file must start with the Host line (put comments below it)")
			return
		}
	}
	moved, err := m.s.ReplaceHost(n, f.Blocks[0])
	if err != nil {
		refuse(err.Error())
		return
	}
	if m.saved(moved.Path(), "Saved "+moved.Path()) {
		os.Remove(msg.file)
		return
	}
	m.status += ". Your text is in " + msg.file
}

// ---- copying ----

func (m *Model) copyAddress(n *session.Node) tea.Cmd {
	if n == nil || n.IsFolder() {
		m.fail("Select a host to copy its address")
		return nil
	}
	return m.copyText(m.s.Address(n))
}

// copySSHCommand copies a command that reaches the host without redial.
func (m *Model) copySSHCommand(n *session.Node) tea.Cmd {
	if n == nil || n.IsFolder() {
		m.fail("Select a host to copy its ssh command")
		return nil
	}
	return m.copyText(m.portable(n))
}

// portable is a short ssh command that reaches the host without redial,
// folder settings included: what the details pane shows and Y copies.
func (m *Model) portable(n *session.Node) string {
	// A ~/.ssh/config host is reached by its alias, which keeps everything
	// its own block and the rest of that file set for it.
	return m.target(n).Portable().String()
}

// copyText puts text on the clipboard with the system's tool, or through
// the terminal (OSC 52) inside an SSH session or when there is no tool.
func (m *Model) copyText(text string) tea.Cmd {
	if text == "" {
		m.fail("Nothing to copy")
		return nil
	}
	if err := clipboard.Copy(text); err != nil {
		m.status, m.statusErr = "Copied "+text+" (through the terminal)", false
		return tea.SetClipboard(text)
	}
	m.status, m.statusErr = "Copied "+text, false
	return nil
}

// ---- redial 0.x ----

// askLegacy asks once whether to remove the pip-installed redial.
func (m *Model) askLegacy(installs []legacy.Install) {
	msg := []string{"The old Python redial (pip) is still installed:"}
	for _, in := range installs {
		msg = append(msg, "  "+tildePath(in.Script))
	}
	msg = append(msg, "", "Remove it with pip now? Your hosts stay; they are in the same file.")
	done := func(m *Model) {
		m.st.LegacyAsked = true
		m.saveState()
	}
	m.overlay = &confirmDialog{title: "redial 0.x found", message: msg,
		onYes: func(m *Model) error {
			done(m)
			removed, skipped := 0, ""
			for _, in := range installs {
				out, err := in.Uninstall()
				switch {
				case errors.Is(err, legacy.ErrNotOwned):
					// pip says it is not 0.x (any more): nothing to remove,
					// and no pip command to suggest.
					skipped = fmt.Sprintf("Left %s alone: %v", tildePath(in.Script), err)
				case err != nil:
					last := strings.TrimSpace(string(out))
					if i := strings.LastIndex(last, "\n"); i >= 0 {
						last = last[i+1:]
					}
					if last == "" {
						last = err.Error()
					}
					m.fail(fmt.Sprintf("Could not remove %s (%s). Run: %s", tildePath(in.Script), last, in.Command()))
					return nil
				default:
					removed++
				}
			}
			switch {
			case removed > 0:
				m.status, m.statusErr = "Removed the old Python redial", false
			case skipped != "":
				m.status, m.statusErr = skipped, false
			}
			return nil
		},
		onNo: func(m *Model) {
			done(m)
			// No pip command here: whether the script is really 0.x is
			// only asked of pip when the user says yes.
			m.status, m.statusErr = "Kept the old redial", false
		},
	}
}

// ---- copy key and browse ----

// publicKeys lists *.pub files under dir, one level of subfolders deep.
func publicKeys(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && p != dir && strings.Count(strings.TrimPrefix(p, dir), string(filepath.Separator)) > 1 {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(p, ".pub") {
			// Only real public keys: never a FIFO, a device, or a private
			// key behind a .pub name or link.
			if _, err := connect.ReadPublicKey(p); err == nil {
				out = append(out, p)
			}
		}
		return nil
	})
	return out
}

func (m *Model) copyKey(n *session.Node) tea.Cmd {
	if n == nil || n.IsFolder() {
		return nil
	}
	keys := publicKeys(m.sshDir)
	if len(keys) == 0 {
		m.fail("No public key in " + tildePath(m.sshDir) + "; create one with ssh-keygen")
		return nil
	}
	items := make([]string, len(keys))
	for i, k := range keys {
		items[i] = tildePath(k)
	}
	path := n.Path()
	m.overlay = &pickerDialog{title: "Copy a public key to " + path, items: items, onPick: func(m *Model, i int) tea.Cmd {
		// The host as it is now: a sync may have changed its address while
		// the picker was open.
		m.freshen()
		target := m.s.FindHost(path)
		if target == nil && strings.HasPrefix(path, session.ExternalFolder+"/") {
			target = m.s.Find(path)
		}
		if target == nil {
			return nil
		}
		_, err := exec.LookPath("ssh-copy-id")
		c, cerr := m.target(target).CopyID(keys[i], err == nil)
		if cerr != nil {
			m.fail(cerr.Error())
			return nil
		}
		m.st.Selected = path
		m.saveState()
		return m.run("copy key", path, c)
	}}
	return nil
}

func (m *Model) browseHost(n *session.Node) tea.Cmd {
	if n == nil || n.IsFolder() {
		return nil
	}
	tmpl := m.browse
	if tmpl == "" {
		// mc takes only user, host and port; a host behind a bastion or
		// with its own key goes through sftp, which takes every option.
		if _, err := exec.LookPath("mc"); err == nil && m.target(n).PlainRoute() {
			tmpl = connect.DefaultMCTemplate
		}
	}
	m.st.Selected = n.Path()
	m.saveState()
	return m.run("browse", n.Path(), m.target(n).Browse(tmpl))
}

// duplicate opens the add form filled from the selected host.
func (m *Model) duplicate(n *session.Node) {
	switch {
	case n == nil:
	case n.IsFolder():
		m.fail("Select a host to duplicate")
	case n.ReadOnly:
		m.overlay = newCopyForm(n, m.userConfig())
	default:
		name, prev := m.nextName(n.Path())
		f := newDuplicateForm(n, name)
		f.after = prev
		m.overlay = f
	}
}

// nextName finds a free name like path: a trailing number goes up to the
// first free one, keeping its width (web-1 to web-2, db09 to db10);
// without one, -2, -3 and so on are added. prev is the name just before it
// (path itself, or the last taken number), where the new host goes.
func (m *Model) nextName(path string) (name, prev string) {
	end := len(path)
	start := end
	for start > 0 && path[start-1] >= '0' && path[start-1] <= '9' {
		start--
	}
	base, num, width := path+"-", 1, 1
	if start < end && start > strings.LastIndex(path, "/")+1 {
		base, width = path[:start], end-start
		num, _ = strconv.Atoi(path[start:])
	}
	prev = path
	for i := num + 1; ; i++ {
		name = fmt.Sprintf("%s%0*d", base, width, i)
		n := m.s.Find(name)
		if n == nil {
			return name, prev
		}
		if !n.IsFolder() {
			prev = name
		}
	}
}

// userConfig reads ~/.ssh/config for copy and import; nil when there is none
// or it cannot be read.
func (m *Model) userConfig() *importer.Config {
	if m.home == "" {
		return nil
	}
	c, err := importer.LoadConfig(filepath.Join(m.home, ".ssh", "config"), m.home)
	if err != nil {
		return nil
	}
	return c
}
