package ui

import (
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// overlay is a dialog drawn over the tree that takes the keys while open.
type overlay interface {
	update(m *Model, msg tea.Msg) tea.Cmd
	view(w, h int) string
}

// inputDialog asks for one line of text.
type inputDialog struct {
	title, label string
	input        textinput.Model
	err          string
	onOK         func(m *Model, value string) error
}

func newInputDialog(title, label, value string, onOK func(*Model, string) error) *inputDialog {
	in := textinput.New()
	in.Prompt = ""
	in.SetStyles(inputStyles())
	in.SetValue(value)
	in.CursorEnd()
	in.Focus()
	return &inputDialog{title: title, label: label, input: in, onOK: onOK}
}

func (d *inputDialog) update(m *Model, msg tea.Msg) tea.Cmd {
	if k, ok := msg.(tea.KeyPressMsg); ok {
		switch k.String() {
		case "esc":
			m.overlay = nil
			return nil
		case "enter":
			if err := d.onOK(m, d.input.Value()); err != nil {
				d.err = err.Error()
				return nil
			}
			if m.overlay == overlay(d) {
				m.overlay = nil
			}
			return nil
		}
	}
	var cmd tea.Cmd
	d.input, cmd = d.input.Update(msg)
	return cmd
}

func (d *inputDialog) view(w, h int) string {
	boxW := min(60, w-2)
	inner := boxW - 4
	d.input.SetWidth(inner - 1)
	var lines []string
	for _, l := range wrapText(d.label, inner) {
		lines = append(lines, stDim.Render(l))
	}
	lines = append(lines, d.input.View(), "")
	if d.err != "" {
		lines = append(lines, errorLines(d.err, inner)...)
	} else {
		lines = append(lines, hints(inner, [][2]string{{"⏎", "save"}, {"esc", "cancel"}}))
	}
	return box(d.title, lines, boxW)
}

// confirmDialog asks a yes/no question.
type confirmDialog struct {
	title   string
	message []string
	onYes   func(m *Model) error
	onNo    func(m *Model) // optional
	err     string
}

func (d *confirmDialog) update(m *Model, msg tea.Msg) tea.Cmd {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	switch k.String() {
	case "y", "Y", "enter":
		if err := d.onYes(m); err != nil {
			d.err = err.Error()
			return nil
		}
		if m.overlay == overlay(d) {
			m.overlay = nil
		}
	case "n", "N", "esc", "q":
		m.overlay = nil
		if d.onNo != nil {
			d.onNo(m)
		}
	}
	return nil
}

func (d *confirmDialog) view(w, h int) string {
	boxW := min(60, w-2)
	inner := boxW - 4
	var lines []string
	for _, m := range d.message {
		for _, l := range wrapText(m, inner) {
			lines = append(lines, stText.Render(l))
		}
	}
	lines = append(lines, "")
	if d.err != "" {
		lines = append(lines, errorLines(d.err, inner)...)
	} else {
		lines = append(lines, hints(inner, [][2]string{{"y", "yes"}, {"n", "no"}}))
	}
	return box(d.title, lines, boxW)
}

// pickerDialog picks one item from a list.
type pickerDialog struct {
	title  string
	items  []string
	cursor int
	onPick func(m *Model, i int) tea.Cmd
}

func (d *pickerDialog) update(m *Model, msg tea.Msg) tea.Cmd {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	switch k.String() {
	case "esc", "q":
		m.overlay = nil
	case "up", "k", "ctrl+p":
		if d.cursor > 0 {
			d.cursor--
		}
	case "down", "j", "ctrl+n":
		if d.cursor < len(d.items)-1 {
			d.cursor++
		}
	case "enter":
		m.overlay = nil
		return d.onPick(m, d.cursor)
	}
	return nil
}

func (d *pickerDialog) view(w, h int) string {
	boxW := min(60, w-2)
	inner := boxW - 4
	// Show a window of items around the cursor, so the selection never
	// leaves the screen on a short terminal (box borders and hints take 4).
	visible := max(1, min(len(d.items), h-4))
	start := min(max(0, d.cursor-visible+1), len(d.items)-visible)
	var lines []string
	for i := start; i < start+visible; i++ {
		it := d.items[i]
		l := "  " + ansi.Truncate(it, inner-2, "…")
		if i == d.cursor {
			lines = append(lines, stSelected.Render(pad(l, inner)))
		} else {
			lines = append(lines, stText.Render(l))
		}
	}
	lines = append(lines, "", hints(inner, [][2]string{{"⏎", "choose"}, {"↑↓", "move"}, {"esc", "cancel"}}))
	return box(d.title, lines, boxW)
}

// wrapText breaks s into lines of at most w columns at spaces, keeping its
// leading indentation on every line. Long words are cut. Text in dialogs is
// wrapped, never cut off.
func wrapText(s string, w int) []string {
	indent := s[:len(s)-len(strings.TrimLeft(s, " "))]
	if strings.TrimSpace(s) == "" {
		return []string{""}
	}
	var out []string
	for _, l := range wrap(strings.TrimSpace(s), max(w-len(indent), 1)) {
		out = append(out, indent+l)
	}
	return out
}

// errorLines renders an error message, wrapped to w columns.
func errorLines(msg string, w int) []string {
	var out []string
	for i, l := range wrapText(msg, w-2) {
		prefix := "  "
		if i == 0 {
			prefix = "✗ "
		}
		out = append(out, stErr.Render(prefix+l))
	}
	return out
}
