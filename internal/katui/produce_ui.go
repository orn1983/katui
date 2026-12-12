package katui

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"
)

func (u *ui) produceMessage(topic string, partition int32) {
	if u.b.disableProduce {
		u.say("Producing is disabled. Start katui-web with --enable-produce.")
		return
	}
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
	value := tview.NewTextArea().SetLabel(buttonLabel("Value", "Alt+V")).
		SetPlaceholder("Type or paste the message")
	payload := tview.NewFlex().AddItem(value, 0, 1, true)
	summary := tview.NewTextView()
	body := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(form, 2, 0, false).AddItem(payload, 0, 1, true).AddItem(summary, 2, 0, false)
	d := u.dialog("Produce message · "+topic, body, value)

	var headers []produceHeader
	var schema *loadedSchema
	var schemaConfig *protoProfile
	var format *tview.DropDown
	var protoMessage *dynamicpb.Message
	var protoFields *protoFieldTable
	protobufMode := false
	busy, sending := false, false
	updateSummary := func() {
		description := "Text value"
		if protobufMode {
			description = "Protobuf · e edits inline · Enter opens a field · d omits it"
		}
		summary.SetText(safe("Cluster   "+cluster+"\nHeaders   "+strconv.Itoa(len(headers))+" · "+description, true))
	}
	activePayload := func() tview.Primitive {
		if protobufMode {
			return protoFields.root
		}
		return value
	}
	renderPayload := func() {
		active := activePayload()
		payload.Clear().AddItem(active, 0, 1, true)
		d.focusables = []tview.Primitive{form, active}
		updateSummary()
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
		if protobufMode {
			message.value = ""
			message.protobuf = protoMessage
		}
		return message, nil
	}
	var sendButton, reviewButton, headerButton, schemaButton, cancelButton *tview.Button
	setBusy := func(active bool) {
		busy = active
		for _, button := range []*tview.Button{sendButton, reviewButton, headerButton, schemaButton} {
			button.SetDisabled(active || button == sendButton && u.b.requireProduceReview)
		}
		if protoFields != nil {
			protoFields.disabled = active
		}
		cancelButton.SetDisabled(active && sending)
	}
	run := func(send bool) {
		if busy || (protobufMode && !protoFields.leaveInline()) {
			return
		}
		message, err := draft()
		if err != nil {
			d.say(err.Error())
			return
		}
		snapshot := message
		if message.protobuf != nil {
			snapshot.protobuf = proto.CloneOf(message.protobuf)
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
				plan, err = buildProducePlan(snapshot)
				if err == nil {
					record, attempted, err = u.b.sendProduce(ctx, plan)
				}
			} else {
				plan, err = u.b.prepareProduce(ctx, snapshot)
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
		if protobufMode && protoFields.inline != nil {
			protoFields.finishInline(false)
			return
		}
		if !busy || !sending {
			d.close()
		}
	}
	sendButton = d.button("Send", "Alt+A", func() { run(true) }).SetDisabled(u.b.requireProduceReview)
	reviewButton = d.button("Review", "Alt+R", func() { run(false) })
	headerButton = d.button("Headers", "Alt+H", func() {
		if !protobufMode || protoFields.leaveInline() {
			u.editProduceHeaders(&headers, updateSummary)
		}
	})
	schemaButton = d.button("Schema", "Alt+U", func() {
		if protobufMode && !protoFields.leaveInline() {
			return
		}
		initial := u.profile(topic)
		if schemaConfig != nil {
			initial.Protobuf, initial.schema = schemaConfig, schema
		}
		u.chooseProtoSchema(topic, initial, true, func(cfg protoProfile, loaded *loadedSchema, _ bool) {
			schemaConfig, schema = &cfg, loaded
			descriptor := loaded.messages[cfg.Message]
			if protoMessage == nil || protoMessage.Descriptor() != descriptor {
				protoMessage = dynamicpb.NewMessage(descriptor)
				protoFields = u.protoMessageFields(protoMessage.ProtoReflect(), func() { d.say("") })
				protoFields.table.SetTitle(" " + buttonLabel(cfg.Message, "Alt+V") + " ")
				protoFields.attachInline(d)
			}
			if format == nil {
				format = dropdown(form, buttonLabel("Format", "Alt+F"), []string{"Text", "Protobuf"}, 0, nil)
				format.SetSelectedFunc(func(_ string, mode int) {
					protobufMode = mode == 1
					renderPayload()
				})
				body.ResizeItem(form, 3, 0)
			}
			format.SetCurrentOption(1)
			protobufMode = true
			renderPayload()
			d.say("")
			u.app.SetFocus(protoFields.table)
		})
	})
	cancelButton = d.button("Cancel", "Esc", d.cancel)
	renderPayload()
	d.keymap(func(e *tcell.EventKey) bool {
		if busy && sending {
			return true
		}
		if protobufMode && protoFields.inlineKeys(e, "arhupkfv") {
			return true
		}
		switch alt(e) {
		case 'p':
			focusForm(u, form, 0)
		case 'k':
			focusForm(u, form, 1)
		case 'f':
			if format != nil {
				focusForm(u, form, 2)
			}
		case 'v':
			u.app.SetFocus(activePayload())
		default:
			return false
		}
		return true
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
