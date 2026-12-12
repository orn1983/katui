package katui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kmsg"
)

func (u *ui) newACLBrowser() *dialog {
	search := tview.NewInputField().SetLabel(buttonLabel("Filter", "/") + " ").
		SetPlaceholder("Principal, resource, operation…")
	table := newRowTable(1)
	table.SetSelectedStyle(tcell.StyleDefault.Foreground(tcell.ColorBlack).Background(u.accent).Bold(true))
	body := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(search, 1, 0, false).AddItem(table, 0, 1, true)
	target := u.b.profileName
	if target == "" {
		target = u.b.cluster
	}
	d := u.newDialog("Kafka ACLs · "+target, body)
	d.focusables = []tview.Primitive{table, search}

	var all, visible []aclBinding
	busy, loaded := false, false
	selected := func() (aclBinding, bool) {
		r, _ := table.GetSelection()
		if r < 1 || r > len(visible) {
			return aclBinding{}, false
		}
		return visible[r-1], true
	}
	var add, edit, remove, reload *tview.Button
	updateButtons := func() {
		_, ok := selected()
		for _, action := range []struct {
			button     *tview.Button
			label, key string
			disabled   bool
		}{
			{add, "New ACL", "n", busy || !loaded},
			{edit, "Edit", "e", busy || !loaded || !ok},
			{remove, "Delete", "d", busy || !loaded || !ok},
		} {
			action.disabled = action.disabled || u.b.disableAdmin
			label := action.label
			if !action.disabled {
				label = buttonLabel(label, action.key)
			}
			action.button.SetDisabled(action.disabled).SetLabel(label)
		}
		reload.SetDisabled(busy)
	}
	draw := func() {
		previous, _ := selected()
		top, left := table.GetOffset()
		table.Clear()
		visible = visible[:0]
		headers := [...]string{"Principal", "Resource", "Pattern", "Permission", "Operation", "Host"}
		widths := [...]int{23, 29, 9, 10, 17, 17}
		for col, title := range headers {
			table.SetCell(0, col, tableCell(title, widths[col]).SetSelectable(false))
		}
		row := 1
		query := strings.ToLower(search.GetText())
		for _, acl := range all {
			values := [...]string{acl.principal, acl.kind.String() + " " + acl.resource, acl.pattern.String(),
				acl.permission.String(), aclOperationName(acl.operation), acl.host}
			if !strings.Contains(strings.ToLower(strings.Join(values[:], " ")), query) {
				continue
			}
			visible = append(visible, acl)
			if acl == previous {
				row = len(visible)
			}
			for col, value := range values {
				cell := tableCell(value, widths[col])
				switch headers[col] {
				case "Pattern":
					if acl.pattern == kmsg.ACLResourcePatternTypePrefixed {
						cell.SetTextColor(tcell.ColorLightGoldenrodYellow)
					}
				case "Permission":
					switch acl.permission {
					case kmsg.ACLPermissionTypeAllow:
						cell.SetTextColor(tcell.ColorLightGreen)
					case kmsg.ACLPermissionTypeDeny:
						cell.SetTextColor(tcell.ColorLightCoral)
					}
				}
				table.SetCell(len(visible), col, cell)
			}
		}
		table.SetSelectable(len(visible) > 0, false).Select(min(row, len(visible)), 0).SetOffset(top, left)
		updateButtons()
		if loaded && !busy {
			switch {
			case len(all) == 0 && u.b.disableAdmin:
				d.say("No ACL bindings.")
			case len(all) == 0:
				d.say("No ACL bindings. Press n to add one.")
			case len(visible) == 0:
				d.say("No ACL bindings match the filter.")
			default:
				d.say(fmt.Sprintf("%d of %d ACL bindings", len(visible), len(all)))
			}
		}
	}
	refresh := func() {
		if busy || d.closed {
			return
		}
		busy = true
		updateButtons()
		d.say("Reading Kafka ACLs…")
		go func() {
			ctx, cancel := context.WithTimeout(u.ctx, u.b.timeout)
			defer cancel()
			rows, err := u.b.listACLs(ctx)
			slices.SortFunc(rows, compareACL)
			u.post(func() {
				if d.closed {
					return
				}
				busy, loaded = false, err == nil
				all = rows
				draw()
				switch {
				case errors.Is(err, kerr.SecurityDisabled):
					d.say("Kafka has no authorizer configured. ACLs are unavailable on this cluster.")
				case errors.Is(err, kerr.ClusterAuthorizationFailed):
					d.say("Listing ACLs requires cluster Describe permission.")
				case err != nil:
					d.say("Reading ACLs: " + err.Error())
				}
			})
		}()
	}
	editSelected := func() {
		if a, ok := selected(); !u.b.disableAdmin && !busy && loaded && ok {
			u.aclEditor(a, refresh)
		}
	}
	deleteSelected := func() {
		a, ok := selected()
		if u.b.disableAdmin || busy || !loaded || !ok {
			return
		}
		busy = true
		updateButtons()
		d.say("Checking the selected ACL…")
		u.prepareACLReview(d, aclChange{before: a}, func(plan adminPlan, err error) {
			busy = false
			updateButtons()
			if current, ok := selected(); !ok || current != a {
				d.say("Selection changed. Review the selected binding again.")
				return
			}
			if err != nil {
				d.say(err.Error())
				return
			}
			d.say("")
			u.adminReview(plan, nil, refresh)
		})
	}
	disabledStyle := tcell.StyleDefault.Foreground(tcell.ColorGray).Background(tcell.ColorBlack)
	add = d.button("New ACL", "n", func() { u.aclEditor(aclBinding{}, refresh) }).SetDisabledStyle(disabledStyle)
	edit = d.button("Edit", "e", editSelected).SetDisabledStyle(disabledStyle)
	remove = d.button("Delete", "d", deleteSelected).SetDisabledStyle(disabledStyle)
	reload = d.button("Refresh", "r", refresh)

	search.SetChangedFunc(func(string) { draw() })
	search.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter {
			u.app.SetFocus(table)
		}
	})
	d.cancel = func() {
		if search.HasFocus() {
			u.app.SetFocus(table)
		}
	}
	d.keymap(func(e *tcell.EventKey) bool {
		if shortcutRune(e) == '/' && !isEditing(u.app.GetFocus()) {
			u.app.SetFocus(search)
			return true
		}
		return false
	})
	table.SetSelectionChangedFunc(func(_, _ int) { updateButtons() })
	table.SetSelectedFunc(func(_, _ int) { editSelected() })
	table.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(e, table, nil) })
	draw()
	refresh()
	return d
}

