package katui

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func TestInspectorAutoloadPerTopic(t *testing.T) {
	store := newPayloadStore(t.TempDir(), payloadQuota)
	t.Cleanup(store.close)
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	value := []byte(`{"body":"` + strings.Repeat("x", 65536) + `","tail":42}`)
	first, second, other := retainedRecord(t, store, value), retainedRecord(t, store, value), retainedRecord(t, store, value)
	second.id.offset, other.id.Topic = 1, "other"
	u.post(func() {
		u.updateProfile("events", profile{Mode: "pretty"}, "mode")
		u.changeWorkspace(2)
		for _, r := range []*storedRecord{first, second, other} {
			u.buffer(r)
		}
		u.refreshView()
	})
	waitKeyboardState(t, u, "the default inspector should only show the prefix", func() bool {
		p := u.inspector
		return p.result.incomplete && p.document.text == string(first.value) &&
			strings.Contains(p.navigation.GetText(true), "Shift+L Autoload large messages [ ]")
	})
	clusterKey(t, screen, tcell.KeyRune, 'L', tcell.ModShift)
	waitKeyboardState(t, u, "Shift+L did not decode the retained JSON", func() bool {
		p := u.inspector
		return !p.result.incomplete && strings.Contains(p.document.text, `"tail": 42`) &&
			strings.Contains(p.navigation.GetText(true), "Autoload large messages [x]") && len(u.payloadJobs) == 0
	})
	u.post(func() {
		saved := loadPreferences(u.prefs.path, u.prefs.cluster).topic("events")
		if !saved.AutoloadLarge || saved.Mode != "pretty" {
			t.Error("autoload was not saved alongside the existing format")
		}
		// Move off the second record before its timer starts the decoder.
		u.table.Select(2, 0)
		u.table.Select(3, 0)
	})
	waitKeyboardState(t, u, "autoload leaked into another topic or retained a canceled file", func() bool {
		return u.pinned == other && u.inspector.result.incomplete && len(u.payloadJobs) == 0 &&
			strings.Contains(u.inspector.navigation.GetText(true), "Autoload large messages [ ]")
	})
	clusterKey(t, screen, tcell.KeyRune, 'k', 0)
	waitKeyboardState(t, u, "returning to the topic failed to autoload", func() bool {
		return u.pinned == second && strings.Contains(u.inspector.document.text, `"tail": 42`)
	})
	u.post(func() { u.payloadDialog(false, []*storedRecord{second, other}, "pretty") })
	waitKeyboardState(t, u, "comparison did not apply each column's topic setting", func() bool {
		p := u.activePayloadPane()
		return p.pair != nil && !p.rendering && strings.Contains(p.document.text, `"tail": 42`) &&
			p.pair.result.incomplete && p.pair.document.text == string(other.value)
	})
	clusterKey(t, screen, tcell.KeyEscape, 0, 0)
	clusterKey(t, screen, tcell.KeyRune, '?', 0)
	waitKeyboardState(t, u, "autoload is missing from Commands", func() bool {
		list, ok := u.app.GetFocus().(*tview.List)
		return ok && len(list.FindItems(autoloadLabel, "", false, false)) == 1
	})
	clusterKey(t, screen, tcell.KeyRune, 'L', tcell.ModShift)
	waitKeyboardState(t, u, "disabling autoload did not restore the preview", func() bool {
		return u.modalDepth == 0 && u.inspector.result.incomplete && !u.profile("events").AutoloadLarge &&
			u.inspector.document.text == string(second.value)
	})
}

func TestInspectorAutoloadKeepsFullViewBudgets(t *testing.T) {
	store := newPayloadStore(t.TempDir(), payloadQuota)
	t.Cleanup(store.close)
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1", "--structured-input-mib", "1", "--rendered-output-mib", "1")
	r := retainedRecord(t, store, []byte(`{"body":"`+strings.Repeat("x", 1<<20)+`","tail":42}`))
	u.post(func() {
		u.updateProfile("events", profile{Mode: "tree"}, "")
		u.changeWorkspace(2)
		u.buffer(r)
		u.refreshView()
	})
	clusterKey(t, screen, tcell.KeyRune, 'i', 0)
	clusterKey(t, screen, tcell.KeyRune, 'L', 0)
	waitKeyboardState(t, u, "focused inspector did not respect the configured budgets", func() bool {
		p := u.inspector
		return u.profile("events").AutoloadLarge && p.viewer.HasFocus() && !p.rendering && p.result.incomplete &&
			p.result.tree == nil && len(p.document.text) <= 1<<20 && strings.Contains(p.result.warning, "structured input exceeds")
	})
}

