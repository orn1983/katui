package katui

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func (u *ui) topicForm(topic, initial string) {
	form := tview.NewForm().SetItemPadding(0)
	operations := []string{opConfig, opDeleteTopic}
	labels := []string{opConfig, opDeleteTopic + " (permanent)"}
	if initial == opCreate {
		operations = []string{opCreate}
		labels = operations
	}
	operation := initial
	op := dropdown(form, buttonLabel("Operation", "Alt+O"), labels, indexOf(operations, initial), nil)
	cursor := tcell.StyleDefault.Foreground(tcell.ColorBlack).Background(tcell.ColorWhite).Bold(true).Underline(true)
	op.SetListStyles(tcell.StyleDefault.Foreground(tcell.ColorWhite).Background(tcell.ColorBlack), cursor)
	// tview keeps the last highlighted row after dismissing its list. Restore
	// the committed choice when the field regains focus, including mouse dismissal.
	op.SetFocusFunc(func() {
		i, _ := op.GetCurrentOption()
		op.SetCurrentOption(i)
	})
	createField := func(label, shortcut, text string) *tview.InputField {
		if initial != opCreate {
			shortcut = ""
		}
		input := field(form, buttonLabel(label, shortcut), text)
		input.SetDisabled(initial != opCreate)
		return input
	}
	name := createField("Name", "Alt+N", topic)
	partitions := createField("Partitions", "Alt+P", "1")
	replicas := createField("Replicas", "Alt+F", "1")
	key := field(form, buttonLabel("Setting key", "Alt+K"), "")
	value := field(form, buttonLabel("Setting value", "Alt+V"), "")
	search := tview.NewInputField().SetLabel(buttonLabel("Filter settings", "Alt+F") + " ")
	table := newRowTable(1)
	table.SetBorder(true).SetTitle(" " + buttonLabel("Current settings", "Alt+B") + " ")
	stagedText := tview.NewTextView().SetScrollable(true).SetWrap(false)
	stagedText.SetBorder(true).SetTitle(" Staged settings ")
	side := tview.NewFlex().SetDirection(tview.FlexRow)
	body := tview.NewFlex()
	if u.width < 100 {
		body.SetDirection(tview.FlexRow)
	}
	content := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(body, 0, 1, true)
	durationHelp := tview.NewTextView().SetWordWrap(true)
	updateDurationHelp := func() {
		k := strings.TrimSpace(key.GetText())
		if operation == opDeleteTopic || !strings.HasSuffix(k, ".ms") {
			content.RemoveItem(durationHelp)
			return
		}
		if content.GetItemCount() == 1 {
			content.AddItem(durationHelp, 3, 0, false)
		}
		input := strings.TrimSpace(value.GetText())
		preview := "Enter a duration or a whole number of milliseconds."
		if input != "" {
			if raw, err := configValue(k, input); err != nil {
				preview = err.Error()
			} else {
				preview = describeConfigValue(k, raw)
			}
		}
		durationHelp.SetText("Units  ms s m h d w mo   ·   1mo = 30d   ·   e.g. 1.2d, 6.5w, 1h30m\n" + preview)
	}
	key.SetChangedFunc(func(string) { updateDurationHelp() })
	value.SetChangedFunc(func(string) { updateDurationHelp() })
	d := u.dialog(initial, content, form)
	d.focusables = []tview.Primitive{form, search, table, stagedText}
	settings := map[string]setting{}
	staged := map[string]*string{}
	var visible []string
	updateStaged := func() {
		var out strings.Builder
		for _, key := range sortedKeys(staged) {
			if staged[key] == nil {
				fmt.Fprintf(&out, "%s → inherit broker default\n", key)
			} else {
				fmt.Fprintf(&out, "%s → %s\n", key, describeConfigValue(key, *staged[key]))
			}
		}
		if out.Len() == 0 {
			out.WriteString("No staged changes")
		}
		stagedText.SetText(safe(out.String(), true))
	}
	drawSettings := func() {
		selected := ""
		row, col := table.GetSelection()
		if row > 0 && row <= len(visible) {
			selected = visible[row-1]
		}
		top, left := table.GetOffset()
		visible = nil
		table.Clear()
		headers, widths := []string{"Setting", "Display", "Raw", "Source"}, []int{28, 18, 20, 20}
		for i, heading := range headers {
			table.SetCell(0, i, tableCell(heading, widths[i]).SetSelectable(false))
		}
		active := 1
		for _, k := range sortedKeys(settings) {
			s := settings[k]
			raw, display := s.value, s.value
			if s.sensitive {
				raw = "<sensitive>"
				display = raw
			} else if !s.available {
				raw = "?"
				display = "unavailable"
			} else if duration := humanConfigDuration(k, raw); duration != "" {
				display = duration
			} else if strings.HasSuffix(k, ".bytes") {
				if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n >= 0 {
					display = binarySize(&n)
				}
			}
			source := s.source
			if s.readOnly {
				source += " · read-only"
			}
			if !has(strings.Join([]string{k, raw, display, source}, " "), search.GetText()) {
				continue
			}
			visible = append(visible, k)
			i := len(visible)
			if k == selected {
				active = i
			}
			for j, text := range []string{k, display, raw, source} {
				table.SetCell(i, j, tableCell(text, widths[j]))
			}
		}
		table.SetSelectable(len(visible) > 0, false).Select(min(active, len(visible)), col).SetOffset(top, left)
	}
	search.SetChangedFunc(func(string) { drawSettings() })
	search.SetDoneFunc(func(e tcell.Key) {
		if e == tcell.KeyEnter {
			u.app.SetFocus(table)
		}
	})
	table.SetSelectedFunc(func(row, _ int) {
		if row < 1 || row > len(visible) {
			return
		}
		k := visible[row-1]
		s := settings[k]
		key.SetText(k)
		if s.available {
			value.SetText(durationEditValue(k, s.value))
		} else {
			value.SetText("")
		}
		focusForm(u, form, 5)
	})
	table.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(e, table, nil) })
	stagedText.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(e, nil, stagedText) })
	busy := false
	stage := func(remove bool) {
		if busy || operation == opDeleteTopic {
			return
		}
		k := strings.TrimSpace(key.GetText())
		if k == "" {
			if operation == opConfig {
				d.say("Press Enter on a setting to edit it, or type a setting key.")
			} else {
				d.say("Enter a setting key and value to stage.")
			}
			return
		}
		if operation == opConfig {
			if err := modifiable(k, settings[k]); err != nil {
				d.say(err.Error())
				return
			}
		}
		if remove {
			staged[k] = nil
		} else {
			v, err := configValue(k, value.GetText())
			if err != nil {
				d.say(err.Error())
				return
			}
			staged[k] = ptr(v)
		}
		updateStaged()
		d.say("Staged " + k + ". Alt+R to review.")
	}
	unstage := func() { delete(staged, strings.TrimSpace(key.GetText())); updateStaged() }
	var reviewButton *tview.Button
	review := func() {
		if busy || d.closed {
			return
		}
		in := adminInput{operation: operation, target: name.GetText(), settings: maps.Clone(staged)}
		if operation == opCreate {
			p, e := strconv.ParseInt(partitions.GetText(), 10, 32)
			r, e2 := strconv.ParseInt(replicas.GetText(), 10, 16)
			if e != nil || e2 != nil || p <= 0 || r <= 0 {
				d.say("Use positive partitions and replication factor 1–32767")
				return
			}
			in.partitions = int32(p)
			in.replicas = int16(r)
		}
		u.prepareReview(d, in, &busy, reviewButton, op)
	}
	d.button("Stage", "Alt+S", func() { stage(false) })
	if initial != opCreate {
		d.button("Default", "Alt+D", func() { stage(true) })
	}
	d.button("Unstage", "Alt+U", unstage)
	settingButtons := d.buttons
	reviewButton = d.button("Review", "Alt+R", review)
	d.button("Cancel", "Esc", d.close)
	render := func() {
		title := operation
		if topic != "" {
			title += " · " + topic
		}
		d.root.SetTitle(" " + tview.Escape(safe(title, false)) + " ").SetBorderColor(u.accent)
		edit := operation != opDeleteTopic
		key.SetDisabled(!edit)
		value.SetDisabled(!edit)
		if edit {
			key.SetLabel(buttonLabel("Setting key", "Alt+K"))
			value.SetLabel(buttonLabel("Setting value", "Alt+V"))
		} else {
			key.SetLabel("Setting key")
			value.SetLabel("Setting value")
		}
		updateDurationHelp()
		body.Clear().AddItem(form, 0, 1, true)
		side.Clear()
		if operation == opConfig {
			side.AddItem(search, 1, 0, false).AddItem(table, 0, 2, true).AddItem(stagedText, 0, 1, false)
			body.AddItem(side, 0, 1, false)
			d.focusables = []tview.Primitive{form, search, table, stagedText}
		} else if operation == opCreate {
			body.AddItem(stagedText, 0, 1, false)
			d.focusables = []tview.Primitive{form, stagedText}
		} else {
			d.root.SetBorderColor(tcell.ColorLightCoral)
			notice := tview.NewTextView().SetWordWrap(true).SetTextColor(tcell.ColorLightCoral).
				SetText("Deleting this topic permanently removes its records. Choose Review to inspect the deletion.")
			body.AddItem(notice, 0, 1, false)
			d.focusables = []tview.Primitive{form}
		}
		for _, button := range settingButtons {
			button.SetDisabled(!edit)
		}
		updateStaged()
	}
	op.SetSelectedFunc(func(_ string, i int) {
		if next := operations[i]; next != operation {
			operation = next
			render()
		}
	})
	d.keymap(func(e *tcell.EventKey) bool {
		switch alt(e) {
		case 'o':
			focusForm(u, form, 0)
		case 'n':
			if operation == opCreate {
				focusForm(u, form, 1)
			}
		case 'p':
			if operation == opCreate {
				focusForm(u, form, 2)
			}
		case 'f':
			if operation == opCreate {
				focusForm(u, form, 3)
			} else if operation == opConfig {
				u.app.SetFocus(search)
			}
		case 'b':
			if operation == opConfig {
				u.app.SetFocus(table)
			}
		case 'k':
			if operation != opDeleteTopic {
				focusForm(u, form, 4)
			}
		case 'v':
			if operation != opDeleteTopic {
				focusForm(u, form, 5)
			}
		default:
			return false
		}
		return true
	})
	render()
	focusForm(u, form, 0)
	if initial == opCreate {
		focusForm(u, form, 1)
		return
	}
	d.say("Reading current topic settings…")
	go func() {
		ctx, cancel := context.WithTimeout(u.ctx, u.b.timeout)
		defer cancel()
		s, err := u.b.settings(ctx, topic)
		u.post(func() {
			if d.closed {
				return
			}
			if err != nil {
				d.say(err.Error())
				return
			}
			settings = s
			drawSettings()
			d.say("")
		})
	}()
}

