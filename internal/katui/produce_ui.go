package katui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func (u *ui) produceMessage(topic string, partition int32) {
	cluster := u.b.cluster
	if u.b.profileName != "" {
		cluster = u.b.profileName + " (" + cluster + ")"
	}
	form := tview.NewForm().SetItemPadding(0)
	initial := ""
	if partition >= 0 {
		initial = strconv.FormatInt(int64(partition), 10)
	}
	part := field(form, buttonLabel("Partition", "Alt+P"), initial).SetPlaceholder("Automatic")
	key := field(form, buttonLabel("Key", "Alt+K"), "").SetPlaceholder("Optional")
	format := dropdown(form, buttonLabel("Format", "Alt+F"), []string{"Text", "Protobuf"}, 0, nil)
	value := tview.NewTextArea().SetLabel(buttonLabel("Value", "Alt+V")).
		SetPlaceholder("Type or paste the message").SetSize(max(3, min(18, u.height-14)), 0)
	form.AddFormItem(value)
	summary := tview.NewTextView()
	body := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(form, 0, 1, true).AddItem(summary, 2, 0, false)
	d := u.dialog("Produce message · "+topic, body, form)
	d.focusables = []tview.Primitive{form}
	focusForm(u, form, 3)

	var headers []produceHeader
	var schema *loadedSchema
	var schemaConfig *protoProfile
	var fields *tview.Button
	busy, sending := false, false
	updateSummary := func() {
		mode, _ := format.GetCurrentOption()
		prompt := "Type or paste the message"
		description := "Text value"
		if mode == 1 {
			prompt = "Enter JSON for the selected Protobuf message"
			description = "Protobuf · Choose schema with Alt+U"
			if schemaConfig != nil {
				description = "Protobuf · " + schemaConfig.Message
			}
		}
		value.SetPlaceholder(prompt)
		summary.SetText(safe("Cluster   "+cluster+"\nHeaders   "+strconv.Itoa(len(headers))+" · "+description, true))
		fields.SetDisabled(busy || mode != 1 || schema == nil)
	}
	draft := func() (produceDraft, error) {
		p := automaticPartition
		if text := strings.TrimSpace(part.GetText()); text != "" {
			n, err := strconv.ParseInt(text, 10, 32)
			if err != nil || n < 0 {
				return produceDraft{}, errors.New("enter a nonnegative partition or leave it blank for automatic routing")
			}
			p = int32(n)
		}
		message := produceDraft{topic: topic, partition: p, key: key.GetText(), value: value.GetText(), headers: slices.Clone(headers)}
		if mode, _ := format.GetCurrentOption(); mode == 1 {
			if schema == nil {
				return produceDraft{}, errors.New("choose a Protobuf schema and message type with Alt+U")
			}
			message.protobuf = produceProto{schema: schema, message: schemaConfig.Message}
		}
		return message, nil
	}
	var sendButton, reviewButton, headerButton, schemaButton, cancelButton *tview.Button
	setBusy := func(active bool) {
		busy = active
		for _, button := range []*tview.Button{sendButton, reviewButton, headerButton, schemaButton} {
			button.SetDisabled(active)
		}
		if active {
			fields.SetDisabled(true)
		} else {
			updateSummary()
		}
		cancelButton.SetDisabled(active && sending)
	}
	run := func(send bool) {
		if busy {
			return
		}
		message, err := draft()
		if err != nil {
			d.say(err.Error())
			return
		}
		sending = send
		setBusy(true)
		if send {
			d.say("Checking the destination and sending one record…")
		} else {
			d.say("Validating the message and reading the destination…")
		}
		go func() {
			ctx, cancel := context.WithTimeout(u.ctx, u.b.timeout)
			defer cancel()
			var plan producePlan
			var record *kgo.Record
			var attempted bool
			if send {
				plan, err = buildProducePlan(message)
				if err == nil {
					record, attempted, err = u.b.sendProduce(ctx, plan)
				}
			} else {
				plan, err = u.b.prepareProduce(ctx, message)
			}
			u.postDialogUpdate(func() {
				if d.closed {
					return
				}
				setBusy(false)
				if send {
					outcome := produceOutcome(record, attempted, err)
					if err == nil {
						d.close()
						u.showProducedPartition(record)
						u.say(outcome)
					} else {
						d.say(outcome)
					}
					return
				}
				if current, _ := draft(); !current.matches(message) {
					d.say("Message changed. Review the current draft.")
					return
				}
				if err != nil {
					d.say(err.Error())
					return
				}
				d.say("")
				u.reviewProduce(d, plan, cluster)
			})
		}()
	}
	d.cancel = func() {
		if !busy || !sending {
			d.close()
		}
	}
	sendButton = d.button("Send", "Alt+A", func() { run(true) })
	reviewButton = d.button("Review", "Alt+R", func() { run(false) })
	headerButton = d.button("Headers", "Alt+H", func() { u.editProduceHeaders(&headers, updateSummary) })
	schemaButton = d.button("Schema", "Alt+U", func() {
		initial := u.profile(topic)
		if schemaConfig != nil {
			initial.Protobuf, initial.schema = schemaConfig, schema
		}
		u.chooseProtoSchema(topic, initial, true, func(cfg protoProfile, loaded *loadedSchema, _ bool) {
			schemaConfig, schema = &cfg, loaded
			format.SetCurrentOption(1)
			updateSummary()
			d.say("Enter Protobuf JSON in Value. Alt+I shows the message fields.")
			focusForm(u, form, 3)
		})
	})
	fields = d.button("Fields", "Alt+I", func() { u.produceProtoFields(schema, schemaConfig.Message) })
	cancelButton = d.button("Cancel", "Esc", d.cancel)
	format.SetSelectedFunc(func(string, int) { updateSummary() })
	updateSummary()
	d.keymap(func(e *tcell.EventKey) bool {
		if busy && sending {
			return true
		}
		if i := strings.IndexRune("pkfv", alt(e)); i >= 0 {
			focusForm(u, form, i)
			return true
		}
		return false
	})
}

