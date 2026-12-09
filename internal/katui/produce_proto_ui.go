package katui

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type protoFieldRow struct {
	name, kind, value string
	edit, omit        func()
	scalar            *protoScalarEdit
}

// A message, list, or map presents its entries with the same navigation.
type protoFieldTable struct {
	u        *ui
	root     *tview.Pages
	table    *tview.Table
	dialog   *dialog
	inline   *protoInlineValue
	hint     string
	rows     []protoFieldRow
	read     func() []protoFieldRow
	width    int
	disabled bool
}

func (u *ui) newProtoFieldTable(title string, read func() []protoFieldRow) *protoFieldTable {
	p := &protoFieldTable{u: u, table: newRowTable(1), read: read, width: max(16, u.width-61)}
	p.root = tview.NewPages().AddPage("fields", p.table, true, true)
	p.table.SetBorder(true).SetTitle(" " + tview.Escape(safe(title, false)) + " ")
	p.table.SetSelectedFunc(func(row, _ int) { p.open(row) })
	p.table.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		if shortcutRune(e) == 'd' || e.Key() == tcell.KeyDelete {
			p.omitSelected()
			return nil
		}
		if shortcutRune(e) == 'e' {
			row, _ := p.table.GetSelection()
			p.editInline(row)
			return nil
		}
		return u.viewerKeys(e, p.table, nil)
	})
	return p
}

func (p *protoFieldTable) open(row int) {
	if p.disabled || row <= 0 || row > len(p.rows) {
		return
	}
	field := p.rows[row-1]
	if edit := field.scalar; edit != nil {
		p.u.editProtoScalar(edit.title, edit.field, edit.initial, edit.save)
	} else if field.edit != nil {
		field.edit()
	}
}

func (p *protoFieldTable) draw() {
	cursor, _ := p.table.GetSelection()
	p.rows = p.read()
	p.table.Clear()
	for col, header := range []string{"Field", "Type", "Value"} {
		p.table.SetCell(0, col, tableCell(header, []int{26, 26, p.width}[col]).SetSelectable(false))
	}
	for i, row := range p.rows {
		value := tableCell(row.value, p.width)
		if row.scalar != nil {
			value.SetClickedFunc(func() bool { return p.editInline(i + 1) })
		}
		p.table.SetCell(i+1, 0, tableCell(row.name, 26)).
			SetCell(i+1, 1, tableCell(row.kind, 26)).
			SetCell(i+1, 2, value)
	}
	p.table.SetSelectable(len(p.rows) != 0, false).Select(min(max(1, cursor), len(p.rows)), 0)
}

func (p *protoFieldTable) omitSelected() {
	row, _ := p.table.GetSelection()
	if !p.disabled && row > 0 && row <= len(p.rows) && p.rows[row-1].omit != nil {
		p.rows[row-1].omit()
	}
}

func (u *ui) protoMessageFields(message protoreflect.Message, changed func()) *protoFieldTable {
	var pane *protoFieldTable
	notify := func() {
		pane.draw()
		changed()
	}
	fields := message.Descriptor().Fields()
	pane = u.newProtoFieldTable(string(message.Descriptor().FullName()), func() []protoFieldRow {
		rows := make([]protoFieldRow, 0, fields.Len())
		for i := range fields.Len() {
			f := fields.Get(i)
			kind := protoFieldKind(f)
			if f.Cardinality() == protoreflect.Required {
				kind += " (required)"
			} else if one := f.ContainingOneof(); one != nil && !one.IsSynthetic() {
				kind += " (oneof " + string(one.Name()) + ")"
			}
			line := protoFieldRow{name: string(f.Name()), kind: kind}
			var initial protoreflect.Value
			if message.Has(f) {
				initial = message.Get(f)
				line.value = protoFieldSummary(f, initial)
				line.omit = func() { message.Clear(f); notify() }
			}
			if f.IsList() || f.IsMap() || protoIsMessage(f) {
				line.edit = func() { u.editProtoField(message, f, notify) }
			} else {
				line.scalar = &protoScalarEdit{string(f.FullName()), f, initial, func(v protoreflect.Value) {
					message.Set(f, v)
					notify()
				}}
			}
			rows = append(rows, line)
		}
		return rows
	})
	pane.draw()
	return pane
}