func TestScrollingDefersPreviewAndCopiesCurrentRecord(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "test")
	screen := clipboardScreen{tcell.NewSimulationScreen("UTF-8"), make(chan string, 1)}
	u, _ := startClusterUIWithScreen(t, nil, screen, "-b", "127.0.0.1:1")
	records := make([]*storedRecord, 3)
	for i, value := range []string{"first", "second", "third"} {
		records[i] = retainedRecord(t, nil, []byte(value))
		records[i].id.offset = int64(i)
	}
	u.post(func() {
		u.changeWorkspace(2)
		for _, r := range records {
			u.buffer(r)
		}
		u.refreshView()
		if !u.inspector.rendering || u.inspector.previewTimer != nil {
			t.Error("the first visible record did not start rendering immediately")
		}
	})
	waitKeyboardState(t, u, "first preview never appeared", func() bool {
		return u.inspector.viewer.doc.text == "first"
	})
	u.post(func() {
		p := u.inspector
		for _, row := range []int{2, 3, 2} {
			u.table.Select(row, 0)
			if u.pinned != records[row-1] || len(p.records) != 1 || p.records[0] != u.pinned {
				t.Error("selection did not bind the highlighted record immediately")
			}
			if p.previewTimer == nil || len(u.payloadJobs) != 0 || p.viewer.doc.text != "" || p.metadata.GetText(false) != "" || p.status.GetText(false) != "" {
				t.Error("scrolling retained the previous record or flashed a loading status")
			}
		}
	})
	waitKeyboardState(t, u, "settled selection did not render", func() bool {
		return u.inspector.viewer.doc.text == "second"
	})
	u.post(func() {
		u.table.Select(3, 0)
		u.inspector.copyView()
		if !u.inspector.rendering || u.inspector.previewTimer != nil {
			t.Error("Copy View did not start preparing the current record immediately")
		}
		u.table.Select(1, 0)
	})
	select {
	case got := <-screen.copied:
		if got != "third" {
			t.Fatalf("Copy View copied %q instead of the selected record", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the pending preview never reached the clipboard")
	}
	waitKeyboardState(t, u, "the clipboard render replaced the new selection", func() bool {
		return u.inspector.viewer.doc.text == "first" && len(u.payloadJobs) == 0
	})
	u.post(func() {
		u.table.Select(2, 0)
		u.inspector.copyView()
		u.table.Select(3, 0)
		u.inspector.copyValue()
	})
	select {
	case got := <-screen.copied:
		if got != "third" {
			t.Fatalf("superseded render copied %q after a newer copy request", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("newer raw copy never reached the clipboard")
	}
	clusterKey(t, screen, tcell.KeyRune, 'z', 0)
	clusterKey(t, screen, tcell.KeyRune, 'k', 0)
	clusterKey(t, screen, tcell.KeyRune, copyViewKey, 0)
	select {
	case got := <-screen.copied:
		if got != "second" {
			t.Fatalf("zoomed list copied %q, want the highlighted second record", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Copy View from the zoomed list never reached the clipboard")
	}
	waitKeyboardState(t, u, "copying in list zoom displayed the inspector", func() bool {
		return u.tableZoom && u.table.HasFocus() && u.inspector.viewer.doc.text == ""
	})
	clusterKey(t, screen, tcell.KeyRune, 'z', 0)
	waitKeyboardState(t, u, "the split did not restore its current payload", func() bool {
		return u.inspector.viewer.doc.text == "second"
	})
	u.post(func() {
		u.search.SetText("no matching message")
		u.inspector.copyView()
		if u.pinned != nil || len(u.inspector.records) != 0 || u.inspector.viewer.doc.text != "" || u.message != "Select a record first" {
			t.Error("an empty filtered list still exposed the previous payload")
		}
		u.search.SetText("third")
	})
	waitKeyboardState(t, u, "a matching filter did not restore the selected preview", func() bool {
		return u.pinned == records[2] && u.inspector.viewer.doc.text == "third"
	})
}

func TestSettledPreviewPublishesInOneUpdate(t *testing.T) {
	u := newUI(t.Context(), &broker{})
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(screen.Fini)
	u.screen = screen
	close(u.screenReady)
	t.Cleanup(func() { close(u.shuttingDown) })
	first := retainedRecord(t, nil, []byte("first"))
	second := retainedRecord(t, nil, []byte("second"))
	second.id.offset = 42
	p := u.newPayloadPane(false, false, []*storedRecord{first})
	p.setRecord(second)
	select {
	case publish := <-u.updates:
		publish()
	case <-time.After(3 * time.Second):
		t.Fatal("preview failed to publish")
	}
	if p.viewer.doc.text != "second" || !strings.Contains(p.metadata.GetText(false), "@42 ") || p.rendering {
		t.Fatal("the first update after the scroll delay must present both metadata and payload")
	}
}
