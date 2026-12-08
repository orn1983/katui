package katui

import (
	"context"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

type writeReview struct {
	title, preview, action string
	phrase, field, prompt  string
	destructive            bool
}

// run performs the reviewed write off the UI thread. Its optional completion
// function runs on the UI thread before displaying the result.
func (u *ui) confirmWrite(review writeReview, run func(context.Context) (string, func()), afterAttempt func()) {
	preview := tview.NewTextView().SetText(safe(review.preview, true)).SetScrollable(true).SetWordWrap(true)
	preview.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(e, nil, preview) })
	confirmation := tview.NewInputField().SetLabel(review.field + "  ")
	body := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(preview, 0, 1, false).AddItem(confirmation, 1, 0, true)
	d := u.dialog("Review · "+review.title, body, confirmation)
	d.focusables = []tview.Primitive{confirmation, preview}
	if review.destructive {
		d.root.SetBorderColor(tcell.ColorLightCoral)
	}
	d.say("Type " + review.prompt + ", then choose " + review.action + ". One attempt is allowed.")
	var applyButton, cancelButton *tview.Button
	attempted, inFlight := false, false
	apply := func() {
		if attempted || d.closed || confirmation.GetText() != review.phrase {
			return
		}
		attempted = true
		inFlight = true
		applyButton.SetDisabled(true)
		cancelButton.SetDisabled(true)
		confirmation.SetDisabled(true)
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
	applyButton = d.button(review.action, "Alt+A", apply).SetDisabled(true)
	cancelButton = d.button("Cancel", "Esc", d.cancel)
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
	d.keymap(func(e *tcell.EventKey) bool {
		return inFlight && e.Key() == tcell.KeyEnter
	})
}
