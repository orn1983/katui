package katui

import (
	"strconv"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func (u *ui) editProduceHeaders(headers *[]produceHeader, update func()) {
	table := newRowTable(1)
	d := u.dialog("Message headers", table, table)
	width := max(12, (u.width-15)/2)
	refresh := func(row int) {
		table.Clear().SetCell(0, 0, tableCell("#", 4).SetSelectable(false)).
			SetCell(0, 1, tableCell("Key", width).SetSelectable(false)).
			SetCell(0, 2, tableCell("Value", width).SetSelectable(false))
		for i, h := range *headers {
			table.SetCell(i+1, 0, tableCell(strconv.Itoa(i+1), 4)).
				SetCell(i+1, 1, tableCell(h.key, width)).
				SetCell(i+1, 2, tableCell(h.value, width))
		}
		table.SetSelectable(len(*headers) > 0, false).Select(min(max(1, row), len(*headers)), 0)
		d.say("Repeated keys are allowed. Headers are sent in list order.")
		if len(*headers) == 0 {
			d.say("No headers. Press n to add one.")
		}
	}
	edit := func(row int) {
		if row < 0 || row > len(*headers) {
			return
		}
		var initial produceHeader
		title := "New message header"
		if row > 0 {
			initial = (*headers)[row-1]
			title = "Edit message header"
		}
		form := tview.NewForm().SetItemPadding(0)
		key := field(form, buttonLabel("Header key", "Alt+K"), initial.key)
		value := field(form, buttonLabel("Header value", "Alt+V"), initial.value)
		editor := u.dialog(title, form, form)
		editor.button("Save", "Alt+S", func() {
			if key.GetText() == "" {
				editor.say("Enter a header key.")
				return
			}
			h := produceHeader{key.GetText(), value.GetText()}
			if row == 0 {
				*headers = append(*headers, h)
				row = len(*headers)
			} else {
				(*headers)[row-1] = h
			}
			editor.close()
			refresh(row)
			update()
		})
		editor.button("Cancel", "Esc", editor.close)
		editor.keymap(func(e *tcell.EventKey) bool {
			switch alt(e) {
			case 'k':
				focusForm(u, form, 0)
			case 'v':
				focusForm(u, form, 1)
			default:
				return false
			}
			return true
		})
	}
	table.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(e, table, nil) })
	table.SetSelectedFunc(func(row, _ int) {
		if row > 0 {
			edit(row)
		}
	})
	d.button("New header", "n", func() { edit(0) })
	d.button("Edit", "e", func() {
		if row, _ := table.GetSelection(); row > 0 {
			edit(row)
		}
	})
	d.button("Remove", "d", func() {
		row, _ := table.GetSelection()
		if row > 0 && row <= len(*headers) {
			*headers = append((*headers)[:row-1], (*headers)[row:]...)
			refresh(row)
			update()
		}
	})
	d.button("Back", "Esc", d.close)
	refresh(1)
}
