package katui

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kmsg"
)

func TestACLBrowserRemainsResponsiveWithoutAuthorizer(t *testing.T) {
	cluster := kfake.MustCluster(kfake.NumBrokers(1))
	t.Cleanup(cluster.Close)
	u, screen, _ := startClusterUI(t, nil, "-b", cluster.ListenAddrs()[0])
	u.post(func() { screen.SetSize(160, 42) })
	clusterKey(t, screen, tcell.KeyRune, '5', 0)
	var x, y int
	waitKeyboardState(t, u, "ACL browser did not show the missing authorizer", func() bool {
		table, ok := u.app.GetFocus().(*tview.Table)
		if !ok || u.workspace != aclsWorkspace || u.modalDepth != 0 {
			return false
		}
		rows, _ := table.GetSelectable()
		if rows || table.GetRowCount() != 1 {
			return false
		}
		tx, ty, tw, th := table.GetRect()
		if tw < 10 || th < 5 {
			return false
		}
		cells, width, _ := screen.GetContents()
		var status strings.Builder
		for _, cell := range cells[(ty+th)*width : (ty+th+1)*width] {
			status.WriteString(string(cell.Runes))
		}
		x, y = tx+tw-2, ty+th-2
		return strings.Contains(status.String(), "Kafka has no authorizer configured")
	})
	clusterKey(t, screen, tcell.KeyRune, 'n', 0)
	for _, button := range []tcell.ButtonMask{tcell.Button1, tcell.ButtonNone} {
		if err := screen.PostEvent(tcell.NewEventMouse(x, y, button, 0)); err != nil {
			t.Fatal(err)
		}
	}
	clusterKey(t, screen, tcell.KeyDown, 0, 0)
	clusterKey(t, screen, tcell.KeyUp, 0, 0)
	clusterKey(t, screen, tcell.KeyRune, '2', 0)
	waitKeyboardState(t, u, "blank ACL table blocked switching to Consumer Groups", func() bool {
		return u.workspace == 1 && u.modalDepth == 0 && u.table.HasFocus()
	})
}

