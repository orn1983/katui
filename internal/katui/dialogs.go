package katui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

type dialog struct {
	page         *modalPage
	u            *ui
	id           string
	root         *tview.Flex
	status       *tview.TextView
	footer       *tview.Flex
	origin       *location
	restoreFocus func()
	buttons      []*tview.Button
	actions      map[rune]dialogAction
	focusables   []tview.Primitive
	cancel       func()
	closed       bool
}

// Pages forwards unhandled mouse events to lower visible pages. A dialog owns
// the whole layer, including empty space around its frame.
type modalPage struct{ tview.Primitive }

func (p *modalPage) MouseHandler() func(tview.MouseAction, *tcell.EventMouse, func(tview.Primitive)) (bool, tview.Primitive) {
	handle := p.Primitive.MouseHandler()
	return func(action tview.MouseAction, event *tcell.EventMouse, focus func(tview.Primitive)) (bool, tview.Primitive) {
		_, capture := handle(action, event, focus)
		return true, capture
	}
}

type dialogAction struct {
	button  *tview.Button
	run     func()
	altOnly bool
}

func (u *ui) newDialog(title string, body tview.Primitive) *dialog {
	d := &dialog{u: u}
	d.status = tview.NewTextView().SetDynamicColors(true).SetTextColor(tcell.ColorLightGoldenrodYellow)
	d.footer = tview.NewFlex()
	d.root = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(body, 0, 1, true).AddItem(d.status, 2, 0, false).AddItem(d.footer, 1, 0, false)
	// A Flex is transparent by default. Cover the underlying workspace inside the dialog frame.
	d.root.Box = tview.NewBox()
	d.root.SetBorder(true).SetTitle(" " + tview.Escape(safe(title, false)) + " ").SetBorderColor(u.accent)
	d.cancel = d.close
	d.focusables = []tview.Primitive{body}
	d.keymap(nil)
	return d
}

func (u *ui) dialog(title string, body tview.Primitive, initial tview.Primitive) *dialog {
	return u.openDialog(title, body, initial, false)
}

func (u *ui) openDialog(title string, body, initial tview.Primitive, fullscreen bool) *dialog {
	d := u.newDialog(title, body)
	var page tview.Primitive = d.root
	if !fullscreen {
		top := 1
		if u.workspace >= clustersWorkspace {
			top = 2 // Keep the workspace bar above configuration and administration dialogs.
		}
		page = tview.NewGrid().SetRows(top, 0, 1).SetColumns(2, 0, 2).
			AddItem(d.root, 1, 1, 1, 1, 0, 0, true)
	}
	return u.showDialog(d, page, initial)
}

func (u *ui) showDialog(d *dialog, page, initial tview.Primitive) *dialog {
	u.modalDepth++
	u.modalID++
	if u.modalDepth == 1 {
		u.invalidateMonitor()
	}
	d.origin = u.current()
	d.id, d.restoreFocus = fmt.Sprintf("modal-%d", u.modalID), u.dialogReturnFocus()
	d.page = &modalPage{page}
	u.pages.AddPage(d.id, d.page, true, true)
	u.app.SetFocus(initial)
	return d
}
func (d *dialog) close() {
	if d.closed {
		return
	}
	d.closed = true
	d.u.pages.RemovePage(d.id)
	// tview retains the removed page in its backing array. Release the widget
	// tree (and any record payloads its callbacks hold) after unmounting it.
	if d.page != nil {
		d.page.Primitive = nil
	}
	d.u.modalDepth--
	if d.u.modalDepth == 0 {
		if d.u.current() != d.origin {
			// The action removed the location that owned the dialog.
			d.u.showLocation()
			return
		}
		d.u.refreshView()
		d.u.poll()
	}
	d.restoreFocus()
}

