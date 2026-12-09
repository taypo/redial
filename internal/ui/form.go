package ui

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/taypo/redial/internal/importer"
	"github.com/taypo/redial/internal/session"
	"github.com/taypo/redial/internal/sshconfig"
)

// formField is a line of the host form. key is the directive it edits; ""
// for the name. A multi field holds several values separated by commas. A
// toggle field cycles through unset, yes and no.
type formField struct {
	label, key, placeholder string
	multi, toggle           bool
}

var formFields = []formField{
	{label: "Name", placeholder: "folder/host"},
	{label: "HostName", key: "HostName", placeholder: "10.0.0.1 or host.example.com"},
	{label: "User", key: "User", placeholder: "root"},
	{label: "Port", key: "Port", placeholder: "22"},
	{label: "IdentityFile", key: "IdentityFile", placeholder: "~/.ssh/id_ed25519"},
	{label: "ProxyJump", key: "ProxyJump", placeholder: "bastion"},
	{label: "ForwardAgent", key: "ForwardAgent", toggle: true},
	{label: "RemoteCommand", key: "RemoteCommand", placeholder: "tmux new -A -s main"},
	{label: "LocalForward", key: "LocalForward", placeholder: "8080 localhost:80, 5432 db:5432", multi: true},
	{label: "RemoteForward", key: "RemoteForward", placeholder: "9090 localhost:9090", multi: true},
	{label: "DynamicForward", key: "DynamicForward", placeholder: "1080", multi: true},
	{label: "ForwardX11", key: "ForwardX11", toggle: true},
}

const labelWidth = 16

type formMode int

const (
	addHost formMode = iota
	editHost
	folderSettings
)

// hostForm adds or edits a host, or edits a folder's settings: the
// directives of its "Host folder/*" block, which every host in it inherits.
type hostForm struct {
	mode    formMode
	editing *session.Node // the host or folder being edited
	title   string
	fields  []formField
	inputs  []textinput.Model
	toggles []string // value of each toggle field: "", "yes" or "no"
	// toggleOrig is the text a toggle was filled with ("NO"), written back
	// while the toggle keeps that value.
	toggleOrig map[int]string
	other      textarea.Model
	focus      int // a field index, focusOther or focusAdvanced
	err        string
	// advanced shows the fields past Name, HostName, User and Port.
	advanced bool
	// original holds the values a multi field was filled with, so a field
	// the user did not touch is written back exactly as it was.
	original map[int][]string
	filled   map[int]string
	// otherOrig maps each line the other box was filled with, as the box
	// shows it, to the directive it came from, so untouched lines are
	// written back exactly (the box expands tabs and drops control
	// characters).
	otherOrig map[string][]sshconfig.DirectiveKV
	// after is the host a duplicate goes after, by path; "" otherwise.
	after string
	// deferred are the values ~/.ssh/config gives every host that a copied
	// host left to ssh: written on it when its folder would overrule them.
	deferred []importer.Option
}

func newForm(mode formMode, editing *session.Node) *hostForm {
	f := &hostForm{mode: mode, editing: editing}
	for _, ff := range formFields {
		if mode == folderSettings && (ff.key == "" || ff.key == "HostName") {
			continue
		}
		f.fields = append(f.fields, ff)
	}
	f.toggles = make([]string, len(f.fields))
	f.toggleOrig = map[int]string{}
	f.original, f.filled = map[int][]string{}, map[int]string{}
	f.otherOrig = map[string][]sshconfig.DirectiveKV{}
	for _, ff := range f.fields {
		in := textinput.New()
		in.Prompt = ""
		in.Placeholder = ff.placeholder
		in.SetStyles(inputStyles())
		f.inputs = append(f.inputs, in)
	}
	f.other = textarea.New()
	f.other.ShowLineNumbers = false
	f.other.Prompt = ""
	f.other.Placeholder = "Key Value, one per line (e.g. ServerAliveInterval 30)"
	f.other.SetHeight(3)
	f.other.SetStyles(areaStyles())
	return f
}

func (f *hostForm) focusOther() int    { return len(f.fields) }
func (f *hostForm) focusAdvanced() int { return len(f.fields) + 1 }

// basic reports whether a field is always shown.
func basic(ff formField) bool {
	return ff.key == "" || ff.key == "HostName" || ff.key == "User" || ff.key == "Port"
}

