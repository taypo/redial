package ui

import (
	"fmt"
	"os"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/taypo/redial/internal/session"
	"github.com/taypo/redial/internal/sshconfig"
)

var (
	colAccent  = lipgloss.Color("#a78bfa")
	colSelBg   = lipgloss.Color("#4c1d95")
	colSelFg   = lipgloss.Color("#f5f3ff")
	colFolder  = lipgloss.Color("#60a5fa")
	colDim     = lipgloss.Color("#6b7280")
	colFaint   = lipgloss.Color("#374151")
	colText    = lipgloss.Color("#e5e7eb")
	colError   = lipgloss.Color("#f87171")
	colOK      = lipgloss.Color("#34d399")
	colMatch   = lipgloss.Color("#fbbf24")
	colReadTag = lipgloss.Color("#9ca3af")

	stBadge  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#1e1b4b")).Background(colAccent).Padding(0, 1)
	stDim    = lipgloss.NewStyle().Foreground(colDim)
	stFaint  = lipgloss.NewStyle().Foreground(colFaint)
	stText   = lipgloss.NewStyle().Foreground(colText)
	stFolder = lipgloss.NewStyle().Foreground(colFolder).Bold(true)
	stKey    = lipgloss.NewStyle().Foreground(colAccent).Bold(true)
	stErr    = lipgloss.NewStyle().Foreground(colError)
	stOK     = lipgloss.NewStyle().Foreground(colOK)
	stMatch  = lipgloss.NewStyle().Foreground(colMatch).Bold(true)
	stTitle  = lipgloss.NewStyle().Foreground(colText).Bold(true)
	stTag    = lipgloss.NewStyle().Foreground(colReadTag).Italic(true)

	stSelected = lipgloss.NewStyle().Background(colSelBg).Foreground(colSelFg).Bold(true)
)

// bodyHeight is the number of rows for the tree: the screen minus header,
// rule, status and footer.
func (m *Model) bodyHeight() int {
	h := m.height - 4
	if h < 1 {
		return 1
	}
	return h
}

// View implements tea.Model.
func (m *Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.WindowTitle = "redial"
	return v
}

func (m *Model) render() string {
	w := m.width
	var b strings.Builder

	// Header
	hosts := len(m.s.Root.Hosts())
	left := stBadge.Render("redial") + "  " + stDim.Render(plural(hosts, "host"))
	if b := m.syncBadge(); b != "" {
		left += "  " + b
	}
	right := stDim.Render(tildePath(m.s.Path))
	b.WriteString(spread(left, right, w) + "\n")
	b.WriteString(stFaint.Render(strings.Repeat("─", w)) + "\n")

	// Body
	h := m.bodyHeight()
	var body []string
	switch {
	case m.overlay != nil:
		body = strings.Split(lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, m.overlay.view(w, h)), "\n")
	case m.showHelp:
		body = m.helpLines(h)
	case m.searching:
		body = m.searchLines(w, h)
	default:
		body = m.treeBody(w, h)
	}
	for i := 0; i < h; i++ {
		if i < len(body) {
			b.WriteString(ansi.Truncate(body[i], w, ""))
		}
		b.WriteString("\n")
	}

	// Status and footer
	b.WriteString(m.statusLine(w) + "\n")
	b.WriteString(m.footer(w))
	return b.String()
}

func (m *Model) treeBody(w, h int) []string {
	if len(m.rows) == 0 {
		return []string{
			"",
			"  " + stTitle.Render("No hosts yet."),
			"",
			"  " + stText.Render("Press ") + stKey.Render("a") + stText.Render(" to add your first host, ") + stKey.Render("n") + stText.Render(" for a folder."),
			"",
			"  " + stDim.Render("Hosts are kept in "+tildePath(m.s.Path)+", in ssh_config format."),
		}
	}
	treeW := w
	showDetails := w >= 96
	if showDetails {
		treeW = w * 9 / 20
	}
	lines := make([]string, 0, h)
	for i := m.offset; i < len(m.rows) && i < m.offset+h; i++ {
		lines = append(lines, m.treeRow(m.rows[i], i == m.cursor, treeW))
	}
	if !showDetails {
		return lines
	}
	// Every entry must be one line, or the screen layout shifts.
	var details []string
	for _, d := range m.details(w - treeW - 3) {
		details = append(details, strings.Split(d, "\n")...)
	}
	out := make([]string, h)
	sep := stFaint.Render("│")
	for i := 0; i < h; i++ {
		l, r := "", ""
		if i < len(lines) {
			l = lines[i]
		}
		if i < len(details) {
			r = details[i]
		}
		out[i] = pad(l, treeW) + " " + sep + " " + r
	}
	return out
}