// A record or format may change while a dialog is open. Restore the logical
// payload pane so input never goes to a tree that has since been discarded.
func (u *ui) dialogReturnFocus() func() {
	focus := u.app.GetFocus()
	p := u.activePayloadPane()
	if p != nil {
		if focus == p.viewer || focus == p.tree {
			return p.focusViewer
		}
		if focus == p.nodeView || p.treeBar.HasFocus() {
			return func() {
				if slices.Contains(p.focusables(), focus) {
					u.app.SetFocus(focus)
				} else {
					p.focusViewer()
				}
			}
		}
	}
	if focus == nil {
		return func() { u.focus(u.mainPane()) }
	}
	return func() { u.app.SetFocus(focus) }
}
func (d *dialog) say(text string) {
	d.hint(tview.Escape(safe(text, true)))
}
func (d *dialog) hint(text string) {
	if !d.closed {
		d.status.SetText(text)
	}
}
func (d *dialog) button(label, key string, action func()) *tview.Button {
	b := tview.NewButton(buttonLabel(label, key)).SetSelectedFunc(action)
	d.buttons = append(d.buttons, b)
	d.footer.AddItem(b, tview.TaggedStringWidth(b.GetLabel())+2, 0, false)
	key, altOnly := strings.CutPrefix(key, "Alt+")
	if len(key) == 1 {
		if d.actions == nil {
			d.actions = map[rune]dialogAction{}
		}
		if altOnly {
			key = strings.ToLower(key)
		}
		d.actions[rune(key[0])] = dialogAction{button: b, run: action, altOnly: altOnly}
	}
	return b
}

func (d *dialog) actionKey(event *tcell.EventKey) rune {
	if key := alt(event); key != 0 {
		return key
	}
	if !isEditing(d.u.app.GetFocus()) {
		return shortcutRune(event)
	}
	return 0
}

func (d *dialog) dropdownOpen() bool {
	for _, p := range d.focusables {
		if dd, ok := p.(*tview.DropDown); ok && dd.IsOpen() && dd.HasFocus() {
			return true
		}
		if f, ok := p.(*tview.Form); ok {
			for i := range f.GetFormItemCount() {
				if dd, ok := f.GetFormItem(i).(*tview.DropDown); ok && dd.IsOpen() && dd.HasFocus() {
					return true
				}
			}
		}
	}
	return false
}

func (d *dialog) keymap(handle func(*tcell.EventKey) bool) {
	d.root.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
		if d.dropdownOpen() {
			// The list's Escape closes only the choices and returns focus to
			// the same field. The form's Escape would reset to its first field.
			if list, ok := d.u.app.GetFocus().(*tview.List); ok && event.Key() == tcell.KeyEscape {
				list.InputHandler()(event, func(p tview.Primitive) { d.u.app.SetFocus(p) })
				return nil
			}
			return event
		}
		if shortcutRune(event) == 'q' && !isEditing(d.u.app.GetFocus()) {
			d.u.quit()
			return nil
		}
		if event.Key() == tcell.KeyEscape {
			d.cancel()
			return nil
		}
		if handle != nil && handle(event) {
			return nil
		}
		if action, ok := d.actions[d.actionKey(event)]; ok && (!action.altOnly || alt(event) != 0) {
			if !action.button.IsDisabled() {
				action.run()
			}
			return nil
		}
		if event.Key() == tcell.KeyTab || event.Key() == tcell.KeyBacktab {
			d.tab(event)
			return nil
		}
		return event
	})
}

