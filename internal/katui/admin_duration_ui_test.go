package katui

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/orn1983/katui/internal/topicconfig"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kfake"
)

func TestTopicDurationEditor(t *testing.T) {
	const topic, setting = "durations", "retention.ms"
	cluster := kfake.MustCluster(kfake.NumBrokers(1))
	t.Cleanup(cluster.Close)
	u, screen, _ := startClusterUI(t, nil, "-b", cluster.ListenAddrs()[0])
	u.post(func() { screen.SetSize(80, 32) })
	key := func(r rune) { screen.InjectKey(tcell.KeyRune, r, 0) }
	alt := func(r rune) { screen.InjectKey(tcell.KeyRune, r, tcell.ModAlt) }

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
	visible := func(fragment string, want bool) {
		t.Helper()
		waitKeyboardState(t, u, "unexpected screen visibility of "+fragment, func() bool {
			cells, width, _ := screen.GetContents()
			var out strings.Builder
			for i, cell := range cells {
				if i > 0 && i%width == 0 {
					out.WriteByte('\n')
				}
				if len(cell.Runes) != 0 {
					out.WriteRune(cell.Runes[0])
				} else {
					out.WriteByte(' ')
				}
			}
			return strings.Contains(out.String(), fragment) == want
		})
	}

	key('n')
	visible("Stage Alt+S", false)
	visible("Unstage Alt+U", false)
	visible("Review Alt+R", true)
	visible("Overrides Alt+O", true)
	visible("Alt+D", false)
	for _, letter := range topic {
		key(letter)
	}
	waitKeyboardState(t, u, "typing the topic name activated a shortcut", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		return ok && field.GetText() == topic
	})
	alt('f')
	setField("Replicas", "1")
	alt('o')
	visible("Topic setting overrides", true)
	key('n')
	alt('k')
	setField("Setting key", setting)
	visible("1mo = 30d", true)
	alt('v')
	setField("Setting value", "0.1ms")
	visible("resolve to whole", true)
	alt('k')
	setField("Setting key", "cleanup.policy")
	visible("1mo = 30d", false)
	alt('k')
	setField("Setting key", setting)
	alt('v')
	setField("Setting value", "6.5w")
	visible("3931200000 ms", true)
	alt('s')
	visible("These settings are part of the topic draft", true)
	if cluster.TopicInfo(topic) != nil {
		t.Fatal("saving an override created the topic before review")
	}
	clusterKey(t, screen, tcell.KeyEscape, 0, 0)
	alt('r')
	visible("Review · Create topic", true)
	visible("3931200000 ms", true)
	visible("Exact target name", false)
	clusterKey(t, screen, tcell.KeyEscape, 0, 0)
	waitKeyboardState(t, u, "back from review did not preserve the draft", func() bool {
		return u.modalDepth == 1
	})
	alt('n')
	waitKeyboardState(t, u, "back from review lost the topic name", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		return ok && field.GetText() == topic
	})
	alt('r')
	visible("3931200000 ms", true)
	if cluster.TopicInfo(topic) != nil {
		t.Fatal("review created the topic")
	}
	alt('a')
	visible("Created topic "+topic, true)
	if info := cluster.TopicInfo(topic); info == nil || info.Configs[setting] == nil || *info.Configs[setting] != "3931200000" {
		t.Fatalf("Create topic did not apply %s: %+v", setting, info)
	}

	waitKeyboardState(t, u, "create review did not close", func() bool { return u.modalDepth == 0 })
	// Open the same editor directly so the test does not depend on the
	// independently cached topic list picking up the new topic.
	openSettings := func() {
		u.post(func() { u.topicForm(topic, opConfig) })
		visible("Discard Esc", true)
		visible("Review Alt+R", true)
		visible("Stage Alt+S", false)
		visible("Unstage Alt+U", false)
	}
	choose := func(name string, check func(*tview.Table, int) bool) {
		t.Helper()
		alt('f')
		setField("Filter settings", name)
		alt('b')
		waitKeyboardState(t, u, "could not select "+name, func() bool {
			table, ok := u.app.GetFocus().(*tview.Table)
			if !ok {
				return false
			}
			for row := 1; row < table.GetRowCount(); row++ {
				if strings.TrimSpace(table.GetCell(row, 0).Text) == name {
					table.Select(row, 0)
					return check == nil || check(table, row)
				}
			}
			return false
		})
		clusterKey(t, screen, tcell.KeyEnter, 0, 0)
	}
	unchanged := func() bool {
		info := cluster.TopicInfo(topic)
		return info != nil && info.Configs[setting] != nil && *info.Configs[setting] == "3931200000" &&
			info.Configs["cleanup.policy"] == nil
	}

	openSettings()
	choose(setting, func(table *tview.Table, row int) bool {
		return strings.Contains(table.GetCell(row, 1).Text, "mo") &&
			strings.TrimSpace(table.GetCell(row, 2).Text) == "3931200000"
	})
	waitKeyboardState(t, u, "editing the rounded duration changed its millisecond value", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		if !ok {
			return false
		}
		raw, err := topicconfig.Parse(setting, field.GetText())
		return err == nil && raw == "3931200000"
	})
	alt('d')
	visible("→ Broker default", true)
	alt('r')
	visible("inherit broker default", true)
	visible("Back Esc", true)
	clusterKey(t, screen, tcell.KeyEscape, 0, 0)
	visible("→ Broker default", true)
	alt('d')
	visible("→ Broker default", false)
	alt('v')
	setField("Setting value", "0.1ms")
	alt('r')
	visible("retention.ms · duration must resolve to whole", true)
	visible("Review · "+opConfig, false)

	setField("Setting value", "1.2d")
	visible("103680000 ms", true)
	choose("cleanup.policy", nil)
	setField("Setting value", "compact")
	visible("Changed settings  2", true)
	if !unchanged() {
		t.Fatal("editing settings applied a change before review")
	}
	alt('r')
	visible("Review · "+opConfig, true)
	visible("Apply Alt+A", true)
	visible("103680000 ms", true)
	visible("cleanup.policy", true)
	visible("compact", true)
	if !unchanged() {
		t.Fatal("review applied a settings change")
	}
	clusterKey(t, screen, tcell.KeyEscape, 0, 0)
	choose(setting, func(table *tview.Table, row int) bool {
		return strings.HasPrefix(table.GetCell(row, 1).Text, "→ 1.2d")
	})
	waitKeyboardState(t, u, "returning from review lost the edited value", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		return ok && field.GetText() == "1.2d"
	})
	clusterKey(t, screen, tcell.KeyEscape, 0, 0)
	waitKeyboardState(t, u, "discarding changes did not close the editor", func() bool { return u.modalDepth == 0 })
	if !unchanged() {
		t.Fatal("discarding changes wrote to Kafka")
	}

	openSettings()
	choose(setting, nil)
	setField("Setting value", "1.2d")
	choose("cleanup.policy", nil)
	setField("Setting value", "compact")
	alt('r')
	visible("103680000 ms", true)
	setField("Exact target name", strings.TrimSuffix(topic, "s"))
	alt('a') // An incomplete confirmation must leave the field editable.
	key('s')
	waitKeyboardState(t, u, "confirmation lost focus or swallowed the final letter", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		return ok && field.GetText() == topic
	})
	alt('a')
	visible("Kafka accepted "+strings.ToLower(opConfig), true)
	waitKeyboardState(t, u, "Apply did not close the draft after success", func() bool { return u.modalDepth == 0 })
	if info := cluster.TopicInfo(topic); info == nil || info.Configs[setting] == nil || *info.Configs[setting] != "103680000" ||
		info.Configs["cleanup.policy"] == nil || *info.Configs["cleanup.policy"] != "compact" {
		t.Fatalf("Apply did not write both reviewed values: %+v", info)
	}
}