func TestACLBrowserCreateEditAndDelete(t *testing.T) {
	cluster, config := aclTestCluster(t)
	u, screen, _ := startClusterUI(t, nil, "-b", cluster.ListenAddrs()[0], "--client-config", config)
	_, id, err := u.b.metadataBroker(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	neighbor := aclBinding{kind: kmsg.ACLResourceTypeTopic, resource: "parcels", pattern: kmsg.ACLResourcePatternTypeLiteral,
		principal: "User:other", host: "*", operation: kmsg.ACLOperationRead, permission: kmsg.ACLPermissionTypeAllow}
	if err := u.b.createACL(t.Context(), id, neighbor); err != nil {
		t.Fatal(err)
	}
	key := func(k tcell.Key, r rune, mod tcell.ModMask) { clusterKey(t, screen, k, r, mod) }
	waitTable := func(rows int, operation string) {
		t.Helper()
		waitKeyboardState(t, u, operation+" did not show the expected ACL rows", func() bool {
			table, ok := u.app.GetFocus().(*tview.Table)
			return ok && u.workspace == aclsWorkspace && u.modalDepth == 0 && table.GetRowCount() == rows+1
		})
	}
	setField := func(shortcut rune, label, text string) {
		t.Helper()
		key(tcell.KeyRune, shortcut, tcell.ModAlt)
		waitKeyboardState(t, u, "could not focus "+label, func() bool {
			input, ok := u.app.GetFocus().(*tview.InputField)
			return ok && strings.HasPrefix(input.GetLabel(), label)
		})
		u.post(func() { u.app.GetFocus().(*tview.InputField).SetText(text) })
	}
	choose := func(shortcut rune, index int) {
		t.Helper()
		key(tcell.KeyRune, shortcut, tcell.ModAlt)
		key(tcell.KeyEnter, 0, 0)
		key(tcell.KeyHome, 0, 0)
		for range index {
			key(tcell.KeyDown, 0, 0)
		}
		key(tcell.KeyEnter, 0, 0)
	}
	waitReview := func() {
		t.Helper()
		waitKeyboardState(t, u, "ACL confirmation did not load", func() bool {
			input, ok := u.app.GetFocus().(*tview.InputField)
			return ok && strings.TrimSpace(input.GetLabel()) == "Confirmation"
		})
	}
	apply := func(phrase string, rows int) {
		t.Helper()
		u.post(func() { u.app.GetFocus().(*tview.InputField).SetText(phrase) })
		key(tcell.KeyRune, 'a', tcell.ModAlt)
		waitKeyboardState(t, u, "Kafka did not acknowledge "+phrase, func() bool {
			return strings.Contains(u.message, "Kafka accepted "+strings.ToLower(phrase))
		})
		key(tcell.KeyEscape, 0, 0)
		waitTable(rows, phrase)
	}

	key(tcell.KeyRune, '/', 0)
	key(tcell.KeyRune, '5', 0)
	waitKeyboardState(t, u, "5 interrupted typing in the workspace search", func() bool {
		return u.modalDepth == 0 && u.search.HasFocus() && u.search.GetText() == "5"
	})
	key(tcell.KeyEscape, 0, 0)
	key(tcell.KeyRune, '5', 0)
	waitTable(1, "opening Kafka ACLs with 5")
	u.post(func() {
		table := u.app.GetFocus().(*tview.Table)
		principal, permission := table.GetCell(1, 0), table.GetCell(1, 3)
		color := permission.Color
		if permission.Style != tcell.StyleDefault {
			color, _, _ = permission.Style.Decompose()
		}
		if strings.TrimSpace(principal.Text) != "User:other" || strings.TrimSpace(permission.Text) != "ALLOW" ||
			color != tcell.ColorLightGreen {
			t.Errorf("ACL row showed principal %q and permission %q in %s", principal.Text, permission.Text, color)
		}
	})
	key(tcell.KeyRune, 'n', 0)
	waitKeyboardState(t, u, "New ACL did not start on the principal field", func() bool {
		input, ok := u.app.GetFocus().(*tview.InputField)
		return ok && strings.HasPrefix(input.GetLabel(), "Principal")
	})
	u.post(func() { u.app.GetFocus().(*tview.InputField).SetText("User:alice") })
	setField('n', "Resource", "parcels")
	setField('h', "Host", "*")
	choose('o', 1) // READ
	choose('e', 0) // ALLOW
	key(tcell.KeyRune, 'r', tcell.ModAlt)
	waitReview()
	u.post(func() { u.app.GetFocus().(*tview.InputField).SetText("parcels") })
	key(tcell.KeyRune, 'a', tcell.ModAlt)
	waitReview()
	apply("CREATE ACL", 2)

	key(tcell.KeyRune, '/', 0)
	waitKeyboardState(t, u, "slash did not focus the ACL filter", func() bool {
		input, ok := u.app.GetFocus().(*tview.InputField)
		return ok && strings.HasPrefix(input.GetLabel(), "Filter")
	})
	u.post(func() { u.app.GetFocus().(*tview.InputField).SetText("User:alice") })
	key(tcell.KeyEnter, 0, 0)
	waitTable(1, "filtering by principal")
	key(tcell.KeyRune, 'e', 0)
	choose('o', 2) // WRITE
	key(tcell.KeyRune, 'r', tcell.ModAlt)
	waitReview()
	apply("REPLACE ACL", 1)
	waitKeyboardState(t, u, "the replacement did not update the selected ACL row", func() bool {
		table := u.app.GetFocus().(*tview.Table)
		return strings.TrimSpace(table.GetCell(1, 4).Text) == "WRITE"
	})

	key(tcell.KeyRune, 'd', 0)
	waitReview()
	apply("DELETE ACL", 0)
	bindings, err := u.b.listACLs(t.Context())
	if err != nil || len(bindings) != 1 || bindings[0] != neighbor {
		t.Fatalf("deleting one ACL changed the neighboring binding: %+v, %v", bindings, err)
	}
}
