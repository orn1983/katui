package katui

import (
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type protoScalarEdit struct {
	title   string
	field   protoreflect.FieldDescriptor
	initial protoreflect.Value
	save    func(protoreflect.Value)
}

func (e *protoScalarEdit) text() string {
	if !e.initial.IsValid() {
		return ""
	}
	return protoScalarText(e.field, e.initial)
}

type protoInlineValue struct {
	*tview.InputField
	table    *tview.Table
	row      int
	edit     *protoScalarEdit
	original string
}

func (v *protoInlineValue) Draw(screen tcell.Screen) {
	x, y, width := v.table.GetCell(v.row, 2).GetLastPosition()
	row, column := v.table.CellAt(x, y)
	if row != v.row || column != 2 || width < 4 {
		// A narrow viewport may clip or hide the value column.
		left, top, w, h := v.table.GetInnerRect()
		if h <= 0 {
			return
		}
		x, y, width = left, top+h-1, w
	}
	if width > 0 {
		v.SetRect(x, y, width, 1)
		v.InputField.Draw(screen)
	}
}

func (p *protoFieldTable) attachInline(d *dialog) {
	p.dialog = d
	d.root.SetMouseCapture(func(action tview.MouseAction, event *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		if p.inline != nil && !p.inline.InRect(event.Position()) {
			switch action {
			case tview.MouseLeftDown, tview.MouseLeftClick, tview.MouseScrollUp, tview.MouseScrollDown:
				if !p.leaveInline() {
					return tview.MouseConsumed, nil
				}
			}
		}
		return action, event
	})
}

func (p *protoFieldTable) editInline(row int) bool {
	if p.disabled || p.dialog == nil || row <= 0 || row > len(p.rows) || p.rows[row-1].scalar == nil {
		return false
	}
	if !p.leaveInline() {
		return true
	}
	edit := p.rows[row-1].scalar
	p.table.Select(row, 0)
	text := edit.text()
	if strings.ContainsAny(text, "\n\r") {
		p.open(row)
		return true
	}
	input := tview.NewInputField().SetText(text)
	input.SetAcceptanceFunc(func(text string, _ rune) bool {
		if strings.ContainsAny(text, "\n\r") {
			p.dialog.say("Use the full field editor for multiline values.")
			return false
		}
		return true
	})
	p.inline = &protoInlineValue{InputField: input, table: p.table, row: row, edit: edit, original: text}
	input.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter {
			p.finishInline(true)
		}
	})
	p.root.AddPage("inline", p.inline, false, true)
	p.u.app.SetFocus(input)
	p.dialog.say("Enter saves the value · Tab saves and moves · Esc cancels the edit")
	return true
}

func (p *protoFieldTable) leaveInline() bool {
	return p.inline == nil || p.finishInline(p.inline.GetText() != p.inline.original)
}

func (p *protoFieldTable) finishInline(save bool) bool {
	if p.inline == nil {
		return true
	}
	input := p.inline
	var value protoreflect.Value
	if save {
		var err error
		value, err = parseProtoScalar(input.edit.field, input.GetText())
		if err != nil {
			p.dialog.say(err.Error())
			p.u.app.SetFocus(input.InputField)
			return false
		}
	}
	focused := input.HasFocus()
	p.inline = nil
	p.root.RemovePage("inline")
	if focused {
		p.u.app.SetFocus(p.table)
	}
	p.dialog.say(p.hint)
	if save {
		input.edit.save(value)
	}
	return true
}

func (p *protoFieldTable) inlineKeys(event *tcell.EventKey, actions string) bool {
	if p.inline == nil {
		return false
	}
	if k := alt(event); k != 0 {
		if k == 's' {
			p.finishInline(true)
			return true
		}
		if strings.ContainsRune(actions, k) {
			return !p.leaveInline()
		}
	}
	if event.Key() != tcell.KeyTab && event.Key() != tcell.KeyBacktab {
		return false
	}
	row := p.inline.row
	if !p.leaveInline() {
		return true
	}
	step := 1
	if event.Key() == tcell.KeyBacktab {
		step = -1
	}
	for next := row + step; next > 0 && next <= len(p.rows); next += step {
		edit := p.rows[next-1].scalar
		if edit != nil && !strings.ContainsAny(edit.text(), "\n\r") {
			return p.editInline(next)
		}
	}
	return false
}

func (p *protoFieldTable) openDialog(title, hint string) *dialog {
	d := p.u.dialog(title, p.root, p.table)
	p.hint = hint
	d.say(hint)
	p.attachInline(d)
	d.keymap(func(event *tcell.EventKey) bool { return p.inlineKeys(event, "") })
	d.cancel = func() {
		if p.inline != nil {
			p.finishInline(false)
			return
		}
		d.close()
	}
	return d
}