func (m *Model) treeRow(r row, selected bool, w int) string {
	n := r.node
	indent := strings.Repeat("  ", r.depth)
	var text string
	var extra string
	if n.IsFolder() {
		icon := "▾"
		if m.st.IsCollapsed(n.Path()) {
			icon = "▸"
		}
		text = icon + " " + n.Name
		if n.ReadOnly {
			extra = "read-only"
		}
	} else {
		text = "  " + n.Name
		// Shown on the selected row too, in the selection's colors.
		extra = m.s.Address(n)
	}

	line := " " + indent + text
	if selected {
		room := w - ansi.StringWidth(line) - 2
		e := ""
		if extra != "" && room > 4 {
			e = truncMiddle(extra, room)
		}
		full := pad(line, w-ansi.StringWidth(e)-1) + e + " "
		return lipgloss.NewStyle().Background(colSelBg).Foreground(colSelFg).Bold(true).Render(ansi.Truncate(full, w, "…"))
	}

	var styled string
	if n.IsFolder() {
		styled = " " + indent + stFolder.Render(text)
	} else {
		styled = " " + indent + stText.Render(text)
	}
	room := w - ansi.StringWidth(line) - 2
	if extra == "" || room < 6 {
		return ansi.Truncate(styled, w, "…")
	}
	e := truncMiddle(extra, room)
	st := stDim
	if n.ReadOnly && n.IsFolder() {
		st = stTag
	}
	return pad(styled, w-ansi.StringWidth(e)-1) + st.Render(e)
}

func (m *Model) details(w int) []string {
	n := m.current()
	if n == nil || w < 20 {
		return nil
	}
	var out []string
	out = append(out, stTitle.Render(n.Name))
	if p := parentPath(n); p != "" {
		out = append(out, stDim.Render(p))
	} else {
		out = append(out, "")
	}
	out = append(out, "")
	if n.IsFolder() {
		hosts := n.Hosts()
		folders := 0
		for _, c := range n.Children {
			if c.IsFolder() {
				folders++
			}
		}
		summary := plural(len(hosts), "host")
		if folders > 0 {
			summary += ", " + plural(folders, "folder")
		}
		out = append(out, stText.Render(summary))
		if b := m.s.FolderSettings(n.Path()); b != nil && !n.ReadOnly {
			out = append(out, "", stDim.Render("Settings for every host in it")+stFaint.Render("  (e to edit)"))
			out = append(out, m.directiveLines(b.Directives(), nil, w)...)
		} else if !n.ReadOnly {
			out = append(out, "", stFaint.Render("e: settings for every host in this folder"))
		}
		if n.ReadOnly {
			out = append(out, "", stTag.Render("From ~/.ssh/config and its Includes."), stTag.Render("Edit them there; redial only connects."))
		}
		return out
	}
	out = append(out, m.directiveLines(n.Block.Directives(), m.s.Inherited(n), w)...)
	out = append(out, "")
	if n.ReadOnly {
		out = append(out, stTag.Render("read-only · from ~/.ssh/config"), stFaint.Render("e: copy it into redial"), "")
	}
	// The short form reads easily and reaches the same place; redial itself
	// passes every setting with -o (see connect.Target.SSH).
	out = append(out, stDim.Render("⏎ connects with"))
	for _, l := range wrap(m.portable(n), w) {
		out = append(out, stText.Render(l))
	}
	out = append(out, "", stFaint.Render("Y copies this command"))
	return out
}