// order lists what tab moves through, top to bottom. The folder form has no
// Advanced row: its fields are what it is for.
func (f *hostForm) order() []int {
	var out []int
	for i, ff := range f.fields {
		if f.mode == folderSettings || basic(ff) {
			out = append(out, i)
		}
	}
	if f.mode != folderSettings {
		out = append(out, f.focusAdvanced())
		if !f.advanced {
			return out
		}
		for i, ff := range f.fields {
			if !basic(ff) {
				out = append(out, i)
			}
		}
	}
	return append(out, f.focusOther())
}

// move steps the focus through order.
func (f *hostForm) move(delta int) {
	o := f.order()
	at := 0
	for i, v := range o {
		if v == f.focus {
			at = i
		}
	}
	f.setFocus(o[((at+delta)%len(o)+len(o))%len(o)])
}

// hasAdvanced reports whether a hidden field holds a value, so the section
// opens instead of hiding it.
func (f *hostForm) hasAdvanced() bool {
	if strings.TrimSpace(f.other.Value()) != "" {
		return true
	}
	for i, ff := range f.fields {
		if !basic(ff) && (strings.TrimSpace(f.inputs[i].Value()) != "" || f.toggles[i] != "") {
			return true
		}
	}
	return false
}

// newHostForm opens the form to add a host in folder, or to edit one.
func newHostForm(editing *session.Node, folder string) *hostForm {
	if editing == nil {
		f := newForm(addHost, nil)
		f.title = "Add host"
		if folder != "" {
			f.inputs[0].SetValue(folder + "/")
		}
		f.setFocus(0)
		return f
	}
	f := newForm(editHost, editing)
	f.title = "Edit " + editing.Path()
	f.inputs[0].SetValue(editing.Path())
	f.fill(editing.Block.Directives())
	f.advanced = f.hasAdvanced()
	f.setFocus(1)
	return f
}

// newCopyForm opens the add form filled from a read-only host, so it can be
// copied into the sessions file. With the user's ssh config at hand, the
// form gets what ssh resolves for the name, as redial import does: the
// settings of the wildcard blocks that match it too, since under a folder
// the name no longer matches them.
func newCopyForm(n *session.Node, user *importer.Config) *hostForm {
	f := newForm(addHost, nil)
	f.title = "Copy " + n.Name + " into redial"
	f.inputs[0].SetValue(n.Name)
	var dirs []sshconfig.DirectiveKV
	if user.HasName(n.Name) {
		c := importer.ForName(user, n.Name)
		dirs = c.Directives()
		f.deferred = c.Deferred
		if c.Conflict != "" {
			f.err = "Check before saving: " + c.Conflict
		}
		// The form adds RequestTTY yes to a RemoteCommand that has none;
		// keep what ssh used instead.
		if c.Get("RemoteCommand") != "" && c.Get("RequestTTY") == "" {
			tty := "auto"
			for _, d := range c.Deferred {
				if strings.EqualFold(d.Key, "RequestTTY") {
					tty = d.Value
				}
			}
			dirs = append(dirs, sshconfig.DirectiveKV{Key: "RequestTTY", Value: tty})
		}
	} else {
		dirs = n.Block.Directives()
		if n.Block.Get("HostName") == "" {
			// ssh used the alias as the host name.
			dirs = append([]sshconfig.DirectiveKV{{Key: "HostName", Value: n.Name}}, dirs...)
		}
	}
	f.fill(dirs)
	f.advanced = f.hasAdvanced()
	f.setFocus(0)
	return f
}

// newDuplicateForm opens the add form filled from host n, with the next free
// name, so a similar host is quick to add.
func newDuplicateForm(n *session.Node, name string) *hostForm {
	f := newForm(addHost, nil)
	f.title = "Duplicate " + n.Path()
	f.after = n.Path()
	f.inputs[0].SetValue(name)
	f.fill(n.Block.Directives())
	f.advanced = f.hasAdvanced()
	f.setFocus(0)
	return f
}

// newFolderForm edits a folder's settings.
func newFolderForm(n *session.Node, current *sshconfig.Block) *hostForm {
	f := newForm(folderSettings, n)
	f.title = "Settings for every host in " + n.Path()
	if current != nil {
		f.fill(current.Directives())
	}
	f.setFocus(0)
	return f
}

