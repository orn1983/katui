package katui

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kfake"
)

func TestTopicOverridePicker(t *testing.T) {
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	draft := map[string]*string{}
	updates := 0
	u.post(func() {
		screen.SetSize(80, 24)
		u.topicOverrides(draft, func() { updates++ })
	})
	key := func(k tcell.Key) { clusterKey(t, screen, k, 0, 0) }
	alt := func(r rune) { clusterKey(t, screen, tcell.KeyRune, r, tcell.ModAlt) }
	press := func(r rune) { clusterKey(t, screen, tcell.KeyRune, r, 0) }
	setField := func(label, text string) {
		t.Helper()
		waitKeyboardState(t, u, "did not focus "+label, func() bool {
			field, ok := u.app.GetFocus().(*tview.InputField)
			if !ok || !strings.HasPrefix(field.GetLabel(), label) {
				return false
			}
			field.SetText(text)
			return true
		})
	}
	visible := func(fragment string) {
		t.Helper()
		waitKeyboardState(t, u, "missing "+fragment, func() bool {
			cells, width, _ := screen.GetContents()
			var text strings.Builder
			for i, cell := range cells {
				if i%width == 0 {
					text.WriteByte('\n')
				}
				text.WriteString(string(cell.Runes))
			}
			return strings.Contains(text.String(), fragment)
		})
	}

	press('n')
	visible("Filter settings Alt+F")
	visible("Common settings Alt+B")
	visible("compact,delete")
	alt('f')
	setField("Filter settings", "RETENTION")
	visible("Size limit per partition")
	setField("Filter settings", "10GiB")
	key(tcell.KeyDown)
	key(tcell.KeyDown)
	visible("Size limit per partition")
	key(tcell.KeyEnter)
	visible("Examples Alt+E")
	alt('e')
	visible("Example values · retention.bytes")
	visible("1073741824 bytes")
	key(tcell.KeyDown)
	key(tcell.KeyEscape)
	waitKeyboardState(t, u, "canceling examples populated the value", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		return ok && field.GetText() == "" && updates == 0
	})
	alt('e')
	key(tcell.KeyDown)
	key(tcell.KeyEnter)
	waitKeyboardState(t, u, "choosing an example should only fill the value", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		return ok && field.GetText() == "10GiB" && updates == 0
	})
	setField("Setting value", "1.5GiB")
	visible("1610612736 bytes")
	alt('s')
	waitKeyboardState(t, u, "saving did not store the exact byte count in the draft", func() bool {
		return updates == 1 && draft["retention.bytes"] != nil && *draft["retention.bytes"] == "1610612736"
	})

	press('e')
	waitKeyboardState(t, u, "editing lost the human-readable size", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		return ok && field.GetText() == "1.5 GiB"
	})
	alt('f')
	setField("Filter settings", "TOMBSTONES")
	alt('b')
	key(tcell.KeyEnter)
	visible("1mo = 30d")
	setField("Setting value", "3h")
	key(tcell.KeyEscape)
	waitKeyboardState(t, u, "cancelling the replacement changed the draft", func() bool {
		return u.modalDepth == 1 && updates == 1 && len(draft) == 1 && draft["retention.bytes"] != nil
	})

	press('n')
	alt('f')
	setField("Filter settings", "vendor.option")
	visible("No matches")
	alt('k')
	setField("Setting key", "retention.bytes")
	alt('v')
	setField("Setting value", "1GiB")
	alt('s')
	visible("already has an override")
	alt('k')
	setField("Setting key", "vendor.option")
	alt('v')
	setField("Setting value", "custom")
	alt('s')
	waitKeyboardState(t, u, "the picker blocked a custom key or overwrote an existing entry", func() bool {
		return u.modalDepth == 1 && updates == 2 &&
			draft["vendor.option"] != nil && *draft["vendor.option"] == "custom" &&
			draft["retention.bytes"] != nil && *draft["retention.bytes"] == "1610612736"
	})
}

func TestConfigureTopicExampleReview(t *testing.T) {
	const topic = "topic-example"
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, topic))
	t.Cleanup(cluster.Close)
	u, screen, _ := startClusterUI(t, nil, "-b", cluster.ListenAddrs()[0])
	u.post(func() { u.topicForm(topic, opConfig) })
	alt := func(r rune) { clusterKey(t, screen, tcell.KeyRune, r, tcell.ModAlt) }
	key := func(k tcell.Key) { clusterKey(t, screen, k, 0, 0) }
	alt('f')
	waitKeyboardState(t, u, "could not search broker settings", func() bool {
		filter, ok := u.app.GetFocus().(*tview.InputField)
		if ok {
			filter.SetText("size limit per partition")
		}
		return ok
	})
	alt('b')
	waitKeyboardState(t, u, "did not find retention.bytes by description", func() bool {
		table, ok := u.app.GetFocus().(*tview.Table)
		return ok && table.GetRowCount() == 2 && strings.TrimSpace(table.GetCell(1, 0).Text) == "retention.bytes"
	})
	key(tcell.KeyEnter)
	alt('e')
	key(tcell.KeyEnter)
	alt('r')
	waitKeyboardState(t, u, "review did not prompt for the topic name", func() bool {
		confirmation, ok := u.app.GetFocus().(*tview.InputField)
		return ok && strings.TrimSpace(confirmation.GetLabel()) == "Exact target name"
	})
	key(tcell.KeyTab)
	waitKeyboardState(t, u, "review did not show the exact byte count for the example", func() bool {
		review, ok := u.app.GetFocus().(*tview.TextView)
		return ok && strings.Contains(review.GetText(false), "1073741824 bytes")
	})
	key(tcell.KeyEscape)
	key(tcell.KeyEscape)
	waitKeyboardState(t, u, "discarding the example did not close the editor", func() bool { return u.modalDepth == 0 })
	if cluster.TopicInfo(topic).Configs["retention.bytes"] != nil {
		t.Fatal("reviewing or discarding an example changed the broker setting")
	}
}
