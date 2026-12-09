package katui

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
)

func (u *ui) showSCRAMUsers() {
	if u.b.client == nil || (u.clusters != nil && u.clusters.cancelAttempt != nil) {
		return
	}
	b := u.b
	usesTLS := b.scramUsesTLS()
	target := b.profileName
	if target == "" {
		target = b.cluster
	}
	search := tview.NewInputField().SetLabel(buttonLabel("Filter", "/") + " ").SetPlaceholder("Username or mechanism…")
	table := newRowTable(1)
	table.SetSelectedStyle(tcell.StyleDefault.Foreground(tcell.ColorBlack).Background(u.accent).Bold(true))
	body := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(search, 1, 0, false).AddItem(table, 0, 1, true)
	d := u.dialog("SCRAM Users · "+target, body, table)
	d.focusables = []tview.Primitive{table, search}

	var all, visible []scramCredential
	var add, rotate, revoke, reload *tview.Button
	busy, loaded := false, false
	selected := func() (scramCredential, bool) {
		row, _ := table.GetSelection()
		if row < 1 || row > len(visible) {
			return scramCredential{}, false
		}
		return visible[row-1], true
	}
	buttons := func() {
		credential, ok := selected()
		add.SetDisabled(busy || !loaded || !usesTLS)
		selectionUnavailable := busy || !loaded || !ok || !credential.supported()
		rotate.SetDisabled(selectionUnavailable || !usesTLS)
		revoke.SetDisabled(selectionUnavailable)
		reload.SetDisabled(busy)
	}
	draw := func() {
		previous, _ := selected()
		top, left := table.GetOffset()
		table.Clear()
		visible = visible[:0]
		headers := [...]string{"Username", "Mechanism", "Iterations"}
		widths := [...]int{38, 16, 12}
		for i, title := range headers {
			table.SetCell(0, i, tableCell(title, widths[i]).SetSelectable(false))
		}
		row := 1
		query := strings.ToLower(search.GetText())
		for _, credential := range all {
			mechanism := credential.mechanism.String()
			if !strings.Contains(strings.ToLower(credential.user+" "+mechanism), query) {
				continue
			}
			visible = append(visible, credential)
			if credential.user == previous.user && credential.mechanism == previous.mechanism {
				row = len(visible)
			}
			for col, val := range [...]string{credential.user, mechanism, strconv.Itoa(int(credential.iterations))} {
				table.SetCell(len(visible), col, tableCell(val, widths[col]))
			}
		}
		table.SetSelectable(len(visible) != 0, false).Select(min(row, len(visible)), 0).SetOffset(top, left)
		buttons()
		if loaded && !busy {
			status := fmt.Sprintf("%d of %d SCRAM credentials", len(visible), len(all))
			if !usesTLS {
				status += " · Connect with TLS to add or rotate passwords."
			}
			d.say(status)
		}
	}
	refresh := func(outcome string) {
		if busy || d.closed {
			return
		}
		busy = true
		buttons()
		d.say("Reading SCRAM credentials…")
		go func() {
			ctx, cancel := context.WithTimeout(u.ctx, b.timeout)
			defer cancel()
			rows, err := b.listSCRAMCredentials(ctx)
			u.post(func() {
				if d.closed {
					return
				}
				busy, loaded = false, err == nil
				all = rows
				draw()
				switch {
				case errors.Is(err, kerr.ClusterAuthorizationFailed):
					d.say("Listing SCRAM credentials requires cluster Describe permission.")
				case err != nil:
					d.say("Reading SCRAM credentials: " + err.Error())
				case outcome != "":
					d.say(outcome)
				}
			})
		}()
	}
	rotateSelected := func() {
		if credential, ok := selected(); ok && !rotate.IsDisabled() {
			u.scramPasswordEditor(b, scramRotate, credential, refresh)
		}
	}
	add = d.button(string(scramAdd), "n", func() {
		u.scramPasswordEditor(b, scramAdd, scramCredential{mechanism: kadm.ScramSha512, iterations: scramDefaultIterations}, refresh)
	})
	rotate = d.button(string(scramRotate), "e", rotateSelected)
	revoke = d.button(string(scramRevoke), "d", func() {
		credential, ok := selected()
		if !ok || revoke.IsDisabled() {
			return
		}
		busy = true
		buttons()
		d.say("Checking the selected credential…")
		u.prepareSCRAMReview(d, b, scramRevoke, credential, func(plan scramPlan, err error) {
			busy = false
			buttons()
			if current, ok := selected(); !ok || current != credential {
				d.say("Selection changed. Review the selected credential again.")
				return
			}
			if err != nil {
				d.say(err.Error())
				return
			}
			d.say("")
			u.confirmSCRAMWrite(b, plan, "", refresh)
		})
	})
	reload = d.button("Refresh", "r", func() { refresh("") })
	d.button("Back", "Esc", d.close)
	search.SetChangedFunc(func(string) { draw() })
	search.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter {
			u.app.SetFocus(table)
		}
	})
	d.cancel = func() {
		if search.HasFocus() {
			u.app.SetFocus(table)
			return
		}
		d.close()
	}
	d.keymap(func(e *tcell.EventKey) bool {
		if shortcutRune(e) == '/' && !isEditing(u.app.GetFocus()) {
			u.app.SetFocus(search)
			return true
		}
		return false
	})
	table.SetSelectionChangedFunc(func(_, _ int) { buttons() })
	table.SetSelectedFunc(func(_, _ int) { rotateSelected() })
	table.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(e, table, nil) })
	draw()
	refresh("")
}

