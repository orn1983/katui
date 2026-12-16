package katui

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/orn1983/katui/internal/fieldformat"
	"github.com/rivo/tview"
)

type fieldFormatFrame struct {
	*tview.Flex
	list *tview.List
}

func (f fieldFormatFrame) SetRect(x, y, width, height int) {
	w, h := min(width, 92), min(height, 8+max(3, f.list.GetItemCount()))
	f.Flex.SetRect(x+(width-w)/2, y+(height-h)/2, w, h)
}

func (p *payloadPane) selectedByteField() *payloadNode {
	if !p.showingTree() {
		return nil
	}
	if current := p.tree.GetCurrentNode(); current != nil {
		if n, ok := current.GetReference().(*payloadNode); ok && n.treeKind() == "bytes" {
			return n
		}
	}
	return nil
}

func (p *payloadPane) chooseFieldFormat(node *payloadNode) {
	if p == p.u.inspector {
		p.u.stopFollowing()
	}
	list := p.u.newList().ShowSecondaryText(false).SetHighlightFullLine(true)
	remember := tview.NewCheckbox().SetLabel(buttonLabel("Remember for this topic", "s") + " ").
		SetChecked(!p.u.profile(node.fieldTopic()).temporaryFormats)
	body := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(list, 0, 1, true).AddItem(remember, 1, 0, false)
	d := p.u.newDialog("Format field", body)
	d.focusables = []tview.Primitive{list, remember}
	d.keymap(func(event *tcell.EventKey) bool {
		if shortcutRune(event) != 's' {
			return false
		}
		remember.SetChecked(!remember.IsChecked())
		return true
	})
	d.root.SetBorderPadding(1, 1, 1, 1)
	// tview counts a quick second click as a double-click even if the
	// pointer moved from the underlying field to a different item here.
	moved := false
	d.root.SetMouseCapture(func(action tview.MouseAction, ev *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		if action == tview.MouseMove {
			moved = true
		} else if moved && action == tview.MouseLeftDoubleClick {
			action = tview.MouseLeftClick
		}
		return action, ev
	})
	p.u.showDialog(d, fieldFormatFrame{d.root, list}, list)

	// Make ordinary fields immediately keyboard-ready. For larger fields,
	// build the full clipboard values outside the event loop.
	if len(node.search) <= 64<<10 {
		p.populateFieldFormats(d, list, remember, node, node.fieldFormat())
		return
	}
	d.say("Preparing previews…")
	go func() {
		f := node.fieldFormat()
		p.u.post(func() {
			if !d.closed {
				p.populateFieldFormats(d, list, remember, node, f)
			}
		})
	}()
}

func (p *payloadPane) populateFieldFormats(d *dialog, list *tview.List, remember *tview.Checkbox, node *payloadNode, f *fieldformat.Choices) {
	topic := node.fieldTopic()
	rules := p.u.profile(topic).FieldFormats
	active := selectedFieldFormat(rules, f)
	d.root.SetTitle(" Format field · " + tview.Escape(safe(f.Name, false)) + " ")
	hint := func(save bool) {
		scope := "This session only"
		if save {
			scope = "Save in shared settings"
			if p.u.prefs.saved(topic).Protobuf == nil || p.u.profile(topic).temporarySchema {
				scope += " · Save schema separately with u, Alt+S"
			}
		}
		d.hint(keyHint("↑/↓/j/k") + " Preview   " + keyHint("Enter") + " Choose for this field\n" +
			scope + " · " + tview.Escape(safe(topic+" · "+f.Key, false)))
	}
	remember.SetChangedFunc(hint)
	hint(remember.IsChecked())
	apply := func(id string, matching bool) {
		d.close()
		p.applyFieldFormat(node, f, id, matching, remember.IsChecked())
	}
	var original string
	for i, option := range f.Options {
		if option.ID == "base64" {
			original = option.Value
		}
		marker, label := " ", option.Label
		if option.ID == active {
			marker = "●"
		}
		if option.ID == f.Suggested {
			label += " (suggested)"
		}
		preview := safe(shortened(option.Value, 160), false)
		row := fmt.Sprintf("%s %-24s  %s", marker, label, preview)
		list.AddItem(tview.Escape(row), "", 0, func() { apply(option.ID, false) })
		if option.ID == active {
			list.SetCurrentItem(i)
		}
	}
	if id := f.Suggested; id != "" {
		label := "Match " + strings.ToUpper(id) + " fields"
		if rules["@"+id] == id {
			label = "Stop matching " + strings.ToUpper(id)
			id = "base64"
		}
		d.button(label, "a", func() { apply(id, true) })
	}
	copyField := func(value string) {
		if value == "" {
			d.say("This field is empty")
			return
		}
		if len(value) > maxClipboardBytes {
			d.say("Field exceeds the 128 MiB clipboard limit")
			return
		}
		d.close()
		p.copyText(value)
	}
	d.button("Copy preview", string(copyViewKey), func() { copyField(f.Options[list.GetCurrentItem()].Value) })
	d.button("Copy Base64", string(copyValueKey), func() { copyField(original) })
	d.button("Back", "Esc", d.close)
}