func (f *hostForm) index(key string) int {
	for i, ff := range f.fields {
		if strings.EqualFold(ff.key, key) && ff.key != "" {
			return i
		}
	}
	return -1
}

// fill loads directives into the form: known keys into their fields, the
// rest into the other box in order.
func (f *hostForm) fill(dirs []sshconfig.DirectiveKV) {
	// RequestTTY yes is hidden when it is the only RequestTTY next to a
	// RemoteCommand: the form adds it back on save.
	remoteCmd, ttys := false, 0
	for _, d := range dirs {
		if strings.EqualFold(d.Key, "RemoteCommand") {
			remoteCmd = true
		}
		if strings.EqualFold(d.Key, "RequestTTY") {
			ttys++
		}
	}
	var other []string
	var otherDirs []sshconfig.DirectiveKV
	// used: the field holds its key's first value. spilled: an earlier
	// value of the key went to the other box, so later ones go there too;
	// the box is saved after the fields, and ssh takes the first value.
	used, spilled := map[int]bool{}, map[int]bool{}
	for _, d := range dirs {
		i := f.index(d.Key)
		switch {
		case i >= 0 && spilled[i]:
			other = append(other, d.Key+" "+d.Value)
			otherDirs = append(otherDirs, d)
		case i >= 0 && f.fields[i].multi:
			f.original[i] = append(f.original[i], d.Value)
			f.inputs[i].SetValue(strings.Join(f.original[i], ", "))
			f.filled[i] = f.inputs[i].Value()
		case i >= 0 && f.fields[i].toggle && !used[i] && (strings.EqualFold(d.Value, "yes") || strings.EqualFold(d.Value, "no")):
			f.toggles[i] = strings.ToLower(d.Value)
			f.toggleOrig[i] = d.Value
			used[i] = true
		case i >= 0 && !f.fields[i].toggle && !used[i]:
			f.inputs[i].SetValue(d.Value)
			f.original[i] = []string{d.Value}
			f.filled[i] = f.inputs[i].Value()
			used[i] = true
		case remoteCmd && ttys == 1 && strings.EqualFold(d.Key, "RequestTTY") && strings.EqualFold(d.Value, "yes"):
			// Added back on save while RemoteCommand is set.
		default:
			// Unknown key, a second IdentityFile, ForwardAgent with a socket path...
			other = append(other, d.Key+" "+d.Value)
			otherDirs = append(otherDirs, d)
			if i >= 0 && !used[i] {
				spilled[i] = true
			}
		}
	}
	f.other.SetValue(strings.Join(other, "\n"))
	if shown := strings.Split(f.other.Value(), "\n"); len(shown) == len(otherDirs) {
		// Lines that look the same (a tab shown as spaces) keep their own
		// originals, in order.
		for k, line := range shown {
			key := strings.TrimSpace(line)
			f.otherOrig[key] = append(f.otherOrig[key], otherDirs[k])
		}
	}
}

// setFocus focuses a field, focusOther or focusAdvanced, opening the
// Advanced section when the target is in it.
func (f *hostForm) setFocus(i int) {
	if f.mode != folderSettings && (i == f.focusOther() || (i < len(f.fields) && !basic(f.fields[i]))) {
		f.advanced = true
	}
	f.focus = i
	for j := range f.inputs {
		if j == f.focus && !f.fields[j].toggle {
			f.inputs[j].Focus()
			f.inputs[j].CursorEnd()
		} else {
			f.inputs[j].Blur()
		}
	}
	if f.focus == f.focusOther() {
		f.other.Focus()
	} else {
		f.other.Blur()
	}
}

// name returns the full path typed in the form; "" in folder mode.
func (f *hostForm) name() string {
	if f.mode == folderSettings {
		return ""
	}
	return strings.TrimSpace(f.inputs[0].Value())
}

var keyRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*$`)

// directives validates the form and returns its directives in field order,
// then the other box's lines.
func (f *hostForm) directives() ([]sshconfig.DirectiveKV, error) {
	if f.mode != folderSettings {
		if name := f.name(); name == "" || strings.HasSuffix(name, "/") {
			return nil, errors.New("Name: type the host's name after its folder, e.g. work/web-1")
		}
		if err := session.ValidateName(f.name()); err != nil {
			return nil, fmt.Errorf("Name: %v", err)
		}
	}
	var out []sshconfig.DirectiveKV
	hasRemoteCmd := false
	for i, ff := range f.fields {
		if ff.key == "" {
			continue
		}
		if ff.toggle {
			if v := f.toggles[i]; v != "" {
				if strings.EqualFold(f.toggleOrig[i], v) {
					v = f.toggleOrig[i]
				}
				out = append(out, sshconfig.DirectiveKV{Key: ff.key, Value: v})
			}
			continue
		}
		v := strings.TrimSpace(f.inputs[i].Value())
		if orig, ok := f.original[i]; ok && v != "" && v == strings.TrimSpace(f.filled[i]) {
			// Untouched: write each value back exactly as it was, and do
			// not judge it (Port 2222 # note is the user's to keep).
			if ff.key == "RemoteCommand" {
				hasRemoteCmd = true
			}
			for _, val := range orig {
				out = append(out, sshconfig.DirectiveKV{Key: ff.key, Value: val})
			}
			continue
		}
		switch {
		case ff.key == "HostName" && v == "":
			return nil, errors.New("HostName is required")
		case (ff.key == "HostName" || ff.key == "User" || ff.key == "Port" || ff.key == "ProxyJump") && strings.ContainsAny(v, " \t"):
			return nil, fmt.Errorf("%s cannot contain spaces", ff.key)
		case ff.key == "IdentityFile" && strings.ContainsAny(v, " \t") && !strings.HasPrefix(v, `"`):
			// ssh splits an unquoted value at spaces.
			v = `"` + v + `"`
		case ff.key == "Port" && v != "":
			if p, err := strconv.Atoi(v); err != nil || p < 1 || p > 65535 {
				return nil, errors.New("Port must be a number from 1 to 65535")
			}
		}
		if v == "" {
			continue
		}
		if ff.key == "RemoteCommand" {
			hasRemoteCmd = true
		}
		values := []string{v}
		if ff.multi {
			values = splitList(v)
		}
		for _, val := range values {
			out = append(out, sshconfig.DirectiveKV{Key: ff.key, Value: val})
		}
	}
	hasRequestTTY := false
	orig := map[string][]sshconfig.DirectiveKV{}
	for k, q := range f.otherOrig {
		orig[k] = append([]sshconfig.DirectiveKV(nil), q...)
	}
	for n, line := range strings.Split(f.other.Value(), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if q := orig[line]; len(q) > 0 {
			d := q[0]
			orig[line] = q[1:]
			if strings.EqualFold(d.Key, "RequestTTY") {
				hasRequestTTY = true
			}
			out = append(out, d)
			continue
		}
		end := strings.IndexAny(line, " \t=")
		if end < 0 {
			return nil, fmt.Errorf("other directives, line %d: %q has no value", n+1, line)
		}
		key := line[:end]
		val := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line[end:]), "="))
		switch {
		case !keyRe.MatchString(key):
			return nil, fmt.Errorf("other directives, line %d: %q is not a directive name", n+1, key)
		case strings.EqualFold(key, "Host") || strings.EqualFold(key, "Match"):
			return nil, fmt.Errorf("other directives, line %d: %s cannot be used here", n+1, key)
		case val == "":
			return nil, fmt.Errorf("other directives, line %d: %s has no value", n+1, key)
		}
		if strings.EqualFold(key, "RequestTTY") {
			hasRequestTTY = true
		}
		out = append(out, sshconfig.DirectiveKV{Key: key, Value: val})
	}
	if hasRemoteCmd && !hasRequestTTY {
		// An interactive remote command needs a terminal.
		out = append(out, sshconfig.DirectiveKV{Key: "RequestTTY", Value: "yes"})
	}
	return out, nil
}