func (u *ui) editProtoField(message protoreflect.Message, field protoreflect.FieldDescriptor, changed func()) {
	title := string(field.FullName())
	switch {
	case field.IsList():
		u.editProtoList(message, field, changed)
	case field.IsMap():
		u.editProtoMap(message, field, changed)
	case protoIsMessage(field):
		child := message.NewField(field).Message()
		var include func()
		if message.Has(field) {
			child = message.Get(field).Message()
		} else {
			include = func() { message.Set(field, protoreflect.ValueOfMessage(child)); changed() }
		}
		u.editProtoMessage(title, child, changed, include)
	}
}

func (u *ui) editProtoMessage(title string, message protoreflect.Message, changed, include func()) {
	pane := u.protoMessageFields(message, func() {
		if include != nil {
			include()
			include = nil
		} else {
			changed()
		}
	})
	d := pane.openDialog("Fields · "+title, "e edits inline · Enter opens a field · d omits it")
	if include != nil {
		d.button("Include", "i", func() {
			if include != nil {
				include()
			}
			d.close()
		})
	}
	d.button("Back", "Esc", d.cancel)
}

func (u *ui) editProtoList(message protoreflect.Message, field protoreflect.FieldDescriptor, changed func()) {
	title := string(field.FullName())
	var pane *protoFieldTable
	notify := func() { pane.draw(); changed() }
	pane = u.newProtoFieldTable(title, func() []protoFieldRow {
		list := message.Get(field).List()
		rows := make([]protoFieldRow, 0, list.Len())
		for i := range list.Len() {
			v := list.Get(i)
			name := strconv.Itoa(i + 1)
			row := protoFieldRow{
				name: name, kind: protoValueKind(field), value: protoValueSummary(field, v),
				omit: func() {
					for next := i + 1; next < list.Len(); next++ {
						list.Set(next-1, list.Get(next))
					}
					list.Truncate(list.Len() - 1)
					notify()
				},
			}
			if protoIsMessage(field) {
				row.edit = func() { u.editProtoMessage(title+" · "+name, v.Message(), notify, nil) }
			} else {
				row.scalar = &protoScalarEdit{title + " · " + name, field, v, func(value protoreflect.Value) {
					list.Set(i, value)
					notify()
				}}
			}
			rows = append(rows, row)
		}
		return rows
	})
	pane.draw()
	d := pane.openDialog("List · "+title, "e edits inline · Enter opens an item · n adds · d removes")
	d.button("Add item", "n", func() {
		if protoIsMessage(field) {
			list := message.Mutable(field).List()
			item := list.AppendMutable()
			notify()
			pane.table.Select(list.Len(), 0)
			u.editProtoMessage(title+" · "+strconv.Itoa(list.Len()), item.Message(), notify, nil)
		} else {
			u.editProtoScalar("Add item · "+title, field, protoreflect.Value{}, func(value protoreflect.Value) {
				list := message.Mutable(field).List()
				list.Append(value)
				notify()
				pane.table.Select(list.Len(), 0)
			})
		}
	})
	d.button("Remove", "d", pane.omitSelected)
	d.button("Back", "Esc", d.cancel)
}