// directiveLines lists a host's own directives, then those it inherits from
// folder settings, marked with where they come from. Inherited values the
// host overrides are left out.
func (m *Model) directiveLines(own []sshconfig.DirectiveKV, inherited []session.Inherited, w int) []string {
	labelW := 0
	for _, d := range own {
		labelW = max(labelW, ansi.StringWidth(d.Key)+2)
	}
	for _, d := range inherited {
		labelW = max(labelW, ansi.StringWidth(d.Key)+2)
	}
	labelW = min(labelW, w/2)
	var out []string
	for _, d := range own {
		label := pad(stDim.Render(ansi.Truncate(d.Key, labelW-2, "…")), labelW)
		out = append(out, label+stText.Render(ansi.Truncate(d.Value, w-labelW, "…")))
	}
	for _, d := range inherited {
		if d.Overridden {
			continue
		}
		from := "  ↳ " + d.From
		label := pad(stDim.Render(ansi.Truncate(d.Key, labelW-2, "…")), labelW)
		room := w - labelW
		val := ansi.Truncate(d.Value, max(room-ansi.StringWidth(from), room/2), "…")
		line := label + stText.Render(val)
		if ansi.StringWidth(val)+ansi.StringWidth(from) <= room {
			line += stTag.Render(from)
		}
		out = append(out, line)
	}
	return out
}

func (m *Model) searchLines(w, h int) []string {
	count := stDim.Render(fmt.Sprintf("%d/%d", len(m.matches), len(m.s.Root.Hosts())))
	lines := []string{" " + spread(m.input.View(), count, w-2), ""}
	if len(m.matches) == 0 {
		return append(lines, "  "+stDim.Render("No match."))
	}
	for i := m.moffset; i < len(m.matches) && len(lines) < h; i++ {
		lines = append(lines, m.matchRow(m.matches[i], i == m.mcursor, w))
	}
	return lines
}

func (m *Model) matchRow(mt match, selected bool, w int) string {
	hit := map[int]bool{}
	for _, i := range mt.indexes {
		hit[i] = true
	}
	base := stText
	if selected {
		base = lipgloss.NewStyle().Background(colSelBg).Foreground(colSelFg).Bold(true)
	}
	hl := stMatch
	if selected {
		hl = stMatch.Background(colSelBg)
	}
	var b strings.Builder
	b.WriteString(base.Render("   "))
	pos := 0
	for _, r := range mt.path {
		if hit[pos] {
			b.WriteString(hl.Render(string(r)))
		} else {
			b.WriteString(base.Render(string(r)))
		}
		pos++
	}
	pos++ // the space between path and host
	host := ""
	if mt.host != "" {
		dim := stDim
		hlDim := stMatch
		if selected {
			dim = dim.Background(colSelBg)
			hlDim = hlDim.Background(colSelBg)
		}
		var hb strings.Builder
		for _, r := range mt.host {
			if hit[pos] {
				hb.WriteString(hlDim.Render(string(r)))
			} else {
				hb.WriteString(dim.Render(string(r)))
			}
			pos++
		}
		host = hb.String()
	}
	left := b.String()
	gap := w - ansi.StringWidth(left) - ansi.StringWidth(host) - 1
	if gap < 1 {
		gap = 1
	}
	line := left + base.Render(strings.Repeat(" ", gap)) + host + base.Render(" ")
	return ansi.Truncate(line, w, "…")
}

func (m *Model) helpLines(h int) []string {
	keys := [][2]string{
		{"⏎", "connect, or open/close a folder"},
		{"↑ ↓  j k", "move"},
		{"← →  h l", "close / open folder"},
		{"/", "search name, folder, user and HostName"},
		{"a  F7", "add host"},
		{"D", "duplicate host (next number, same settings)"},
		{"i", "import hosts from ~/.ssh/config or known_hosts"},
		{"e  F9", "edit host, or folder defaults"},
		{"E", "edit the host block in $EDITOR"},
		{"n  F6", "new folder"},
		{"r", "rename"},
		{"d  F8", "remove"},
		{"K J", "move up / down (also ctrl/alt+↑↓)"},
		{"y", "copy user@host"},
		{"Y", "copy an ssh command that works without redial"},
		{"c  F3", "copy a public key to the host"},
		{"b  F5", "browse files (mc, or sftp)"},
		{"s", "sync now (with redial sync init)"},
		{"q", "quit"},
	}
	lines := []string{"", "  " + stTitle.Render("Keys"), ""}
	for _, k := range keys {
		lines = append(lines, "  "+pad(stKey.Render(k[0]), 12)+stText.Render(k[1]))
	}
	if len(lines)+2 <= h {
		return append(lines, "", "  "+stDim.Render("Any key closes this help."))
	}
	// Too short for all of it: scroll, with the hint always on the last line.
	view := max(1, h-1)
	m.helpOffset = max(0, min(m.helpOffset, len(lines)-view))
	out := append([]string(nil), lines[m.helpOffset:m.helpOffset+view]...)
	return append(out, "  "+stDim.Render("↑↓ scroll · any other key closes this help"))
}