func (f *hostForm) update(m *Model, msg tea.Msg) tea.Cmd {
	if k, ok := msg.(tea.KeyPressMsg); ok {
		inOther := f.focus == f.focusOther()
		if f.focus == f.focusAdvanced() {
			switch k.String() {
			case "enter", "space", "right", "left", "l", "h":
				f.advanced = !f.advanced
				return nil
			}
		}
		onToggle := f.focus < len(f.fields) && f.fields[f.focus].toggle
		switch k.String() {
		case "esc":
			m.overlay = nil
			return nil
		case "ctrl+s":
			return f.submit(m)
		case "enter":
			if !inOther {
				return f.submit(m)
			}
		case "tab":
			f.move(1)
			return nil
		case "shift+tab":
			f.move(-1)
			return nil
		case "down":
			if !inOther {
				f.move(1)
				return nil
			}
		case "up":
			if !inOther {
				f.move(-1)
				return nil
			}
		}
		if onToggle {
			order := []string{"", "yes", "no"}
			cur := 0
			for i, v := range order {
				if v == f.toggles[f.focus] {
					cur = i
				}
			}
			switch k.String() {
			case "space", "right", "l":
				f.toggles[f.focus] = order[(cur+1)%3]
			case "left", "h":
				f.toggles[f.focus] = order[(cur+2)%3]
			case "y":
				f.toggles[f.focus] = "yes"
			case "n":
				f.toggles[f.focus] = "no"
			case "backspace", "delete":
				f.toggles[f.focus] = ""
			}
			return nil
		}
	}
	var cmd tea.Cmd
	switch {
	case f.focus == f.focusOther():
		f.other, cmd = f.other.Update(msg)
	case f.focus < len(f.fields):
		f.inputs[f.focus], cmd = f.inputs[f.focus].Update(msg)
	}
	return cmd
}

func (f *hostForm) submit(m *Model) tea.Cmd {
	dirs, err := f.directives()
	if err != nil {
		f.err = err.Error()
		return nil
	}
	switch f.mode {
	case folderSettings:
		path := f.editing.Path()
		folder := m.s.Find(path)
		if folder == nil {
			f.err = "the folder is gone"
			return nil
		}
		if err := m.s.SetFolderSettings(folder, dirs); err != nil {
			f.err = err.Error()
			return nil
		}
		m.overlay = nil
		m.saved(path, "Saved settings for "+path)
	case editHost:
		n, err := m.s.EditHost(f.editing, f.name(), dirs)
		if err != nil {
			f.err = err.Error()
			return nil
		}
		m.overlay = nil
		m.saved(n.Path(), "Saved "+n.Path())
	default:
		var after *session.Node
		if f.after != "" {
			after = m.s.Find(f.after)
		}
		dirs = keepDeferred(dirs, f.deferred, m.s.InheritedAt(f.name()))
		n, err := m.s.AddHostAfter(f.name(), dirs, after)
		if err != nil {
			f.err = err.Error()
			return nil
		}
		m.overlay = nil
		m.saved(n.Path(), "Added "+n.Path())
	}
	return nil
}

func (f *hostForm) view(w, h int) string {
	boxW := min(78, w-2)
	inner := boxW - 4
	fieldW := inner - labelWidth
	var lines []string
	focusLine := 0
	if f.mode == folderSettings {
		lines = append(lines, stDim.Render(ansi.Truncate("Every host in this folder gets these unless it sets its own.", inner, "…")), "")
	}
	for _, item := range f.order() {
		switch {
		case item == f.focusAdvanced():
			if item == f.focus {
				focusLine = len(lines) + 1
			}
			icon, st := "▸", stDim
			if f.advanced {
				icon = "▾"
			}
			if item == f.focus {
				st = stKey
			}
			row := st.Render(icon + " Advanced")
			if !f.advanced {
				row += stFaint.Render("   IdentityFile, ProxyJump, ForwardAgent, forwards, more")
			}
			lines = append(lines, "", row)
		case item == f.focusOther():
			label := stDim.Render("Other directives")
			if item == f.focus {
				label = stKey.Render("Other directives")
			}
			lines = append(lines, "", label)
			f.other.SetWidth(inner)
			lines = append(lines, strings.Split(f.other.View(), "\n")...)
			if item == f.focus {
				focusLine = len(lines) - 1
			}
		default:
			ff := f.fields[item]
			label := stDim.Render(ff.label)
			if item == f.focus {
				label = stKey.Render(ff.label)
				focusLine = len(lines)
			}
			var value string
			if ff.toggle {
				value = toggleView(f.toggles[item], item == f.focus)
			} else {
				in := f.inputs[item]
				in.SetWidth(fieldW - 1)
				value = in.View()
			}
			lines = append(lines, pad(label, labelWidth)+value)
		}
	}

	// The footer always shows; the fields scroll when the screen is short.
	var footer []string
	if f.err != "" {
		footer = errorLines(f.err, inner)
	} else {
		footer = []string{hints(inner, [][2]string{{"tab", "next"}, {"⏎", "save"}, {"esc", "cancel"}})}
	}
	room := h - 3 - len(footer) // borders, blank line, footer
	if room < 3 {
		room = 3
	}
	if len(lines) > room {
		start := focusLine - room/2
		start = max(0, min(start, len(lines)-room))
		lines = lines[start : start+room]
	}
	lines = append(lines, "")
	lines = append(lines, footer...)
	return box(f.title, lines, boxW)
}