func (u *ui) groupForm(group, scope, topic string, partition int32) {
	form := tview.NewForm().SetItemPadding(0)
	selector := newPartitionSelector(u)
	body := tview.NewFlex().SetDirection(tview.FlexRow)
	if u.width >= 100 {
		body.SetDirection(tview.FlexColumn)
	}
	var render func()
	op := dropdown(form, buttonLabel("Operation", "Alt+O"), []string{opReset, opRebalance, opDeleteGroup}, 0, func(int) {
		if render != nil {
			render()
		}
	})
	var value *tview.InputField
	mode := dropdown(form, buttonLabel("Mode", "Alt+M"), []string{"Timestamp", "Absolute offset", "Earliest retained", "Latest"}, 0, func(i int) {
		if value != nil {
			value.SetDisabled(i >= 2)
		}
	})
	value = field(form, buttonLabel("Value", "Alt+V"), "")
	d := u.dialog("Manage group · "+group, body, form)
	notice := tview.NewTextView().SetWordWrap(true)
	selector.changed = func() {
		d.say(fmt.Sprintf("%d / %d committed partitions selected", len(selector.selected()), len(selector.ids)))
	}
	var reviewButton *tview.Button
	busy := false
	review := func() {
		if busy || d.closed {
			return
		}
		_, operation := op.GetCurrentOption()
		m, _ := mode.GetCurrentOption()
		in := adminInput{operation: operation, target: group, selected: selector.selected(), mode: m, value: value.GetText()}
		if operation == opReset && len(in.selected) == 0 {
			d.say("Select at least one committed partition")
			return
		}
		u.prepareReview(d, in, &busy, reviewButton, op)
	}
	all := d.button("All", "a", func() { selector.every(true) })
	none := d.button("None", "n", func() { selector.every(false) })
	reviewButton = d.button("Review", "r", review)
	d.button("Cancel", "Esc", d.close)
	render = func() {
		_, operation := op.GetCurrentOption()
		reset := operation == opReset
		mode.SetDisabled(!reset)
		index, _ := mode.GetCurrentOption()
		value.SetDisabled(!reset || index >= 2)
		all.SetDisabled(!reset)
		none.SetDisabled(!reset)
		body.Clear().AddItem(form, 0, 1, true)
		if reset {
			body.AddItem(selector.list, 0, 2, false)
			d.focusables = []tview.Primitive{form, selector.list}
			selector.changed()
		} else {
			notice.SetText("This operation affects the entire consumer group across all topics. Review shows the exact effect.")
			body.AddItem(notice, 0, 1, false)
			d.focusables = []tview.Primitive{form}
			d.say("Group-wide operation")
		}
	}
	render()
	focusForm(u, form, 0)
	d.keymap(func(e *tcell.EventKey) bool {
		_, operation := op.GetCurrentOption()
		reset := operation == opReset
		switch alt(e) {
		case 'o':
			focusForm(u, form, 0)
		case 'p':
			if reset {
				u.app.SetFocus(selector.list)
			}
		case 'm':
			if reset {
				focusForm(u, form, 1)
			}
		case 'v':
			if reset {
				focusForm(u, form, 2)
			}
		case 'g':
			review()
		default:
			return false
		}
		return true
	})
	d.say("Loading stored offsets…")
	go func() {
		ctx, cancel := context.WithTimeout(u.ctx, u.b.timeout)
		defer cancel()
		offsets, err := u.b.storedOffsets(ctx, group)
		u.post(func() {
			if d.closed {
				return
			}
			if err != nil {
				d.say(err.Error())
				return
			}
			for k := range offsets {
				if scope != "" && k.Topic != scope {
					continue
				}
				selector.ids = append(selector.ids, k)
				selector.checked[k] = k.Topic == topic && partition == k.Partition
			}
			slices.SortFunc(selector.ids, comparePart)
			selector.draw()
		})
	}()
}

