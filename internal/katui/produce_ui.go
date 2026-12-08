package katui

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func (u *ui) produceMessage(topic string, partition int32) {
	form := tview.NewForm().SetItemPadding(0)
	initial := ""
	if partition >= 0 {
		initial = strconv.FormatInt(int64(partition), 10)
	}
	part := field(form, buttonLabel("Partition", "Alt+P"), initial).SetPlaceholder("Automatic")
	key := field(form, buttonLabel("Key", "Alt+K"), "").SetPlaceholder("Optional")
	value := tview.NewTextArea().SetLabel(buttonLabel("Value", "Alt+V")).
		SetPlaceholder("Type or paste the message").SetSize(max(3, min(18, u.height-12)), 0)
	form.AddFormItem(value)
	d := u.dialog("Produce message · "+topic, form, form)
	focusForm(u, form, 2)
	d.say("Leave Partition blank for automatic routing. Review to see the exact message before sending.")
	draft := func() (produceDraft, error) {
		p := int32(automaticPartition)
		if text := strings.TrimSpace(part.GetText()); text != "" {
			n, err := strconv.ParseInt(text, 10, 32)
			if err != nil || n < 0 {
				return produceDraft{}, errors.New("enter a nonnegative partition or leave it blank for automatic routing")
			}
			p = int32(n)
		}
		return produceDraft{topic: topic, partition: p, key: key.GetText(), value: value.GetText()}, nil
	}
	var review *tview.Button
	review = d.button("Review", "Alt+R", func() {
		message, err := draft()
		if err != nil {
			d.say(err.Error())
			return
		}
		review.SetDisabled(true)
		d.say("Reading the destination from Kafka…")
		go func() {
			ctx, cancel := context.WithTimeout(u.ctx, u.b.timeout)
			defer cancel()
			plan, err := u.b.prepareProduce(ctx, message)
			u.postDialogUpdate(func() {
				if d.closed {
					return
				}
				review.SetDisabled(false)
				if current, _ := draft(); current != message {
					d.say("Message changed. Review the current draft.")
					return
				}
				if err != nil {
					d.say(err.Error())
					return
				}
				d.say("")
				u.reviewProduce(d, plan)
			})
		}()
	})
	d.button("Cancel", "Esc", d.close)
	d.keymap(func(e *tcell.EventKey) bool {
		if i := strings.IndexRune("pkv", alt(e)); i >= 0 {
			focusForm(u, form, i)
			return true
		}
		return false
	})
}

func (u *ui) reviewProduce(editor *dialog, plan producePlan) {
	cluster := u.b.profileName
	if cluster == "" {
		cluster = u.b.cluster
	}
	review := writeReview{
		title: "Produce one message", preview: plan.preview(cluster), action: "Send",
		phrase: plan.draft.topic, field: "Exact topic name", prompt: "the exact topic name",
	}
	delivered := false
	u.confirmWrite(review, func(ctx context.Context) (string, func()) {
		record, attempted, err := u.b.sendProduce(ctx, plan)
		outcome := produceOutcome(record, attempted, err)
		return outcome, func() {
			delivered = err == nil
			editor.say(outcome)
		}
	}, func() {
		if delivered {
			editor.close()
		}
	})
}