func (u *ui) editProtoMap(message protoreflect.Message, field protoreflect.FieldDescriptor, changed func()) {
	title := string(field.FullName())
	valueField := field.MapValue()
	var pane *protoFieldTable
	notify := func() { pane.draw(); changed() }
	edit := func(k protoreflect.MapKey) {
		values := message.Get(field).Map()
		value := values.Get(k)
		name := title + " · " + protoScalarText(field.MapKey(), k.Value())
		if protoIsMessage(valueField) {
			if value.IsValid() {
				u.editProtoMessage(name, value.Message(), notify, nil)
			} else {
				// Work on an independent value until the user includes or edits it.
				child := message.NewField(field).Map().NewValue()
				u.editProtoMessage(name, child.Message(), notify, func() {
					message.Mutable(field).Map().Set(k, child)
					notify()
				})
			}
		} else {
			u.editProtoScalar(name, valueField, value, func(v protoreflect.Value) {
				message.Mutable(field).Map().Set(k, v)
				notify()
			})
		}
	}
	pane = u.newProtoFieldTable(title, func() []protoFieldRow {
		values := message.Get(field).Map()
		rows := make([]protoFieldRow, 0, values.Len())
		values.Range(func(k protoreflect.MapKey, v protoreflect.Value) bool {
			row := protoFieldRow{
				name: protoValueSummary(field.MapKey(), k.Value()), kind: protoValueKind(valueField), value: protoValueSummary(valueField, v),
				omit: func() { values.Clear(k); notify() },
			}
			if protoIsMessage(valueField) {
				row.edit = func() { edit(k) }
			} else {
				row.scalar = &protoScalarEdit{title + " · " + row.name, valueField, v, func(value protoreflect.Value) {
					values.Set(k, value)
					notify()
				}}
			}
			rows = append(rows, row)
			return true
		})
		slices.SortFunc(rows, func(a, b protoFieldRow) int { return strings.Compare(a.name, b.name) })
		return rows
	})
	pane.draw()
	d := pane.openDialog("Map · "+title, "e edits inline · Enter opens a value · n adds · d removes")
	d.button("Add key", "n", func() {
		u.editProtoScalar("Map key · "+title, field.MapKey(), protoreflect.Value{}, func(v protoreflect.Value) { edit(v.MapKey()) })
	})
	d.button("Remove", "d", pane.omitSelected)
	d.button("Back", "Esc", d.cancel)
}

func protoIsMessage(field protoreflect.FieldDescriptor) bool {
	return field.Kind() == protoreflect.MessageKind || field.Kind() == protoreflect.GroupKind
}

func protoValueKind(field protoreflect.FieldDescriptor) string {
	switch field.Kind() {
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return string(field.Message().Name())
	case protoreflect.EnumKind:
		return string(field.Enum().Name())
	default:
		return field.Kind().String()
	}
}

func protoFieldKind(field protoreflect.FieldDescriptor) string {
	switch {
	case field.IsMap():
		return "map<" + protoValueKind(field.MapKey()) + ", " + protoValueKind(field.MapValue()) + ">"
	case field.IsList():
		return protoValueKind(field) + "[]"
	default:
		return protoValueKind(field)
	}
}

func protoFieldSummary(field protoreflect.FieldDescriptor, value protoreflect.Value) string {
	switch {
	case field.IsMap():
		return fmt.Sprintf("%d keys", value.Map().Len())
	case field.IsList():
		return fmt.Sprintf("%d items", value.List().Len())
	default:
		return protoValueSummary(field, value)
	}
}

func protoValueSummary(field protoreflect.FieldDescriptor, value protoreflect.Value) string {
	switch {
	case protoIsMessage(field):
		count := 0
		value.Message().Range(func(protoreflect.FieldDescriptor, protoreflect.Value) bool {
			count++
			return true
		})
		return fmt.Sprintf("%d fields", count)
	case field.Kind() == protoreflect.StringKind:
		return strconv.Quote(value.String())
	case field.Kind() == protoreflect.BytesKind:
		return strconv.Quote(protoScalarText(field, value))
	default:
		return protoScalarText(field, value)
	}
}

func protoScalarText(field protoreflect.FieldDescriptor, value protoreflect.Value) string {
	switch field.Kind() {
	case protoreflect.EnumKind:
		if choice := field.Enum().Values().ByNumber(value.Enum()); choice != nil {
			return string(choice.Name())
		}
	case protoreflect.BytesKind:
		return base64.StdEncoding.EncodeToString(value.Bytes())
	}
	return value.String()
}
