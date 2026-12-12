package katui

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func (u *ui) topicForm(topic, initial string) {
	if u.b.disableAdmin {
		u.say("Administration is disabled. Start katui-web with --enable-admin.")
		return
	}
	form := tview.NewForm().SetItemPadding(0)
	operations := []string{opConfig, opDeleteTopic}
	labels := []string{opConfig, opDeleteTopic + " (permanent)"}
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
	field(form, "Name", topic).SetDisabled(true)
	key := tview.NewInputField().SetLabel("Setting key").SetPlaceholder("Select a setting")
	value := tview.NewInputField().SetLabel(buttonLabel("Setting value", "Alt+V"))
	inherit := tview.NewCheckbox().SetLabel(buttonLabel("Use broker default", "Alt+D"))
	key.SetDisabled(true)
	value.SetDisabled(true)
	inherit.SetDisabled(true)
	search := tview.NewInputField().SetLabel(buttonLabel("Filter settings", "Alt+F") + " ")
	table := newRowTable(1)
	table.SetBorder(true).SetTitle(" " + buttonLabel("Topic settings", "Alt+B") + " ")
	side := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(search, 1, 0, false).AddItem(table, 0, 1, true)
	body := tview.NewFlex()
	if u.width < 100 {
		body.SetDirection(tview.FlexRow)
	}
	content := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(body, 0, 1, true)
	useBrokerDefault := false
	updateDurationHelp := topicDurationHelp(content, key, value, func() bool {
		return operation == opConfig && !useBrokerDefault
	})
	d := u.dialog(initial, content, form)
	settings := map[string]setting{}
	type settingEdit struct {
		value, raw string
		inherit    bool
		err        error
	}
	edits := map[string]settingEdit{}
	var revision uint64
	loadingEditor := false
	var visible []string
	drawSettings := func() {
		selected := ""
		row, col := table.GetSelection()
		if row > 0 && row <= len(visible) {
			selected = visible[row-1]
		}
		top, left := table.GetOffset()
		visible = nil
		table.Clear()
		headers, widths := []string{"Setting", "Display", "Current raw", "Source"}, []int{28, 18, 20, 20}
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
			edit, changed := edits[k]
			if changed {
				display = edit.value
				if edit.inherit {
					display = "Broker default"
				} else if edit.err == nil {
					if duration := humanConfigDuration(k, edit.raw); duration != "" {
						display = duration
					}
				}
				display = "→ " + display
			}
			for j, text := range []string{k, display, raw, source} {
				cell := tableCell(text, widths[j])
				if j == 1 && changed {
					cell.SetTextColor(u.accent)
				}
				table.SetCell(i, j, cell)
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
		if err := modifiable(k, s); err != nil {
			d.say(err.Error())
			return
		}
		edit, edited := edits[k]
		if !edited {
			edit.value = durationEditValue(k, s.value)
		}
		loadingEditor = true
		useBrokerDefault = edit.inherit
		key.SetText(k)
		value.SetText(edit.value)
		inherit.SetChecked(edit.inherit)
		value.SetFinishedFunc(nil)
		value.SetDisabled(edit.inherit)
		inherit.SetFinishedFunc(nil)
		inherit.SetDisabled(false)
		loadingEditor = false
		updateDurationHelp()
		if edit.inherit {
			focusForm(u, form, 4)
		} else {
			focusForm(u, form, 3)
		}
	})
	table.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(e, table, nil) })
	rememberEdit := func(useDefault bool) {
		k := key.GetText()
		if loadingEditor || k == "" {
			return
		}
		next := settingEdit{value: value.GetText(), inherit: useDefault}
		previous, edited := edits[k]
		if !useDefault {
			next.raw, next.err = configValue(k, next.value)
		}
		current := settings[k].value
		if !useDefault && (next.value == durationEditValue(k, current) || next.err == nil && next.raw == current) {
			if !edited {
				return
			}
			delete(edits, k)
		} else if edited && previous.value == next.value && previous.inherit == next.inherit {
			return
		} else {
			edits[k] = next
		}
		revision++
		drawSettings()
		if len(edits) == 0 {
			d.say("")
		} else {
			d.say(fmt.Sprintf("Changed settings  %d", len(edits)))
		}
	}
	value.SetChangedFunc(func(string) {
		updateDurationHelp()
		rememberEdit(inherit.IsChecked())
	})
	inherit.SetChangedFunc(func(useDefault bool) {
		if loadingEditor {
			return
		}
		useBrokerDefault = useDefault
		valueFocused := value.HasFocus()
		value.SetFinishedFunc(nil)
		value.SetDisabled(useDefault)
		if valueFocused {
			focusForm(u, form, 4)
		}
		updateDurationHelp()
		rememberEdit(useDefault)
	})
	busy := false
	var reviewButton *tview.Button
	review := func() {
		if busy || d.closed {
			return
		}
		in := adminInput{operation: operation, target: topic}
		if operation == opConfig {
			if len(edits) == 0 {
				d.say("No setting changes to review.")
				return
			}
			in.settings = make(map[string]*string, len(edits))
			for _, k := range sortedKeys(edits) {
				edit := edits[k]
				if edit.inherit {
					in.settings[k] = nil
					continue
				}
				if edit.err != nil {
					d.say(k + " · " + edit.err.Error())
					return
				}
				in.settings[k] = ptr(edit.raw)
			}
		}
		reviewedRevision := revision
		u.prepareReview(d, in, &busy, reviewButton, op, func(plan adminPlan) {
			if in.operation == opConfig {
				if revision != reviewedRevision {
					d.say("Settings changed. Review the current values.")
					return
				}
				d.say("")
				u.adminReview(plan, d, nil)
				return
			}
			d.close()
			u.adminReview(plan, nil, nil)
		})
	}
	reviewButton = d.button("Review", "Alt+R", review)
	discard := d.button("Discard", "Esc", d.close)
	settingsRequested := false
	readSettings := func() {
		if settingsRequested {
			return
		}
		settingsRequested = true
		d.say("Reading current topic settings…")
		go func() {
			ctx, cancel := context.WithTimeout(u.ctx, u.b.timeout)
			defer cancel()
			s, err := u.b.settings(ctx, topic)
			u.post(func() {
				if d.closed {
					return
				}
				if err == nil {
					settings = s
					drawSettings()
				} else {
					settingsRequested = false
				}
				if operation == opConfig && !busy {
					if err != nil {
						d.say(err.Error())
					} else {
						d.say("")
					}
				}
			})
		}()
	}
	render := func() {
		title := operation
		if topic != "" {
			title += " · " + topic
		}
		d.root.SetTitle(" " + tview.Escape(safe(title, false)) + " ").SetBorderColor(u.accent)
		edit := operation == opConfig
		if edit && form.GetFormItemCount() == 2 {
			form.AddFormItem(key).AddFormItem(value).AddFormItem(inherit)
		}
		if !edit && form.GetFormItemCount() == 5 {
			form.RemoveFormItem(4).RemoveFormItem(3).RemoveFormItem(2)
		}
		updateDurationHelp()
		body.Clear().AddItem(form, 0, 1, true)
		if edit {
			discard.SetLabel(buttonLabel("Discard", "Esc"))
			body.AddItem(side, 0, 1, false)
			d.focusables = []tview.Primitive{form, search, table}
			readSettings()
		} else {
			discard.SetLabel(buttonLabel("Cancel", "Esc"))
			d.root.SetBorderColor(tcell.ColorLightCoral)
			notice := tview.NewTextView().SetWordWrap(true).SetTextColor(tcell.ColorLightCoral).
				SetText("Deleting this topic permanently removes its records. Choose Review to inspect the deletion.")
			body.AddItem(notice, 0, 1, false)
			d.focusables = []tview.Primitive{form}
		}
	}
	op.SetSelectedFunc(func(_ string, i int) {
		if next := operations[i]; next != operation {
			operation = next
			d.say("")
			render()
		}
	})
	d.keymap(func(e *tcell.EventKey) bool {
		switch alt(e) {
		case 'o':
			focusForm(u, form, 0)
		case 'f':
			if operation == opConfig {
				u.app.SetFocus(search)
			}
		case 'b':
			if operation == opConfig {
				u.app.SetFocus(table)
			}
		case 'v':
			if operation == opConfig && key.GetText() != "" && !useBrokerDefault {
				focusForm(u, form, 3)
			}
		case 'd':
			if operation == opConfig && (value.HasFocus() || inherit.HasFocus()) {
				inherit.SetChecked(!useBrokerDefault)
			}
		default:
			return false
		}
		return true
	})
	render()
	focusForm(u, form, 0)
}

