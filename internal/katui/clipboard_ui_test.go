package katui

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kfake"
)

func TestCopyNameAndTerminalSelectionInDeleteReview(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "test") // Exercise OSC 52 without touching the user's clipboard.
	topic := strings.Repeat("long-topic.", 10) + "end"
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, topic))
	t.Cleanup(cluster.Close)
	screen := &observedTerminal{SimulationScreen: tcell.NewSimulationScreen("UTF-8")}
	u, _ := startClusterUIWithScreen(t, nil, screen, "-b", cluster.ListenAddrs()[0])
	key := func(k tcell.Key, ch rune, mod tcell.ModMask) { clusterKey(t, screen, k, ch, mod) }
	copyName := func(mod tcell.ModMask) {
		t.Helper()
		u.post(func() { screen.clipboard = "" })
		key(tcell.KeyRune, 'y', mod)
		waitKeyboardState(t, u, "did not copy the entire topic name", func() bool { return screen.clipboard == topic })
	}
	waitKeyboardState(t, u, "topic did not load", func() bool { return u.selected().topic == topic && screen.mouse && screen.paste })
	copyName(0)
	key(tcell.KeyRune, '?', tcell.ModShift)
	waitKeyboardState(t, u, "topic commands did not offer Copy name", func() bool {
		list, ok := u.app.GetFocus().(*tview.List)
		return ok && len(list.FindItems("Copy name", "", false, false)) == 1
	})
	copyName(0)
	key(tcell.KeyRune, 'd', 0)
	waitKeyboardState(t, u, "delete did not open", func() bool { return u.modalDepth == 1 })
	copyName(tcell.ModAlt)
	key(tcell.KeyRune, 'r', tcell.ModAlt)
	var confirmation *tview.InputField
	waitKeyboardState(t, u, "review did not open", func() bool {
		confirmation, _ = u.app.GetFocus().(*tview.InputField)
		return confirmation != nil && strings.Contains(confirmation.GetLabel(), "Topic name")
	})
	copyName(tcell.ModAlt)
	key(tcell.KeyF2, 0, 0)
	waitKeyboardState(t, u, "selection should release only the mouse and leave confirmation empty", func() bool {
		return !screen.mouse && screen.paste && confirmation.HasFocus() && confirmation.GetText() == "" &&
			strings.Contains(u.status.GetText(true), "F2 Restore mouse")
	})
	// Pasted shortcut letters must go to the input field, even with mouse reporting off.
	u.app.QueueEvent(tcell.NewEventPaste(true))
	for _, ch := range topic {
		u.app.QueueEvent(tcell.NewEventKey(tcell.KeyRune, ch, 0))
	}
	u.app.QueueEvent(tcell.NewEventPaste(false))
	waitKeyboardState(t, u, "paste did not reach the confirmation field", func() bool {
		return confirmation.HasFocus() && confirmation.GetText() == topic
	})
	key(tcell.KeyF2, 0, 0)
	waitKeyboardState(t, u, "F2 did not restore the mouse", func() bool {
		return screen.mouse && screen.paste && confirmation.HasFocus() && confirmation.GetText() == topic &&
			strings.Contains(u.status.GetText(true), "F2 Select text")
	})
	key(tcell.KeyEscape, 0, 0)
	waitKeyboardState(t, u, "review did not close", func() bool { return u.modalDepth == 0 })
	if cluster.TopicInfo(topic) == nil {
		t.Fatal("copying and pasting the name deleted the topic")
	}
}

func TestTerminalSelectionCommand(t *testing.T) {
	screen := &observedTerminal{SimulationScreen: tcell.NewSimulationScreen("UTF-8")}
	u, _ := startClusterUIWithScreen(t, nil, screen, "-b", "127.0.0.1:1")
	clusterKey(t, screen, tcell.KeyRune, '?', tcell.ModShift)
	waitKeyboardState(t, u, "missing terminal selection command", func() bool {
		list, ok := u.app.GetFocus().(*tview.List)
		if !ok {
			return false
		}
		items := list.FindItems("Toggle terminal text selection", "", false, false)
		if len(items) != 1 {
			return false
		}
		list.SetCurrentItem(items[0])
		return true
	})
	clusterKey(t, screen, tcell.KeyEnter, 0, 0)
	waitKeyboardState(t, u, "running the menu command did not return to native selection", func() bool {
		return u.modalDepth == 0 && !screen.mouse && screen.paste
	})
	clusterKey(t, screen, tcell.KeyRune, '?', tcell.ModShift)
	clusterKey(t, screen, tcell.KeyF2, 0, 0)
	waitKeyboardState(t, u, "F2 did not restore the mouse inside help", func() bool {
		return u.modalDepth == 1 && screen.mouse && screen.paste
	})
}

func TestCopyNameGroupAndSearch(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "test")
	screen := &observedTerminal{SimulationScreen: tcell.NewSimulationScreen("UTF-8")}
	u, _ := startClusterUIWithScreen(t, nil, screen, "-b", "127.0.0.1:1")
	const group = "orders [blue]"
	delayed := u.clipboardRequest.Add(1)
	u.post(func() {
		u.openPicker("orders")
		u.rows = []tableRow{{group: group, topic: "orders"}}
		u.current().row = 0
		u.keys(tcell.NewEventKey(tcell.KeyRune, 'y', 0))
	})
	waitKeyboardState(t, u, "picker copied the topic instead of the group", func() bool { return screen.clipboard == group })
	// An earlier payload worker that runs late must not overwrite the name.
	u.sendClipboard(delayed, "old payload", func(string) { t.Error("stale clipboard result") })
	clusterKey(t, screen, tcell.KeyRune, '/', 0)
	clusterKey(t, screen, tcell.KeyRune, 'y', 0)
	waitKeyboardState(t, u, "search lost the letter y", func() bool {
		return u.search.GetText() == "y" && screen.clipboard == group
	})
}