func (u *ui) reviewProduce(editor *dialog, plan producePlan, cluster string) {
	review := writeReview{title: "Produce one message", preview: plan.preview(cluster), action: "Send"}
	var confirmation *dialog
	confirmation = u.confirmWrite(review, func(ctx context.Context) (string, func()) {
		record, attempted, err := u.b.sendProduce(ctx, plan)
		outcome := produceOutcome(record, attempted, err)
		return outcome, func() {
			if err != nil {
				editor.say(outcome)
				return
			}
			confirmation.close()
			editor.close()
			u.showProducedPartition(record)
		}
	}, nil)
}

func (u *ui) showProducedPartition(record *kgo.Record) {
	switch u.current().kind {
	case "topics":
		u.push(&location{kind: "topic", topic: record.Topic, partition: -1})
	case "topic-detail":
		u.tableZoom = false
		u.back()
	}
	for i, row := range u.rows {
		if row.topic == record.Topic && row.partition == record.Partition {
			u.table.Select(i+1, 0)
			break
		}
	}
	u.focus(u.mainPane())
}

func (u *ui) produceProtoFields(schema *loadedSchema, name string) {
	var text strings.Builder
	fields := schema.messages[name].Fields()
	kind := func(d protoreflect.FieldDescriptor) string {
		switch d.Kind() {
		case protoreflect.MessageKind, protoreflect.GroupKind:
			return string(d.Message().FullName())
		case protoreflect.EnumKind:
			return string(d.Enum().FullName())
		default:
			return d.Kind().String()
		}
	}
	for i := range fields.Len() {
		f := fields.Get(i)
		dataType := kind(f)
		switch {
		case f.IsMap():
			dataType = "map<" + kind(f.MapKey()) + ", " + kind(f.MapValue()) + ">"
		case f.IsList():
			dataType += "[]"
		}
		if f.Cardinality() == protoreflect.Required {
			dataType += " · required"
		}
		fmt.Fprintf(&text, "%-24s %s\n", f.JSONName(), dataType)
	}
	if fields.Len() == 0 {
		text.WriteString("This message has no fields. Enter {}.")
	}
	view := tview.NewTextView().SetText(safe(text.String(), true))
	view.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(e, nil, view) })
	d := u.dialog("Protobuf JSON fields · "+name, view, view)
	d.button("Back", "Esc", d.close)
}