// topicDurationHelp adds a human-readable preview for millisecond settings.
func topicDurationHelp(content *tview.Flex, key, value *tview.InputField, enabled func() bool) func() {
	durationHelp := tview.NewTextView().SetWordWrap(true)
	updateDurationHelp := func() {
		k := strings.TrimSpace(key.GetText())
		if !enabled() || !strings.HasSuffix(k, ".ms") {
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
	return updateDurationHelp
}

func (u *ui) groupForm(group, scope, topic string, partition int32) {
	if u.b.disableAdmin {
		u.say("Administration is disabled. Start katui-web with --enable-admin.")
		return
	}
	form := tview.NewForm().SetItemPadding(0)
	selector := newPartitionSelector(u, true)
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
	mode := dropdown(form, buttonLabel("Mode", "Alt+M"),
		[]string{"Timestamp", "Absolute offset", "Relative offset", "Earliest retained", "Latest"}, int(resetTimestamp), nil)
	value := field(form, buttonLabel("Value", "Alt+V"), "").SetPlaceholder("Timestamp")
	lastMode := resetTimestamp
	updateValue := func(active bool, mode offsetResetMode) {
		if mode != lastMode {
			value.SetText("")
			lastMode = mode
		}
		value.SetDisabled(!active || mode >= resetEarliest)
		switch mode {
		case resetTimestamp:
			value.SetPlaceholder("Timestamp")
		case resetAbsolute:
			value.SetPlaceholder("Absolute offset")
		case resetRelative:
			value.SetPlaceholder("Change from each commit, e.g. -100 or +50")
		default:
			value.SetPlaceholder("")
		}
	}
	mode.SetSelectedFunc(func(_ string, i int) { updateValue(true, offsetResetMode(i)) })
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
		in := adminInput{operation: operation, target: group, selected: selector.selected(), mode: offsetResetMode(m), value: value.GetText()}
		if operation == opReset && len(in.selected) == 0 {
			d.say("Select at least one committed partition")
			return
		}
		u.prepareReview(d, in, &busy, reviewButton, op, func(plan adminPlan) {
			if in.operation == opReset {
				currentMode, _ := mode.GetCurrentOption()
				if mode.IsOpen() || offsetResetMode(currentMode) != in.mode || value.GetText() != in.value ||
					!slices.Equal(selector.selected(), in.selected) {
					d.say("Reset settings changed. Review the current values.")
					return
				}
			}
			d.close()
			u.adminReview(plan, nil, nil)
		})
	}
	all := d.button("All", "Alt+A", func() { selector.every(true) })
	none := d.button("None", "Alt+N", func() { selector.every(false) })
	reviewButton = d.button("Review", "Alt+R", review)
	d.button("Cancel", "Esc", d.close)
	render = func() {
		_, operation := op.GetCurrentOption()
		reset := operation == opReset
		mode.SetDisabled(!reset)
		index, _ := mode.GetCurrentOption()
		updateValue(reset, offsetResetMode(index))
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
			index, _ := mode.GetCurrentOption()
			if reset && offsetResetMode(index) < resetEarliest {
				focusForm(u, form, 2)
			}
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
			selector.commits = offsets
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

func (u *ui) prepareReview(d *dialog, in adminInput, busy *bool, button *tview.Button, op *tview.DropDown, show func(adminPlan)) {
	if _, pending := u.pendingTopicDeletes[in.target]; in.operation == opDeleteTopic && pending {
		d.say("Kafka already accepted deletion of this topic. Katui is checking for confirmation.")
		return
	}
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
			show(plan)
		})
	}()
}
func (u *ui) adminReview(plan adminPlan, editor *dialog, afterApply func()) {
	review := writeReview{
		title: plan.operation, preview: plan.review, action: "Apply",
		phrase: plan.target, field: "Exact target name", prompt: "the exact target name", backToDraft: editor != nil,
	}
	if plan.acl != nil {
		review.phrase, review.field = strings.ToUpper(plan.operation), "Confirmation"
		review.prompt = review.phrase
		review.destructive = plan.acl.before != (aclBinding{})
	}
	if plan.operation == opDeleteTopic {
		review.action, review.destructive = opDeleteTopic, true
		review.field, review.prompt = "Topic name", "the topic name exactly"
	}
	var reviewDialog *dialog
	reviewDialog = u.confirmWrite(review, func(ctx context.Context) (string, func()) {
		sent, err := u.b.applyAdmin(ctx, plan)
		var outcome string
		if err != nil {
			outcome = "Review rejected. "
			if sent {
				outcome = "Apply failed. Kafka may have changed some state. "
			}
			outcome += err.Error() + " · A new review is required."
		} else {
			outcome = "Kafka accepted " + strings.ToLower(plan.operation) + " for " + plan.target
			switch plan.operation {
			case opDeleteTopic:
				outcome = "Kafka accepted deletion of " + plan.target + ". Esc to go back while Katui checks."
			case opRebalance:
				outcome += ". Group convergence is pending."
			}
		}
		return outcome, func() {
			if err == nil {
				switch plan.operation {
				case opDeleteTopic:
					u.trackTopicDeletion(plan, reviewDialog)
				case opDeleteGroup:
					u.removeGroups(func(name string) bool { return name == plan.target })
					u.saveCache()
				}
			}
			if plan.acl == nil {
				u.invalidateMonitor()
				u.resetGroupPoll()
			}
			if editor != nil {
				if err == nil {
					reviewDialog.close()
					editor.close()
				} else {
					editor.say(outcome)
				}
			}
		}
	}, afterApply)
}
