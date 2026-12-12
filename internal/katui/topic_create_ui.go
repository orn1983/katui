package katui

import (
	"context"
	"maps"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func (u *ui) createTopic() {
	if u.b.disableAdmin {
		u.say("Administration is disabled. Start katui-web with --enable-admin.")
		return
	}
	cluster := u.b.cluster
	if u.b.profileName != "" {
		cluster = u.b.profileName + " (" + cluster + ")"
	}
	form := tview.NewForm().SetItemPadding(0)
	name := field(form, buttonLabel("Name", "Alt+N"), "")
	partitions := field(form, buttonLabel("Partitions", "Alt+P"), "1")
	replicas := field(form, buttonLabel("Replicas", "Alt+F"), "1")
	summary := tview.NewTextView()
	body := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(form, 0, 1, true).AddItem(summary, 2, 0, false)
	d := u.dialog("Create topic", body, form)
	d.focusables = []tview.Primitive{form}
	overrides := map[string]*string{}
	update := func() {
		config := "Use broker defaults"
		if len(overrides) > 0 {
			config = strconv.Itoa(len(overrides)) + " custom settings · Unspecified settings inherit broker defaults"
		}
		summary.SetText(safe("Cluster    "+cluster+"\nSettings   "+config, true))
	}
	update()
	var review, settings *tview.Button
	review = d.button("Review", "Alt+R", func() {
		topic, numParts, numReplicas := name.GetText(), partitions.GetText(), replicas.GetText()
		if !topicName.MatchString(topic) || topic == "." || topic == ".." {
			d.say("Enter a valid Kafka topic name.")
			return
		}
		p, pErr := strconv.ParseInt(strings.TrimSpace(numParts), 10, 32)
		r, rErr := strconv.ParseInt(strings.TrimSpace(numReplicas), 10, 16)
		if pErr != nil || rErr != nil || p <= 0 || r <= 0 {
			d.say("Use positive partitions and replication factor 1–32767.")
			return
		}
		in := adminInput{operation: opCreate, target: topic, settings: maps.Clone(overrides), partitions: int32(p), replicas: int16(r)}
		review.SetDisabled(true)
		settings.SetDisabled(true)
		d.say("Validating the topic with Kafka…")
		go func() {
			ctx, cancel := context.WithTimeout(u.ctx, u.b.timeout)
			defer cancel()
			plan, err := u.b.prepareAdmin(ctx, in)
			u.postDialogUpdate(func() {
				if d.closed {
					return
				}
				review.SetDisabled(false)
				settings.SetDisabled(false)
				if name.GetText() != topic || partitions.GetText() != numParts || replicas.GetText() != numReplicas {
					d.say("Topic draft changed. Review the current values.")
					return
				}
				if err != nil {
					d.say(err.Error())
					return
				}
				d.say("")
				u.reviewTopicCreation(d, plan)
			})
		}()
	})
	settings = d.button("Overrides", "Alt+O", func() { u.topicOverrides(overrides, update) })
	d.button("Cancel", "Esc", d.close)
	d.keymap(func(e *tcell.EventKey) bool {
		i := strings.IndexRune("npf", alt(e))
		if i < 0 {
			return false
		}
		focusForm(u, form, i)
		return true
	})
}

func (u *ui) reviewTopicCreation(editor *dialog, plan adminPlan) {
	review := writeReview{title: "Create topic", preview: plan.review, action: "Create topic"}
	var confirmation *dialog
	confirmation = u.confirmWrite(review, func(ctx context.Context) (string, func()) {
		sent, err := u.b.applyAdmin(ctx, plan)
		if err != nil {
			outcome := "Topic creation blocked. " + err.Error()
			if sent {
				outcome = "Kafka did not confirm creation. Check whether the topic exists before retrying. " + err.Error()
			}
			return outcome, func() { editor.say(outcome) }
		}
		return "Created topic " + plan.target + ".", func() {
			u.invalidateMonitor()
			confirmation.close()
			editor.close()
		}
	}, nil)
}

func (u *ui) topicOverrides(settings map[string]*string, update func()) {
	table := newRowTable(1)
	table.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(e, table, nil) })
	d := u.dialog("Topic setting overrides", table, table)
	width := max(16, (u.width-12)/2)
	keys := sortedKeys(settings)
	refresh := func(selected string) {
		keys = sortedKeys(settings)
		table.Clear().SetCell(0, 0, tableCell("Setting", width).SetSelectable(false)).
			SetCell(0, 1, tableCell("Value", width).SetSelectable(false))
		row := 1
		for i, key := range keys {
			if key == selected {
				row = i + 1
			}
			table.SetCell(i+1, 0, tableCell(key, width)).
				SetCell(i+1, 1, tableCell(describeConfigValue(key, *settings[key]), width))
		}
		table.SetSelectable(len(keys) > 0, false).Select(min(row, len(keys)), 0)
		if len(keys) == 0 {
			d.say("No overrides. Press n to add a setting, or Esc to use broker defaults.")
		} else {
			d.say("These settings are part of the topic draft. Unspecified settings inherit broker defaults.")
		}
	}
	edit := func(previous string) {
		form := tview.NewForm().SetItemPadding(0)
		initialValue := ""
		title := "Add topic override"
		if previous != "" {
			initialValue = durationEditValue(previous, *settings[previous])
			title = "Edit topic override"
		}
		key := field(form, buttonLabel("Setting key", "Alt+K"), previous)
		value := field(form, buttonLabel("Setting value", "Alt+V"), initialValue)
		body := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(form, 0, 1, true)
		topicDurationHelp(body, key, value, func() bool { return true })()
		editor := u.dialog(title, body, form)
		editor.focusables = []tview.Primitive{form}
		editor.button("Save", "Alt+S", func() {
			current := strings.TrimSpace(key.GetText())
			if current == "" {
				editor.say("Enter a setting key.")
				return
			}
			if _, exists := settings[current]; exists && current != previous {
				editor.say("That setting already has an override. Edit the existing row.")
				return
			}
			v, err := configValue(current, value.GetText())
			if err != nil {
				editor.say(err.Error())
				return
			}
			delete(settings, previous)
			settings[current] = ptr(v)
			editor.close()
			refresh(current)
			update()
		})
		editor.button("Cancel", "Esc", editor.close)
		editor.keymap(func(e *tcell.EventKey) bool {
			i := strings.IndexRune("kv", alt(e))
			if i < 0 {
				return false
			}
			focusForm(u, form, i)
			return true
		})
		if previous != "" {
			focusForm(u, form, 1)
		}
	}
	selectRow := func(row, _ int) {
		if row > 0 && row <= len(keys) {
			edit(keys[row-1])
		}
	}
	table.SetSelectedFunc(selectRow)
	d.button("Add override", "n", func() { edit("") })
	d.button("Edit", "e", func() { selectRow(table.GetSelection()) })
	d.button("Remove", "d", func() {
		if row, _ := table.GetSelection(); row > 0 && row <= len(keys) {
			delete(settings, keys[row-1])
			refresh("")
			update()
		}
	})
	d.button("Back", "Esc", d.close)
	refresh("")
}