func (u *ui) prepareReview(d *dialog, in adminInput, busy *bool, button *tview.Button, op *tview.DropDown) {
	reviewed, _ := op.GetCurrentOption()
	*busy = true
	button.SetDisabled(true)
	d.say("Validating and preparing a read-only review…")
	go func() {
		ctx, cancel := context.WithTimeout(u.ctx, u.b.timeout)
		defer cancel()
		plan, err := u.b.prepareAdmin(ctx, in)
		u.postDialogUpdate(func() {
			if d.closed {
				return
			}
			*busy = false
			button.SetDisabled(false)
			if current, _ := op.GetCurrentOption(); current != reviewed || op.IsOpen() {
				d.say("Choose Review again for the selected operation.")
				return
			}
			if err != nil {
				d.say(err.Error())
				return
			}
			d.close()
			u.adminReview(plan, nil)
		})
	}()
}
func (u *ui) adminReview(plan adminPlan, afterApply func()) {
	preview := tview.NewTextView().SetText(safe(plan.review, true)).SetScrollable(true).SetWordWrap(true)
	preview.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(e, nil, preview) })
	phrase, label, prompt := plan.target, "Exact target name  ", "the exact target name"
	if plan.acl != nil {
		phrase, label = strings.ToUpper(plan.operation), "Confirmation  "
		prompt = phrase
	}
	confirmation := tview.NewInputField().SetLabel(label)
	body := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(preview, 0, 1, false).AddItem(confirmation, 1, 0, true)
	d := u.dialog("Review · "+plan.operation, body, confirmation)
	d.focusables = []tview.Primitive{confirmation, preview}
	action := "Apply"
	if plan.operation == opDeleteTopic {
		action = opDeleteTopic
	}
	if plan.operation == opDeleteTopic || plan.acl != nil && plan.acl.before != (aclBinding{}) {
		d.root.SetBorderColor(tcell.ColorLightCoral)
	}
	d.say("Type " + prompt + ", then choose " + action + ". One attempt is allowed.")
	var applyButton, cancelButton *tview.Button
	attempted, inFlight := false, false
	apply := func() {
		if attempted || d.closed || confirmation.GetText() != phrase {
			return
		}
		attempted = true
		inFlight = true
		applyButton.SetDisabled(true)
		cancelButton.SetDisabled(true)
		confirmation.SetDisabled(true)
		d.say("Revalidating reviewed state and applying once…")
		go func() {
			ctx, cancel := context.WithTimeout(u.ctx, u.b.timeout)
			defer cancel()
			sent, err := u.b.applyAdmin(ctx, plan)
			u.postDialogUpdate(func() {
				inFlight = false
				cancelButton.SetDisabled(false).SetLabel(buttonLabel("Back", "Esc"))
				u.app.SetFocus(cancelButton)
				if err != nil {
					outcome := "Review rejected. "
					if sent {
						outcome = "Apply failed. Kafka may have changed some state. "
					}
					outcome += err.Error() + " · A new review is required."
					d.say(outcome)
					u.say(outcome)
				} else {
					outcome := "Kafka accepted " + strings.ToLower(plan.operation) + " for " + plan.target
					if plan.operation == opDeleteTopic {
						u.eraseTopic(plan.target)
						outcome += ". Waiting for metadata to confirm deletion."
					}
					if plan.operation == opRebalance {
						outcome += ". Group convergence is pending."
					}
					if plan.operation == opDeleteGroup {
						u.removeGroups(func(name string) bool { return name == plan.target })
						u.saveCache()
					}
					d.say(outcome)
					u.say(outcome)
				}
				if plan.acl == nil {
					u.invalidateMonitor()
					u.resetGroupPoll()
				}
			})
		}()
	}
	d.cancel = func() {
		if !inFlight {
			d.close()
			if attempted && afterApply != nil {
				afterApply()
			}
		}
	}
	applyButton = d.button(action, "Alt+A", apply).SetDisabled(true)
	cancelButton = d.button("Cancel", "Esc", d.cancel)
	confirmation.SetChangedFunc(func(value string) {
		if !attempted {
			applyButton.SetDisabled(value != phrase)
		}
	})
	confirmation.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter && !applyButton.IsDisabled() {
			u.app.SetFocus(applyButton)
		}
	})
	d.keymap(func(e *tcell.EventKey) bool {
		return inFlight && e.Key() == tcell.KeyEnter
	})
}