// Let tview traverse enabled form fields, then continue into the rest of the
// dialog when the form wraps. This also works for forms nested beside a table.
func (d *dialog) tab(event *tcell.EventKey) {
	reverse := event.Key() == tcell.KeyBacktab
	items := append([]tview.Primitive(nil), d.focusables...)
	for _, button := range d.buttons {
		if !button.IsDisabled() {
			items = append(items, button)
		}
	}
	if len(items) == 0 {
		return
	}
	setFocus := func(p tview.Primitive) { d.u.app.SetFocus(p) }
	index := 0
	for i, p := range items {
		if !p.HasFocus() {
			continue
		}
		index = i
		if form, ok := p.(*tview.Form); ok {
			before, _ := form.GetFocusedItemIndex()
			form.InputHandler()(event, setFocus)
			after, _ := form.GetFocusedItemIndex()
			if reverse && after < before || !reverse && after > before {
				return
			}
		}
		break
	}
	step := 1
	if reverse {
		step = -1
	}
	target := items[(index+step+len(items))%len(items)]
	if form, ok := target.(*tview.Form); ok {
		// All dialogs start their form with an enabled field. Backtab enters
		// at the last enabled field (which may precede disabled trailing ones).
		focusForm(d.u, form, 0)
		if reverse {
			form.InputHandler()(event, setFocus)
		}
		return
	}
	setFocus(target)
}
func alt(event *tcell.EventKey) rune {
	if event.Key() == tcell.KeyRune && event.Modifiers()&^tcell.ModShift == tcell.ModAlt {
		return event.Rune()
	}
	return 0
}
func isEditing(p tview.Primitive) bool {
	switch p.(type) {
	case *tview.InputField, *tview.TextArea, *tview.DropDown:
		return true
	}
	return false
}
func focusForm(u *ui, f *tview.Form, index int) {
	if index >= 0 && index < f.GetFormItemCount() {
		f.SetFocus(index)
		u.app.SetFocus(f)
	}
}
func field(form *tview.Form, label, value string) *tview.InputField {
	f := tview.NewInputField().SetLabel(label).SetText(value)
	form.AddFormItem(f)
	return f
}
func dropdown(form *tview.Form, label string, values []string, index int, changed func(int)) *tview.DropDown {
	dd := tview.NewDropDown().SetLabel(label).SetOptions(values, func(_ string, i int) {
		if changed != nil {
			changed(i)
		}
	}).SetCurrentOption(index)
	form.AddFormItem(dd)
	return dd
}
func check(form *tview.Form, label string, value bool) *tview.Checkbox {
	c := tview.NewCheckbox().SetLabel(label).SetChecked(value)
	form.AddFormItem(c)
	return c
}
func indexOf(labels []string, which string) int {
	for i, value := range labels {
		if value == which {
			return i
		}
	}
	return 0
}

const quitMessage = "Active readers will stop and buffered records will be discarded."

type quitFrame struct{ *tview.Flex }

func (f quitFrame) SetRect(x, y, width, height int) {
	w := min(width, 50)
	h := min(height, 6+len(tview.WordWrap(quitMessage, max(1, w-4))))
	f.Flex.SetRect(x+(width-w)/2, y+(height-h)/2, w, h)
}