func (u *ui) scramPasswordEditor(b *broker, operation scramOperation, target scramCredential, refresh func(string)) {
	form := tview.NewForm().SetItemPadding(0)
	title := string(operation)
	readTarget := func() scramCredential { return target }
	shortcuts := "pc"
	if operation == scramAdd {
		username := field(form, buttonLabel("Username", "Alt+U"), "")
		mechanisms := [...]kadm.ScramMechanism{kadm.ScramSha512, kadm.ScramSha256}
		mechanism := dropdown(form, buttonLabel("Mechanism", "Alt+M"), []string{mechanisms[0].String(), mechanisms[1].String()}, 0, nil)
		readTarget = func() scramCredential {
			index, _ := mechanism.GetCurrentOption()
			if index < 0 {
				return scramCredential{user: username.GetText()}
			}
			return scramCredential{username.GetText(), mechanisms[index], target.iterations}
		}
		shortcuts = "um" + shortcuts
	} else {
		title += fmt.Sprintf(" · %q · %s", target.user, target.mechanism)
	}
	password := field(form, buttonLabel("Password", "Alt+P"), "").SetMaskCharacter('•')
	repeat := field(form, buttonLabel("Repeat password", "Alt+C"), "").SetMaskCharacter('•')
	d := u.dialog(title, form, form)
	focusForm(u, form, 0)
	var review *tview.Button
	review = d.button("Review", "Alt+R", func() {
		credential, secret := readTarget(), password.GetText()
		if secret == "" || repeat.GetText() != secret {
			d.say("Enter the same nonempty password in both fields.")
			return
		}
		review.SetDisabled(true)
		d.say("Checking Kafka for the target credential…")
		u.prepareSCRAMReview(d, b, operation, credential, func(plan scramPlan, err error) {
			review.SetDisabled(false)
			if readTarget() != credential || password.GetText() != secret || repeat.GetText() != secret || d.dropdownOpen() {
				d.say("Choose Review again for the current fields.")
				return
			}
			if err != nil {
				d.say(err.Error())
				return
			}
			d.say("")
			u.confirmSCRAMWrite(b, plan, secret, func(outcome string) {
				password.SetText("")
				repeat.SetText("")
				d.close()
				refresh(outcome)
			})
		})
	})
	d.cancel = func() {
		password.SetText("")
		repeat.SetText("")
		d.close()
	}
	d.button("Cancel", "Esc", d.cancel)
	d.keymap(func(e *tcell.EventKey) bool {
		if i := strings.IndexRune(shortcuts, alt(e)); i >= 0 {
			focusForm(u, form, i)
			return true
		}
		return false
	})
}

func (u *ui) prepareSCRAMReview(d *dialog, b *broker, operation scramOperation, target scramCredential, ready func(scramPlan, error)) {
	go func() {
		ctx, cancel := context.WithTimeout(u.ctx, b.timeout)
		defer cancel()
		plan, err := b.prepareSCRAM(ctx, operation, target)
		u.postDialogUpdate(func() {
			if !d.closed {
				ready(plan, err)
			}
		})
	}()
}

func (u *ui) confirmSCRAMWrite(b *broker, plan scramPlan, password string, applied func(string)) {
	target := plan.target
	preview := fmt.Sprintf("Cluster    %s (%s)\nUsername   %q\nMechanism  %s\nIterations %d",
		b.cluster, plan.cluster, target.user, target.mechanism, target.iterations)
	review := writeReview{
		title: string(plan.operation), preview: preview, action: string(plan.operation),
		phrase: target.user, field: "Exact username", prompt: "the exact username",
		destructive: true, backToDraft: plan.operation != scramRevoke,
	}
	if plan.operation == scramAdd {
		review.action = "Add or replace credential"
		review.preview += "\n\nKafka can replace an existing password for this username and mechanism if its metadata is stale or a credential is added concurrently."
	} else {
		review.preview += "\n\nClients using this credential will need updated credentials to reconnect."
	}

	var d *dialog
	d = u.confirmWrite(review, func(ctx context.Context) (string, func()) {
		sent, err := b.applySCRAM(ctx, plan, password)
		password = ""
		if err != nil {
			switch {
			case sent && errors.Is(err, kerr.ClusterAuthorizationFailed):
				return "Changing SCRAM credentials requires cluster Alter permission.", nil
			case sent:
				return "Kafka did not confirm the credential change. Refresh and check the target before trying again. " + err.Error(), nil
			default:
				return "Review rejected: " + err.Error(), nil
			}
		}
		outcome := fmt.Sprintf("Kafka accepted %s for %q (%s).", strings.ToLower(review.title), target.user, target.mechanism)
		return outcome, func() {
			d.close()
			applied(outcome)
		}
	}, nil)
}
