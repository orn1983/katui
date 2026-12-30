package katui

import (
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/orn1983/katui/internal/topicconfig"
	"github.com/rivo/tview"
)

// Prefer an exact key or the first prefix over substring and example matches.
// Row zero is the header and remains unselected when there are no results.
func topicSettingRow(names []string, query string) int {
	query = strings.ToLower(query)
	prefix := 0
	for i, name := range names {
		name = strings.ToLower(name)
		if name == query {
			return i + 1
		}
		if prefix == 0 && strings.HasPrefix(name, query) {
			prefix = i + 1
		}
	}
	if prefix != 0 {
		return prefix
	}
	return min(1, len(names))
}

// Browsing suggestions leaves the draft untouched until the user chooses a key.
func (d *dialog) topicSettingPicker(body *tview.Flex, form *tview.Form, key, value *tview.InputField) {
	updateHelp := topicSettingHelp(body, key, value, func() bool { return true })
	changed := func(string) {
		d.say("")
		updateHelp()
	}
	key.SetChangedFunc(changed)
	value.SetChangedFunc(changed)
	updateHelp()

	filter := tview.NewInputField().SetLabel(buttonLabel("Filter settings", "Alt+F") + " ").
		SetPlaceholder("Name, description or example")
	table := newRowTable(1).SetEvaluateAllRows(true)
	table.SetBorder(true).SetTitle(" " + buttonLabel("Common settings", "Alt+B") + " · " + keyHint("Enter") + " to choose ")
	body.AddItem(filter, 1, 0, false).AddItem(table, 0, 1, false)
	d.focusables = []tview.Primitive{form, filter, table}
	var visible []string
	describe := func() {
		row, _ := table.GetSelection()
		if row > 0 && row <= len(visible) {
			d.say(topicconfig.Lookup(visible[row-1]).Help)
		} else {
			d.say("No matches. Change the filter or use Alt+K to enter a custom key.")
		}
	}
	filter.SetFocusFunc(describe)
	table.SetFocusFunc(describe)
	table.SetSelectionChangedFunc(func(int, int) { describe() })
	draw := func(query string) {
		query = strings.TrimSpace(query)
		visible = nil
		table.Clear().SetCell(0, 0, tableCell("Setting", 0).SetSelectable(false)).
			SetCell(0, 1, tableCell("Examples", 0).SetExpansion(1).SetSelectable(false))
		for _, hint := range topicconfig.Settings {
			examples := strings.Join(hint.Examples, "  ")
			if !has(hint.Name+" "+hint.Help+" "+examples, query) {
				continue
			}
			visible = append(visible, hint.Name)
			row := len(visible)
			table.SetCell(row, 0, tableCell(hint.Name, 0)).
				SetCell(row, 1, tableCell(examples, 0))
		}
		if query == "" {
			query = key.GetText()
		}
		table.SetSelectable(len(visible) > 0, false).Select(topicSettingRow(visible, query), 0).SetOffset(0, 0)
	}
	draw("")
	filter.SetChangedFunc(draw)
	table.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey { return d.u.viewerKeys(e, table, nil) })
	table.SetSelectedFunc(func(row, _ int) {
		if row < 1 || row > len(visible) {
			return
		}
		name := visible[row-1]
		if key.GetText() != name {
			key.SetText(name)
			value.SetText("")
		}
		d.say("")
		focusForm(d.u, form, 1)
	})
	d.keymap(func(e *tcell.EventKey) bool {
		if filter.HasFocus() && (e.Key() == tcell.KeyEnter || e.Key() == tcell.KeyDown) {
			if len(visible) > 0 {
				d.u.app.SetFocus(table)
			}
			return true
		}
		if table.HasFocus() && shortcutRune(e) == '/' {
			d.u.app.SetFocus(filter)
			return true
		}
		switch alt(e) {
		case 'k':
			focusForm(d.u, form, 0)
		case 'v':
			focusForm(d.u, form, 1)
		case 'e':
			d.u.topicValueExamples(key.GetText(), func(example string) {
				value.SetText(example)
				focusForm(d.u, form, 1)
			})
		case 'f':
			d.u.app.SetFocus(filter)
		case 'b':
			d.u.app.SetFocus(table)
		default:
			return false
		}
		return true
	})
}

func (u *ui) topicValueExamples(key string, choose func(string)) {
	hint := topicconfig.Lookup(strings.TrimSpace(key))
	if len(hint.Examples) == 0 {
		return
	}
	list := u.newList().ShowSecondaryText(false).SetHighlightFullLine(true)
	d := u.newDialog("Example values · "+hint.Name, list)
	use := func(example string) {
		d.close()
		choose(example)
	}
	for _, example := range hint.Examples {
		label := example
		if raw, err := topicconfig.Parse(hint.Name, example); err == nil && topicconfig.Human(hint.Name, raw) != "" {
			label = topicconfig.Describe(hint.Name, raw)
		}
		list.AddItem(tview.Escape(label), "", 0, func() { use(example) })
	}
	d.say(hint.Help)
	d.button("Use value", "Enter", func() { use(hint.Examples[list.GetCurrentItem()]) })
	d.button("Cancel", "Esc", d.close)
	d.root.SetBorderPadding(1, 1, 1, 1)
	u.showDialog(d, fieldFormatFrame{d.root, list}, list)
}

// Both topic editors show the same examples and the exact value Kafka receives.
func topicSettingHelp(content *tview.Flex, key, value *tview.InputField, enabled func() bool) func() {
	help := tview.NewTextView().SetWordWrap(true).SetDynamicColors(true)
	content.AddItem(help, 0, 0, false)
	return func() {
		k := strings.TrimSpace(key.GetText())
		if !enabled() || k == "" {
			content.ResizeItem(help, 0, 0)
			return
		}
		var lines []string
		if hint := topicconfig.Lookup(k); hint.Name != "" {
			lines = append(lines, tview.Escape(hint.Help), buttonLabel("Examples", "Alt+E")+"  "+tview.Escape(strings.Join(hint.Examples, " · ")))
		}
		var units, preview string
		switch {
		case strings.HasSuffix(k, ".ms"):
			units = "Units  ms s m h d w mo   ·   1mo = 30d   ·   e.g. 1.2d, 6.5w, 1h30m"
			preview = "Enter a duration or a whole number of milliseconds."
		case strings.HasSuffix(k, ".bytes"):
			units = "Units  B KiB MiB GiB TiB PiB EiB   ·   kB MB GB TB PB EB"
			preview = "Enter a size such as 1.5GiB or a whole number of bytes."
		}
		if units != "" {
			if input := strings.TrimSpace(value.GetText()); input != "" {
				raw, err := topicconfig.Parse(k, input)
				if err != nil {
					preview = err.Error()
				} else {
					preview = topicconfig.Describe(k, raw)
				}
			}
			lines = append(lines, units, tview.Escape(safe(preview, false)))
		}
		help.SetText(strings.Join(lines, "\n"))
		// Leave room for the description to wrap in a narrow terminal.
		rows := len(lines)
		if rows > 0 {
			rows++
		}
		content.ResizeItem(help, rows, 0)
	}
}