// splitList splits a comma-separated field, leaving commas inside quotes
// alone: LocalForward 9000 "/tmp/a,b.sock" is one value.
func splitList(v string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	flush := func() {
		if p := strings.TrimSpace(cur.String()); p != "" {
			out = append(out, p)
		}
		cur.Reset()
	}
	for _, r := range v {
		switch {
		case quote == 0 && (r == '"' || r == '\''):
			quote = r
		case r == quote:
			quote = 0
		case quote == 0 && r == ',':
			flush()
			continue
		}
		cur.WriteRune(r)
	}
	flush()
	return out
}

func toggleView(v string, focused bool) string {
	show := map[string]string{"": "default", "yes": "yes", "no": "no"}[v]
	st := stText
	if v == "" {
		st = stFaint
	}
	if focused {
		return stKey.Render("‹ ") + st.Render(show) + stKey.Render(" ›") + stFaint.Render("   space to change")
	}
	return "  " + st.Render(show)
}

// ---- shared pieces ----

func inputStyles() textinput.Styles {
	s := textinput.DefaultDarkStyles()
	s.Focused.Text = stText
	s.Blurred.Text = stText
	s.Focused.Placeholder = stFaint
	s.Blurred.Placeholder = stFaint
	return s
}

func areaStyles() textarea.Styles {
	s := textarea.DefaultStyles(true)
	for _, st := range []*textarea.StyleState{&s.Focused, &s.Blurred} {
		st.Base = lipgloss.NewStyle()
		st.Text = stText
		st.Placeholder = stFaint
		st.CursorLine = lipgloss.NewStyle()
		st.EndOfBuffer = stFaint
	}
	return s
}

// box draws lines in a rounded border with a title, width w.
func box(title string, lines []string, w int) string {
	inner := w - 4
	for i, l := range lines {
		lines[i] = pad(l, inner)
	}
	body := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colAccent).
		Padding(0, 1).
		Width(w).
		Render(strings.Join(lines, "\n"))
	// Put the title into the top border.
	rows := strings.Split(body, "\n")
	t := " " + title + " "
	if ansi.StringWidth(t) < w-4 {
		top := lipgloss.NewStyle().Foreground(colAccent).Render("╭─") + stTitle.Render(t) +
			lipgloss.NewStyle().Foreground(colAccent).Render(strings.Repeat("─", w-3-ansi.StringWidth(t))+"╮")
		rows[0] = top
	}
	return strings.Join(rows, "\n")
}

func hints(w int, hs [][2]string) string {
	var parts []string
	for _, h := range hs {
		parts = append(parts, stKey.Render(h[0])+" "+stDim.Render(h[1]))
	}
	return ansi.Truncate(strings.Join(parts, "   "), w, "")
}

// keepDeferred adds the values ~/.ssh/config gives every host that the
// folder defaults would overrule, unless the form sets them itself: a
// copied host then connects as it did.
func keepDeferred(dirs []sshconfig.DirectiveKV, deferred []importer.Option, inherited []sshconfig.DirectiveKV) []sshconfig.DirectiveKV {
	sets := func(list []sshconfig.DirectiveKV, key string) bool {
		for _, d := range list {
			if importer.Slot(d.Key) == importer.Slot(key) {
				return true
			}
		}
		return false
	}
	for _, d := range deferred {
		if sets(inherited, d.Key) && !sets(dirs, d.Key) {
			dirs = append(dirs, d.DirectiveKV)
		}
	}
	return dirs
}