func (u *ui) quit() {
	if u.quitPending != nil {
		return
	}
	u.quitPending = make(chan struct{})
	text := tview.NewTextView().SetText(quitMessage).SetWordWrap(true).SetTextAlign(tview.AlignCenter)
	d := u.newDialog("Quit Katui?", text)
	d.root.RemoveItem(d.status)
	d.root.SetBorderPadding(1, 1, 1, 1)
	d.focusables = nil
	d.cancel = func() {
		close(u.quitPending)
		u.quitPending = nil
		d.close()
	}
	yes := d.button("Yes", "y", u.app.Stop)
	yes.SetStyle(tcell.StyleDefault.Foreground(tcell.ColorLightCoral).Background(tcell.GetColor("#3a1d22"))).
		SetActivatedStyle(tcell.StyleDefault.Foreground(tcell.ColorBlack).Background(tcell.ColorLightCoral).Bold(true))
	no := d.button("No", "n", d.cancel)
	no.SetStyle(tcell.StyleDefault.Foreground(tcell.ColorSilver).Background(tcell.GetColor("#262a34"))).
		SetActivatedStyle(tcell.StyleDefault.Foreground(tcell.ColorBlack).Background(u.accent).Bold(true))
	d.footer.Clear().AddItem(nil, 0, 1, false).
		AddItem(yes, 0, 2, false).AddItem(nil, 3, 0, false).AddItem(no, 0, 2, false).
		AddItem(nil, 0, 1, false)
	u.showDialog(d, quitFrame{d.root}, no)
}
func (u *ui) help() {
	k := keyHint
	lines := []string{
		"Navigation",
		k("1") + " Topics  " + k("2") + " Consumer Groups  " + k("3") + " Messages  " + k("4") + " Clusters  " + k("5") + " ACLs  " + k("6") + " SCRAM Users",
		k("Tab") + " / " + k("Shift+Tab") + " Move focus",
		k("↓/j") + " Down  " + k("↑/k") + " Up  " + k("PageUp") + " / " + k("PageDown") + " Page",
		"In tables, " + k("←/→") + " Scroll sideways  " + k("Ctrl+←/→") + " Scroll farther",
		k("Enter") + " Open selection  " + k("Esc") + " Back or cancel",
		k("/") + " Search  " + k("q") + " Quit  " + k("Alt+Q") + " Quit while typing",
		k("Ctrl+C") + " Interrupt and exit immediately",
		k("F2") + " Select text anywhere with your terminal. Drag and use the terminal’s Copy shortcut. Press " + k("F2") + " again to restore mouse controls.",
		k("?") + " or " + k("Ctrl+P") + " Help & Commands  ·  Press " + k("?") + " again for the keyboard reference",
		"While typing, use the indicated Alt shortcuts or Tab to a button and press Enter.",
		"",
		"Kafka clusters",
		k("↓/j") + " " + k("↑/k") + " Select  " + k("Enter") + " / " + k("c") + " Connect  " + k("e") + " Edit  " + k("n") + " New",
		"In connection setup, " + k("Alt+A") + " Brokers  " + k("Alt+S") + " Security  " + k("Alt+I") + " Import Kafka properties",
		k("Alt+C") + " Connect from setup or the password prompt  " + k("Esc") + " Back or cancel",
		k("Alt+J") + " Client config  " + k("Alt+T") + " CA certificate  " + k("Alt+E") + " Client certificate  " + k("Alt+K") + " Client private key",
		k("Alt+B") + " Browse the selected file field",
		k("Alt+F") + " Skip TLS verification in a TLS connection form. This skips both certificate trust and hostname checks.",
		"",
		"Monitoring",
		k("s") + " Sort  " + k("r") + " Refresh or retry monitoring  " + k("z") + " Zoom",
		"Opened groups keep sampling at your configured interval while you browse or use a dialog. Switching clusters or quitting ends the session.",
		"Open a group, then a partition to see its consumption chart. A heavier segment of the bottom border marks a measured zero. A missing sample leaves the border unchanged.",
		"Offset discontinuities shows how often the log end or committed offset moved backward.",
		"Offsets are positions. Counts and rates based on offsets are estimates.",
		"",
		"Topics and administration",
		k("h") + " Show internal / Hide internal  " + k("g") + " Topic consumers",
		"ISR/Replicas totals in-sync and assigned replicas. Affected P counts partitions with a shortfall or missing leader. Yellow means one missing replica per affected partition. Red means a partition lacks a leader, has zero ISR, or is missing two or more replicas.",
		k("n") + " Create topic  " + k("a") + " Manage  " + k("d") + " Delete topic",
		k("y") + " Copy the full topic or group name  " + k("Alt+Y") + " Copy name in Manage and Review",
		"To create, enter a name, partitions, and replicas. " + k("Alt+O") + " Optional overrides  " + k("Alt+R") + " Review  " + k("Alt+A") + " Create topic",
		"In Overrides, " + k("n") + " adds a setting. " + k("Alt+K") + " lets you type a custom key.",
		"In both setting editors, " + k("Alt+F") + " filters settings, " + k("Alt+B") + " focuses results and " + k("Alt+E") + " opens example values.",
		k("Enter") + " Edit the selected setting. " + k("Alt+D") + " Use broker default while editing. " + k("Esc") + " Discard or go back from review.",
		"For .ms, enter milliseconds or a duration such as 1h30m, 1.2d or 6.5w. Use m for minutes and mo for 30-day months.",
		"For .bytes, enter a byte count or a size such as 1.5GiB or 100MB. Review shows the exact value.",
		k("Alt+R") + " Review changes to existing topics and groups. Type the exact target name, then press " + k("Alt+A") + " to apply.",
		"Review requires a Kafka cluster ID. Apply checks the cluster ID again before writing.",
		"In Consumer Groups, " + k("Tab") + " focuses the selected group's committed offsets. " + k("a") + " Manage group.",
		k("Alt+M") + " Reset mode  " + k("Alt+V") + " Value  " + k("Alt+P") + " Partitions  " + k("Alt+A") + " All  " + k("Alt+N") + " None  " + k("Alt+R") + " Review",
		"Relative resets add a signed change, such as -100 or +50, to each selected partition's committed offset.",
		k(string(aclBrowserKey)) + " Kafka ACLs  ·  " + k("/") + " Filter  " + k("n") + " New ACL  " + k("e") + " Edit  " + k("d") + " Delete  " + k("r") + " Refresh",
		k(string(scramBrowserKey)) + " SCRAM Users  ·  " + k("/") + " Filter  " + k("n") + " Add credential  " + k("e") + " Rotate password  " + k("d") + " Revoke credential  " + k("r") + " Refresh",
		"In the password editor, " + k("Alt+R") + " Review. Type the exact username in review, then press " + k("Alt+A") + " Apply. Adding or rotating a password requires TLS.",
		"",
		"Consume",
		k("c") + " Open Consume  " + k("Alt+P") + " Focus partitions in the dialog",
		k("Space") + " Toggle partition  " + k("a") + " All  " + k("n") + " None",
		k("Alt+S") + " Focus Start  ·  " + k("↑/↓/j/k") + " Navigate  " + k("Enter") + " Select  " + k("Esc") + " Cancel",
		"Exact offset uses the same starting offset in every selected partition.",
		"By default, read the last 100 offsets per selected partition. Live/end waits for new arrivals automatically.",
		"Use Keep following with other starts to continue after the current log end.",
		"Reading records does not join a consumer group or commit offsets.",
		k("Alt+C") + " Start consuming, including while typing",
		"",
		"Produce",
		k("p") + " Compose a message from Topics or a partition",
		k("Alt+P") + " Partition  " + k("Alt+K") + " Key  " + k("Alt+F") + " Format  " + k("Alt+V") + " Value  " + k("Alt+H") + " Headers",
		"Leave Partition blank for automatic routing. Enter inserts a newline in Value.",
		k("Alt+U") + " Load a Protobuf schema and choose a message type. " + k("e") + " Edit inline. " + k("Enter") + " Open field. " + k("d") + " Omit field.",
		"While editing inline, " + k("Enter") + " saves, " + k("Tab") + " saves and moves, and " + k("Esc") + " cancels the edit.",
		k("Alt+R") + " Optional review  " + k("Alt+A") + " Send one record and return to the partition list on success",
		"",
		"Messages and payloads",
		k("i") + " Switch records/payload  " + k("b") + " Records  " + k("m") + " Format  " + k("z") + " Zoom focused pane",
		"Auto detects JSON and XML per record. Load a schema to include Protobuf. Choose XML tree to browse elements and attributes.",
		"Zoom the records list to browse without loading previews. " + k("z") + " or " + k("Esc") + " restores the split. " + k("Enter") + " inspects the highlighted record.",
		k("Shift+L") + " " + autoloadLabel + " for this topic in Messages. Off by default. Use Fullscreen to load just one.",
		k("p") + " Pause or resume reader  " + k("x") + " Stop reader  ·  Clear buffer in Commands",
		k("f") + " Toggle Follow (off by default). Entering Cursor or selecting inspector text pins the current record. Press " + k("f") + " to follow again.",
		k("Space") + " Check or uncheck the row  " + k("a") + " Select all visible records  " + k("n") + " Unselect all",
		"Checked rows stay highlighted when you move to another message.",
		k("w") + " Compare checked records  ·  " + k("1") + " Payloads  " + k("2") + " Metadata  " + k("p/n") + " Previous/next",
		"With three or more checked records, " + k("f") + " pins or unpins the left record while you browse the others.",
		"In comparison, " + k("i") + " switches sides. Copy and Save use the active side. " + k("z") + " opens all checked records.",
		k("o") + " CSV columns  " + k("d") + " Delimiter  " + k("Alt+H") + " Header",
		k("u") + " Protobuf schema editor  " + k("Alt+B") + " Browse schema files  " + k("T") + " Protobuf type  ·  Choose Auto to match a Kafka header",
		"In the schema editor, " + k("Alt+S") + " toggles Remember for this topic and " + k("Alt+D") + " forgets a saved schema.",
		k(string(formatFieldKey)) + " or " + k("Enter") + " Format a Protobuf bytes field in the tree. Choose Base64 to restore its original display.",
		"In the field picker, " + k("s") + " toggles saving in shared settings. Turn it off for a session-only choice.",
		k(string(toggleColorsKey)) + " " + toggleColorLabel + " in trees and formatted JSON or Protobuf",
		k("Shift+W") + " Toggle word wrap in the tree and selected node preview",
		k(string(copyValueKey)) + " Copy Raw Value  " + k(string(copyViewKey)) + " Copy View  " + k("s") + " Save value to file",
		"In Scroll mode, " + k("←/→") + " Pan 8 columns  " + k("↑/↓") + " Scroll 4 lines",
		k("Arrows/hjkl") + " Navigate payload text and trees  ·  h left, j down, k up, l right",
		k("Alt+←/→") + " Pan 8 columns  " + k("Ctrl+←/→") + " Pan half the viewport  " + k("PgUp/PgDn") + " Page",
		k("Space") + " Toggle Cursor  ·  In Cursor, " + k("Arrows/hjkl") + " Move  " + k("v") + " Toggle Selection",
		"In Cursor and Selection, " + k("0") + " Line start  " + k("$") + " Line end",
		"In Selection, " + k("Arrows/hjkl") + " Extend or shrink  " + k("Esc") + " Return to Cursor",
		k("Shift+arrows") + " Extend selection  " + k("Ctrl+A") + " Select all",
		k("y") + " Copy and exit Selection",
		"In the tree, " + k("←/→") + " Collapse or expand nodes",
		"Expand / collapse " + k("o/O") + " Children  " + k("r/R") + " Selected subtree  " + k("+/-") + " Entire tree",
		"Use Children for one level or Subtree for all levels. On a leaf, both act on its parent.",
		k("/") + " Search payload in Fullscreen  " + k("Enter") + " Return to payload  " + k("n") + " Next  " + k("p") + " Previous",
		k("Alt+L") + " Load full if available  " + k("Enter") + " Confirm  " + k("Esc") + " Cancel",
		"",
		"Protobuf schema editor",
		k("Alt+B") + " Browse schema  " + k("Alt+I") + " Add import folder  " + k("Alt+M") + " Message type  " + k("Alt+A") + " Apply",
		"",
		"File browser",
		k("Alt+P") + " Path  " + k("/") + " Filter  " + k("Alt+B") + " Files",
		k("Alt+O") + " Open  " + k("Alt+U") + " Up  " + k("Alt+H") + " Home  " + k("Alt+.") + " Hidden files",
		k("Alt+S") + " Choose folder when picking a directory",
	}
	text := tview.NewTextView().SetDynamicColors(true).SetWordWrap(true).SetText(strings.Join(lines, "\n"))
	text.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(e, nil, text) })
	d := u.dialog("Help", text, text)
	d.button("Back", "Esc", d.close)
}
func (u *ui) commandMenu(title string) (*dialog, *tview.List) {
	list := u.newList().ShowSecondaryText(false)
	d := u.dialog(title, list, list)
	hint := keyHint("Enter") + " Run selected command  " + keyHint("Esc") + " Back"
	if u.workspace < 2 {
		hint += "\n" + keyHint("Alt+Y") + " Copy name in Manage and Review"
	}
	d.hint(hint)
	return d, list
}

