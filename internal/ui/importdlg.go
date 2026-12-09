package ui

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/taypo/redial/internal/importer"
)

// startImport asks which file to import from.
func (m *Model) startImport() {
	if m.home == "" {
		m.fail("Cannot import: no home directory")
		return
	}
	sources := []string{"~/.ssh/config", "~/.ssh/known_hosts"}
	m.overlay = &pickerDialog{title: "Import hosts from", items: sources, onPick: func(m *Model, i int) tea.Cmd {
		m.openImport(i == 1)
		return nil
	}}
}

// openImport reads the source and opens the host picker.
func (m *Model) openImport(knownHosts bool) {
	user, err := importer.LoadConfig(filepath.Join(m.home, ".ssh", "config"), m.home)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.fail("Cannot read ~/.ssh/config: " + importer.Printable(err.Error()))
		return
	}
	if user != nil {
		// Hosts of the sessions file, when ~/.ssh/config includes it, are
		// redial's own already.
		user.SkipFile(m.s.Path)
	}
	var cands []importer.Candidate
	var notes []string
	source := "~/.ssh/config"
	if knownHosts {
		source = "~/.ssh/known_hosts"
		k, err := importer.LoadKnownHosts(filepath.Join(m.home, ".ssh", "known_hosts"))
		if err != nil {
			m.fail("Cannot read " + source + ": " + importer.Printable(err.Error()))
			return
		}
		cands = importer.FromKnownHosts(k, user, m.home)
		for _, s := range k.SkipSummary() {
			notes = append(notes, "Skipped "+s)
		}
	} else {
		if user == nil {
			m.fail("There is no ~/.ssh/config to import")
			return
		}
		cands = importer.FromConfig(user, true, user)
	}
	if user != nil {
		notes = append(notes, user.Problems...)
	}
	if len(cands) == 0 {
		msg := "No hosts to import in " + source
		if len(notes) > 0 {
			msg += " (" + importer.Printable(strings.Join(notes, "; ")) + ")"
		}
		m.fail(msg)
		return
	}
	// known_hosts lists every address ever reached, often hundreds: start
	// with none ticked there, and filter then tick with ctrl+a.
	d := newImportDialog(m, source, cands, notes, !knownHosts)
	d.user = user
	d.replan(m)
	m.overlay = d
}

// importDialog picks the hosts to import and the folder they go to.
type importDialog struct {
	source  string
	cands   []importer.Candidate
	notes   []string
	folder  textinput.Model
	filter  textinput.Model
	onFold  bool // the folder input has the keys
	items   []importer.Item
	ticked  map[string]bool // by candidate name
	user    *importer.Config
	visible []int // indexes into items
	cursor  int   // index into visible
	err     string
}

func newImportDialog(m *Model, source string, cands []importer.Candidate, notes []string, tick bool) *importDialog {
	d := &importDialog{source: source, cands: cands, notes: notes, ticked: map[string]bool{}}
	d.folder = textinput.New()
	d.folder.Prompt = ""
	d.folder.SetStyles(inputStyles())
	d.folder.SetValue("imported")
	d.filter = textinput.New()
	d.filter.Prompt = ""
	d.filter.Placeholder = "type to filter"
	d.filter.SetStyles(inputStyles())
	d.filter.Focus()
	for _, c := range cands {
		d.ticked[c.Name] = tick && !c.JumpUnresolved
	}
	d.replan(m)
	return d
}

// replan works out again what each host would do, for the folder typed
// and the hosts ticked: only those take a name or an address.
func (d *importDialog) replan(m *Model) {
	d.items = importer.Plan(m.s, d.cands, importer.Options{Into: d.folder.Value(), UserConfig: d.user,
		Claim: func(name string) bool { return d.ticked[name] }})
	d.refilter()
}

func (d *importDialog) refilter() {
	q := strings.ToLower(strings.TrimSpace(d.filter.Value()))
	d.visible = d.visible[:0]
	for i, it := range d.items {
		if q == "" || strings.Contains(strings.ToLower(it.Name+" "+it.Get("HostName")), q) {
			d.visible = append(d.visible, i)
		}
	}
	d.cursor = max(0, min(d.cursor, len(d.visible)-1))
}

// chosen returns the items that will be added.
func (d *importDialog) chosen() []importer.Item {
	var out []importer.Item
	for _, it := range d.items {
		if it.Action == importer.Add && d.ticked[it.Name] {
			out = append(out, it)
		}
	}
	return out
}

func (d *importDialog) update(m *Model, msg tea.Msg) tea.Cmd {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		// A paste and the like go to the field that has the keys.
		return d.edit(m, msg)
	}
	d.err = ""
	switch k.String() {
	case "esc":
		m.overlay = nil
		return nil
	case "tab", "shift+tab":
		d.onFold = !d.onFold
		if d.onFold {
			d.filter.Blur()
			return d.folder.Focus()
		}
		d.folder.Blur()
		return d.filter.Focus()
	case "up", "ctrl+p":
		d.cursor = max(0, d.cursor-1)
		return nil
	case "down", "ctrl+n":
		d.cursor = min(len(d.visible)-1, d.cursor+1)
		return nil
	case "space":
		if !d.onFold {
			if len(d.visible) > 0 {
				it := d.items[d.visible[d.cursor]]
				if it.Action == importer.Add {
					d.ticked[it.Name] = !d.ticked[it.Name]
					d.replan(m)
				}
			}
			return nil
		}
	case "ctrl+a":
		// Tick every host shown; with all of them ticked, untick every
		// one shown, those waiting behind a duplicate too.
		all := true
		for _, i := range d.visible {
			if it := d.items[i]; it.Action == importer.Add && !d.ticked[it.Name] {
				all = false
			}
		}
		for _, i := range d.visible {
			if it := d.items[i]; all || it.Action == importer.Add {
				d.ticked[it.Name] = !all
			}
		}
		d.replan(m)
		return nil
	case "enter":
		d.confirm(m)
		return nil
	}
	return d.edit(m, msg)
}

