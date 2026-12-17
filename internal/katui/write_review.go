package katui

import (
	"context"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

type writeReview struct {
	title, preview, action string
	phrase, field, prompt  string
	canCopyName            bool
	destructive            bool
	backToDraft            bool
}

// run performs the reviewed write off the UI thread. Its optional completion
// function runs on the UI thread before displaying the result.
func (u *ui) confirmWrite(review writeReview, run func(context.Context) (string, func()), afterAttempt func()) *dialog {
	preview := tview.NewTextView().SetText(safe(review.preview, true)).SetScrollable(true).SetWordWrap(true)
	preview.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(e, nil, preview) })
	var confirmation *tview.InputField
	var initial tview.Primitive = preview
	body := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(preview, 0, 1, true)
	if review.phrase != "" {
		confirmation = tview.NewInputField().SetLabel(review.field + "  ")
		body.AddItem(confirmation, 1, 0, false)
		initial = confirmation
	}
	d := u.dialog("Review · "+review.title, body, initial)
	d.focusables = []tview.Primitive{preview}
	if review.destructive {
		d.root.SetBorderColor(tcell.ColorLightCoral)
	}
	if confirmation != nil {
		d.focusables = []tview.Primitive{confirmation, preview}
		d.say("Type " + review.prompt + ", then choose " + review.action + ". One attempt is allowed.")
	} else {
		d.say("Choose " + review.action + " to continue, or press Esc to return to the draft.")
	}
	var applyButton, cancelButton, copyButton *tview.Button
	attempted, inFlight := false, false
	apply := func() {
		if attempted || d.closed || confirmation != nil && confirmation.GetText() != review.phrase {
			return
		}
		attempted = true
		inFlight = true
		applyButton.SetDisabled(true)
		cancelButton.SetDisabled(true)
		if copyButton != nil {
			copyButton.SetDisabled(true)
		}
		if confirmation != nil {
			confirmation.SetDisabled(true)
		}
		d.say("Checking the destination and submitting once…")
		go func() {
			ctx, cancel := context.WithTimeout(u.ctx, u.b.timeout)
			defer cancel()
			outcome, complete := run(ctx)
			u.postDialogUpdate(func() {
				inFlight = false
				cancelButton.SetDisabled(false).SetLabel(buttonLabel("Back", "Esc"))
				u.app.SetFocus(cancelButton)
				if complete != nil {
					complete()
				}
				d.say(outcome)
				u.say(outcome)
			})
		}()
	}
	d.cancel = func() {
		if !inFlight {
			d.close()
			if attempted && afterAttempt != nil {
				afterAttempt()
			}
		}
	}
	applyButton = d.button(review.action, "Alt+A", apply).SetDisabled(confirmation != nil)
	cancelLabel := "Cancel"
	if confirmation == nil || review.backToDraft {
		cancelLabel = "Back"
	}
	cancelButton = d.button(cancelLabel, "Esc", d.cancel)
	if confirmation != nil {
		if review.canCopyName {
			copyButton = d.button("Copy name", "Alt+Y", func() {
				u.copyName(review.phrase)
				if copyButton.HasFocus() {
					u.app.SetFocus(confirmation)
				}
			})
		}
		confirmation.SetChangedFunc(func(value string) {
			if !attempted {
				applyButton.SetDisabled(value != review.phrase)
			}
		})
		confirmation.SetDoneFunc(func(key tcell.Key) {
			if key == tcell.KeyEnter && !applyButton.IsDisabled() {
				u.app.SetFocus(applyButton)
			}
		})
	}
	d.keymap(func(e *tcell.EventKey) bool {
		return inFlight && e.Key() == tcell.KeyEnter
	})
	return d
}