func (u *ui) aclEditor(before aclBinding, refresh func()) {
	title, initial := "Edit ACL", before
	if before == (aclBinding{}) {
		title = "New ACL"
		initial.kind, initial.pattern = kmsg.ACLResourceTypeTopic, kmsg.ACLResourcePatternTypeLiteral
	}
	form := tview.NewForm().SetItemPadding(0)
	choices := func(label, key string, options []string, value string) *tview.DropDown {
		return dropdown(form, buttonLabel(label, key), options, slices.Index(options, value), nil).
			SetTextOptions("", "", "", "", "Choose…")
	}
	principal := field(form, buttonLabel("Principal", "Alt+U"), initial.principal).SetPlaceholder("User:alice")
	kind := choices("Resource type", "Alt+T", kmsg.ACLResourceTypeStrings()[1:], initial.kind.String())
	name := field(form, buttonLabel("Resource", "Alt+N"), initial.resource).SetPlaceholder("Name or prefix")
	pattern := choices("Pattern", "Alt+P", []string{"LITERAL", "PREFIXED"}, initial.pattern.String())
	host := field(form, buttonLabel("Host", "Alt+H"), initial.host).SetPlaceholder("IP address or *")
	operations := append(kmsg.ACLOperationStrings()[1:], aclOperationName(aclTwoPhaseCommit))
	operation := choices("Operation", "Alt+O", operations, aclOperationName(initial.operation))
	permission := choices("Permission", "Alt+E", []string{"ALLOW", "DENY"}, initial.permission.String())
	d := u.dialog(title, form, form)
	focusForm(u, form, 0)
	read := func() aclBinding {
		_, kindName := kind.GetCurrentOption()
		_, patternName := pattern.GetCurrentOption()
		_, opName := operation.GetCurrentOption()
		_, permissionName := permission.GetCurrentOption()
		resourceType, _ := kmsg.ParseACLResourceType(kindName)
		patternType, _ := kmsg.ParseACLResourcePatternType(patternName)
		effect, _ := kmsg.ParseACLPermissionType(permissionName)
		op, _ := kmsg.ParseACLOperation(opName)
		if opName == aclOperationName(aclTwoPhaseCommit) {
			op = aclTwoPhaseCommit
		}
		return aclBinding{kind: resourceType, resource: name.GetText(), pattern: patternType,
			principal: principal.GetText(), host: host.GetText(), operation: op, permission: effect}
	}
	var review *tview.Button
	review = d.button("Review", "Alt+R", func() {
		change := aclChange{before: before, after: read()}
		review.SetDisabled(true)
		d.say("Checking ACL bindings…")
		u.prepareACLReview(d, change, func(plan adminPlan, err error) {
			review.SetDisabled(false)
			if read() != change.after || d.dropdownOpen() {
				d.say("Choose Review again for the current ACL fields.")
				return
			}
			if err != nil {
				d.say(err.Error())
				return
			}
			d.say("")
			u.adminReview(plan, nil, func() {
				d.close()
				refresh()
			})
		})
	})
	d.button("Cancel", "Esc", d.close)
	d.say("LITERAL matches one name or * for all names. PREFIXED matches a name prefix. For CLUSTER, use LITERAL kafka-cluster.")
	d.keymap(func(e *tcell.EventKey) bool {
		if i := strings.IndexRune("utnphoe", alt(e)); i >= 0 {
			focusForm(u, form, i)
			return true
		}
		return false
	})
}

func (u *ui) prepareACLReview(d *dialog, change aclChange, ready func(adminPlan, error)) {
	go func() {
		ctx, cancel := context.WithTimeout(u.ctx, u.b.timeout)
		defer cancel()
		plan, err := u.b.prepareACL(ctx, change)
		u.postDialogUpdate(func() {
			if !d.closed {
				ready(plan, err)
			}
		})
	}()
}