// edit passes msg to the focused field and works out what changed.
func (d *importDialog) edit(m *Model, msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	if d.onFold {
		before := d.folder.Value()
		d.folder, cmd = d.folder.Update(msg)
		if d.folder.Value() != before {
			d.replan(m)
		}
		return cmd
	}
	before := d.filter.Value()
	d.filter, cmd = d.filter.Update(msg)
	if d.filter.Value() != before {
		d.cursor = 0
		d.refilter()
	}
	return cmd
}

// confirm checks the ticked hosts with ssh and asks before importing them.
func (d *importDialog) confirm(m *Model) {
	items := d.chosen()
	if len(items) == 0 {
		d.err = "No host is ticked; space ticks one"
		return
	}
	// Check with ssh what is ticked; a host turned down frees its name and
	// address for one waiting behind it.
	var ticked []importer.Candidate
	for _, c := range d.cands {
		if d.ticked[c.Name] {
			ticked = append(ticked, c)
		}
	}
	checked, unchecked := importer.PlanVerified(m.s, ticked, importer.Options{Into: d.folder.Value(), UserConfig: d.user})
	var refused []string
	items = nil
	for _, it := range checked {
		switch it.Action {
		case importer.Add:
			items = append(items, it)
		case importer.Invalid:
			refused = append(refused, importer.Printable(it.Path)+": "+it.Reason)
		}
	}
	if len(items) == 0 {
		d.err = "None can be imported as it connects now: " + strings.Join(refused, "; ")
		return
	}
	into := strings.Trim(strings.TrimSpace(d.folder.Value()), "/")
	where := "the top level"
	if into != "" {
		where = importer.Printable(into) + "/"
	}
	msg := []string{fmt.Sprintf("Import %s from %s into %s?", plural(len(items), "host"), d.source, where)}
	if left := len(d.items) - len(items); left > 0 {
		msg = append(msg, fmt.Sprintf("%d not imported (unticked, already there or skipped).", left))
	}
	for _, r := range refused {
		msg = append(msg, "Skipped "+r)
	}
	if unchecked > 0 {
		msg = append(msg, fmt.Sprintf("%s not checked with ssh -G (no ssh, or a config it could run something from).", plural(unchecked, "host")))
	}
	m.overlay = &confirmDialog{title: "Import", message: msg,
		onYes: func(m *Model) error {
			n, err := importer.Apply(m.s, items)
			if err != nil {
				return err
			}
			m.saved(items[0].Path, fmt.Sprintf("Imported %s into %s", plural(n, "host"), where))
			return nil
		},
		onNo: func(m *Model) { m.overlay = d },
	}
}

func (d *importDialog) view(w, h int) string {
	boxW := min(96, w-2)
	inner := boxW - 4
	d.folder.SetWidth(inner - 10)
	d.filter.SetWidth(inner - 10)
	label := func(s string, focus bool) string {
		if focus {
			return stKey.Render(pad(s, 8))
		}
		return stDim.Render(pad(s, 8))
	}
	lines := []string{
		label("Folder", d.onFold) + "  " + d.folder.View(),
		label("Filter", !d.onFold) + "  " + d.filter.View(),
		"",
	}
	var foot []string
	for _, n := range d.notes {
		for _, l := range wrapText(importer.Printable(n), inner) {
			foot = append(foot, stDim.Render(l))
		}
	}
	foot = append(foot, "")
	if d.err != "" {
		foot = append(foot, errorLines(d.err, inner)...)
	} else {
		foot = append(foot, hints(inner, [][2]string{{"space", "tick"}, {"ctrl+a", "all shown"}, {"tab", "folder"}, {"⏎", "import"}, {"esc", "cancel"}}))
	}
	count := stDim.Render(fmt.Sprintf("%d ticked of %d", len(d.chosen()), len(d.items)))
	// Rows that fit: the box border takes 2 lines, the count 1.
	room := max(1, h-2-len(lines)-len(foot)-1)
	if len(d.visible) == 0 {
		lines = append(lines, stDim.Render("  No host matches."))
	}
	start := min(max(0, d.cursor-room+1), max(0, len(d.visible)-room))
	nameW := 0
	for _, i := range d.visible {
		nameW = max(nameW, len(importer.Printable(d.items[i].Path)))
	}
	nameW = min(nameW, inner/2)
	for j := start; j < min(len(d.visible), start+room); j++ {
		it := d.items[d.visible[j]]
		mark := "[ ]"
		if it.Action != importer.Add {
			mark = " - "
		} else if d.ticked[it.Name] {
			mark = "[x]"
		}
		detail := it.Reason
		if it.Action == importer.Add {
			detail = it.Address()
			if len(it.Warnings) > 0 {
				detail += "  ⚠ " + it.Warnings[0]
			}
		}
		l := " " + mark + " " + pad(ansi.Truncate(importer.Printable(it.Path), nameW, "…"), nameW) + "  " + importer.Printable(detail)
		l = ansi.Truncate(l, inner, "…")
		switch {
		case j == d.cursor:
			lines = append(lines, stSelected.Render(pad(l, inner)))
		case it.Action != importer.Add:
			lines = append(lines, stDim.Render(l))
		default:
			lines = append(lines, stText.Render(l))
		}
	}
	lines = append(lines, count)
	lines = append(lines, foot...)
	return box("Import from "+d.source, lines, boxW)
}