func (m *Model) statusLine(w int) string {
	if m.status == "" {
		return stFaint.Render(strings.Repeat("─", w))
	}
	if m.statusErr {
		return ansi.Truncate(" "+stErr.Render("✗ "+m.status), w, "…")
	}
	return ansi.Truncate(" "+stOK.Render("✓ ")+stDim.Render(m.status), w, "…")
}

func (m *Model) footer(w int) string {
	var hints [][2]string
	if m.searching {
		hints = [][2]string{{"⏎", "connect"}, {"↑↓", "select"}, {"esc", "back"}}
	} else {
		hints = [][2]string{{"⏎", "connect"}, {"/", "search"}, {"a", "add"}, {"e", "edit"}, {"r", "rename"}, {"d", "remove"}, {"n", "folder"}, {"y", "copy"}, {"?", "help"}, {"q", "quit"}}
	}
	// On a narrow terminal, drop the hints help lists anyway, least used
	// first, so help and quit always stay visible.
	drop := []string{"copy", "folder", "rename", "remove", "edit", "add", "select", "back", "search", "connect"}
	for {
		var parts []string
		for _, h := range hints {
			parts = append(parts, stKey.Render(h[0])+" "+stDim.Render(h[1]))
		}
		line := " " + strings.Join(parts, "   ")
		if ansi.StringWidth(line) <= w || len(drop) == 0 {
			return ansi.Truncate(line, w, "")
		}
		hints = slices.DeleteFunc(hints, func(h [2]string) bool { return h[1] == drop[0] })
		drop = drop[1:]
	}
}

// ---- helpers ----

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func parentPath(n *session.Node) string {
	if n.Parent == nil {
		return ""
	}
	return n.Parent.Path()
}

func tildePath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, home+"/") {
		return "~" + p[len(home):]
	}
	return p
}

// truncMiddle shortens plain text s to w columns by cutting its middle, so
// both the start of a host name and its domain and port stay visible.
func truncMiddle(s string, w int) string {
	if ansi.StringWidth(s) <= w {
		return s
	}
	if w <= 1 {
		return ansi.Truncate(s, max(w, 0), "")
	}
	head := w / 2
	tail := w - 1 - head
	r := []rune(s)
	// Take runes from the end while they fit in tail columns.
	start := len(r)
	for used := 0; start > 0; start-- {
		cw := ansi.StringWidth(string(r[start-1]))
		if used+cw > tail {
			break
		}
		used += cw
	}
	end := string(r[start:])
	return ansi.Truncate(s, w-ansi.StringWidth(end)-1, "") + "…" + end
}

// pad fills s with spaces to width w, measuring visible width.
func pad(s string, w int) string {
	if n := ansi.StringWidth(s); n < w {
		return s + strings.Repeat(" ", w-n)
	}
	return ansi.Truncate(s, w, "")
}

// spread puts left and right on one line of width w.
func spread(left, right string, w int) string {
	gap := w - ansi.StringWidth(left) - ansi.StringWidth(right) - 1
	if gap < 1 {
		return ansi.Truncate(left, w, "…")
	}
	return left + strings.Repeat(" ", gap) + right + " "
}

// wrap cuts s into lines of at most w columns, breaking at spaces.
func wrap(s string, w int) []string {
	var out []string
	line := ""
	for _, word := range strings.Fields(s) {
		switch {
		case line == "":
			line = word
		case len(line)+1+len(word) <= w:
			line += " " + word
		default:
			out = append(out, line)
			line = word
		}
		for len(line) > w {
			out = append(out, line[:w])
			line = line[w:]
		}
	}
	if line != "" {
		out = append(out, line)
	}
	return out
}