func (d *dialog) addHelpCommands(list *tview.List) {
	// List shortcuts are single runes. F2 is handled globally, even while
	// the menu is open so its text can also be selected.
	list.AddItem("Toggle terminal text selection  "+keyHint("F2"), "", 0, func() {
		d.close()
		d.u.toggleTerminalSelection()
	})
	list.AddItem("Keyboard shortcuts", "", '?', func() { d.close(); d.u.help() })
}

func (u *ui) palette() {
	d, list := u.commandMenu("Help & Commands")
	add := func(label string, key rune, fn func()) { list.AddItem(label, "", key, func() { d.close(); fn() }) }
	add("Topics", '1', func() { u.changeWorkspace(0) })
	add("Consumer Groups", '2', func() { u.changeWorkspace(1) })
	add("Messages", '3', func() { u.changeWorkspace(2) })
	if u.workspace < clustersWorkspace {
		key := 'r'
		if u.workspace == 2 && u.inspector != nil && u.inspector.hasTreeActions() {
			key = 0 // The tree's Expand subtree command uses r in this menu.
		}
		add("Refresh monitoring", key, u.requestRefresh)
	}
	add("Kafka clusters", '4', u.showClusters)
	if u.b.client != nil {
		add("Kafka ACLs", aclBrowserKey, func() { u.changeWorkspace(aclsWorkspace) })
		add("SCRAM Users", scramBrowserKey, func() { u.changeWorkspace(scramWorkspace) })
	}
	if name := u.selectedName(); name != "" {
		add("Copy name", 'y', func() { u.copyName(name) })
	}
	if u.workspace == 2 && len(u.records) > 0 {
		add("Clear message buffer", 'l', u.clearBuffer)
	}
	if u.workspace == 2 && u.inspector != nil && u.pinned != nil {
		d.addPayloadCommands(list, u.inspector)
	}
	add("Change color theme", 't', u.theme)
	d.addHelpCommands(list)
	add("Quit", 'q', u.quit)
}

