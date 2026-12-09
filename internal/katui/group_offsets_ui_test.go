package katui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kadm"
)

func TestGroupOffsetsVisibleBeforeCatchUpAndDuringRelativeReset(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	b, cluster, producer := migrationBroker(t)
	seedMigrationOffsets(t, ctx, b, producer)
	var offsets kadm.Offsets
	offsets.AddOffset(migrationTopic, 1, 2, -1)
	if err := b.admin.CommitAllOffsets(ctx, migrationGroup, offsets); err != nil {
		t.Fatal(err)
	}
	u, screen, _ := startClusterUI(t, nil, "-b", cluster.ListenAddrs()[0], "--view", "groups")
	key := func(k tcell.Key, r rune, mod tcell.ModMask) { clusterKey(t, screen, k, r, mod) }
	alt := func(r rune) { key(tcell.KeyRune, r, tcell.ModAlt) }
	enter := func() { key(tcell.KeyEnter, 0, 0) }
	waitKeyboardState(t, u, "the group list did not show both current offsets", func() bool {
		if u.current().kind != "groups" || u.selected().group != migrationGroup {
			return false
		}
		lines := strings.Split(u.groupOffsets.GetText(false), "\n")
		if len(lines) < 3 {
			return false
		}
		return strings.Join(strings.Fields(lines[1]), " ") == "1 0 "+migrationTopic &&
			strings.Join(strings.Fields(lines[2]), " ") == "2 1 "+migrationTopic
	})
	key(tcell.KeyTab, 0, 0)
	waitKeyboardState(t, u, "Tab did not focus the offsets pane", func() bool { return u.groupOffsets.HasFocus() })
	key(tcell.KeyBacktab, 0, 0)
	waitKeyboardState(t, u, "backtab did not return to the group list", func() bool { return u.table.HasFocus() })
	enter()
	waitKeyboardState(t, u, "group partition rows did not show committed offsets", func() bool {
		return u.current().kind == "group" && len(u.rows) == 2 &&
			strings.Contains(u.table.GetCell(0, 0).Text, "Committed") && u.rows[0].cells[2] == "1" && u.rows[1].cells[2] == "2"
	})
	key(tcell.KeyRune, 'a', 0)
	alt('p')
	waitKeyboardState(t, u, "reset partition picker did not show broker commits", func() bool {
		list, ok := u.app.GetFocus().(*tview.Table)
		return ok && u.modalDepth == 1 && list.GetRowCount() == 3 && list.GetCell(0, 1).Text == "Committed" &&
			strings.TrimSpace(list.GetCell(1, 1).Text) == "1" && strings.TrimSpace(list.GetCell(2, 1).Text) == "2"
	})
	alt('m')
	enter()
	key(tcell.KeyDown, 0, 0)
	key(tcell.KeyDown, 0, 0)
	enter()
	alt('v')
	key(tcell.KeyRune, '-', 0)
	key(tcell.KeyRune, '1', 0)
	waitKeyboardState(t, u, "could not type a signed relative offset", func() bool {
		value, ok := u.app.GetFocus().(*tview.InputField)
		return ok && strings.HasPrefix(value.GetLabel(), "Value") && value.GetText() == "-1"
	})
	screenHas := func(s string) bool {
		cells, width, _ := screen.GetContents()
		var text strings.Builder
		for i, cell := range cells {
			if i%width == 0 {
				text.WriteByte('\n')
			}
			text.WriteString(string(cell.Runes))
		}
		return strings.Contains(text.String(), s)
	}
	alt('n')
	waitKeyboardState(t, u, "Alt+N did not clear partitions from the value field", func() bool {
		return screenHas("0 / 2 committed partitions selected")
	})
	alt('r')
	waitKeyboardState(t, u, "review accepted an empty partition selection", func() bool {
		return u.modalDepth == 1 && screenHas("Select at least one committed partition")
	})
	alt('a')
	waitKeyboardState(t, u, "Alt+A did not select both partitions from the value field", func() bool {
		value, ok := u.app.GetFocus().(*tview.InputField)
		return ok && value.GetText() == "-1" && screenHas("2 / 2 committed partitions selected")
	})
	alt('r')
	waitKeyboardState(t, u, "relative reset review did not show both baselines and targets", func() bool {
		return screenHas("Relative change -1") && screenHas(migrationTopic+":0  1 → 0") && screenHas(migrationTopic+":1  2 → 1")
	})
	current, err := b.storedOffsets(ctx, migrationGroup)
	if err != nil || current[partKey{migrationTopic, 0}] != 1 || current[partKey{migrationTopic, 1}] != 2 {
		t.Fatalf("review changed the committed offsets: %v (%v)", current, err)
	}
	waitKeyboardState(t, u, "confirmation field was not focused", func() bool {
		confirmation, ok := u.app.GetFocus().(*tview.InputField)
		if !ok || !strings.HasPrefix(confirmation.GetLabel(), "Exact target name") {
			return false
		}
		confirmation.SetText(migrationGroup)
		return true
	})
	alt('a')
	waitKeyboardState(t, u, "Kafka did not accept the reviewed reset", func() bool {
		return strings.Contains(u.message, "Kafka accepted reset offsets")
	})
	got, err := b.storedOffsets(ctx, migrationGroup)
	p0, ok0 := got[partKey{migrationTopic, 0}]
	p1, ok1 := got[partKey{migrationTopic, 1}]
	if err != nil || !ok0 || !ok1 || p0 != 0 || p1 != 1 {
		t.Fatalf("expected commits 0 and 1, got %v (%v)", got, err)
	}
	key(tcell.KeyEscape, 0, 0)
	waitUIState(t, u, 6*time.Second, "group did not refresh after the reset", func() bool {
		return u.modalDepth == 0 && u.current().kind == "group" && len(u.rows) == 2 &&
			u.rows[0].cells[2] == "0" && u.rows[1].cells[2] == "1"
	})
}