func (p *payloadPane) commands() {
	d, list := p.u.commandMenu("Payload Help & Commands")
	d.addPayloadCommands(list, p)
	d.addHelpCommands(list)
}

func (d *dialog) addPayloadCommands(list *tview.List, p *payloadPane) {
	if p == p.u.inspector {
		list.AddItem(autoloadLabel, "", toggleAutoloadKey, func() { d.close(); p.toggleAutoload() })
	}
	list.AddItem("Copy Raw Value", "", copyValueKey, func() { d.close(); p.copyValue() })
	list.AddItem("Copy View", "", copyViewKey, func() { d.close(); p.copyView() })
	if p.selectedByteField() != nil {
		list.AddItem("Format field", "", formatFieldKey, func() { d.close(); p.shortcut(formatFieldKey) })
	}
	if jsonColorMode(p.modeName) {
		list.AddItem(toggleColorLabel, "", toggleColorsKey, func() { d.close(); p.toggleJSONColors() })
	}
	if p.showingTree() {
		list.AddItem("Toggle word wrap", "", toggleWrapKey, func() { d.close(); p.shortcut(toggleWrapKey) })
	}
	if p.hasTreeActions() {
		for _, action := range treeActions {
			scope := strings.ToLower(action.scope)
			list.AddItem("Expand "+scope, "", action.open, func() { d.close(); p.treeAction(action.open) })
			list.AddItem("Collapse "+scope, "", action.close, func() { d.close(); p.treeAction(action.close) })
		}
	}
}

func (u *ui) theme() {
	list := u.newList().ShowSecondaryText(false)
	d := u.dialog("Color theme", list, list)
	d.hint(keyHint("Enter") + " Apply selected theme  " + keyHint("Esc") + " Back")
	for _, theme := range []struct {
		label string
		color tcell.Color
	}{{"Glacier", tcell.ColorLightSkyBlue}, {"Amber", tcell.ColorLightGoldenrodYellow}, {"Mint", tcell.ColorAquaMarine}} {
		list.AddItem(theme.label, "", 0, func() {
			u.accent = theme.color
			u.header.SetTextColor(u.accent)
			u.table.SetSelectedStyle(tcell.StyleDefault.Foreground(tcell.ColorBlack).Background(u.accent).Bold(true))
			d.close()
			u.focus(u.mainPane())
		})
	}
}
