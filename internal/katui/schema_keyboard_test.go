package katui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func TestSchemaPickerShortcutsFromTextFields(t *testing.T) {
	dir := t.TempDir()
	importRoot := filepath.Join(dir, "imports")
	if err := os.Mkdir(importRoot, 0700); err != nil {
		t.Fatal(err)
	}
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	u.post(func() {
		screen.SetSize(80, 24)
		u.changeWorkspace(2)
		u.inspector.protoEditor("events")
	})
	altKey := func(key rune) { clusterKey(t, screen, tcell.KeyRune, key, tcell.ModAlt) }
	footer := func(labels ...string) {
		t.Helper()
		waitKeyboardState(t, u, "missing footer labels: "+strings.Join(labels, ", "), func() bool {
			cells, _, _ := screen.GetContents()
			var text strings.Builder
			for _, c := range cells {
				text.WriteString(string(c.Runes))
			}
			for _, label := range labels {
				if !strings.Contains(text.String(), label) {
					return false
				}
			}
			return true
		})
	}
	footer("Browse Alt+B", "Add folder Alt+I", "Load Alt+L", "Apply Alt+A", "Cancel Esc")
	for _, key := range "ab" {
		clusterKey(t, screen, tcell.KeyRune, key, 0)
	}
	waitKeyboardState(t, u, "plain shortcut letters were not inserted into the schema path", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		return ok && field.GetText() == "ab"
	})
	u.post(func() { u.app.GetFocus().(*tview.InputField).SetText(filepath.Join(dir, "event.proto")) })
	altKey('i')
	waitKeyboardState(t, u, "Alt+I did not open the import folder list", func() bool {
		table, ok := u.app.GetFocus().(*tview.Table)
		return ok && table.GetRowCount() == 3
	})
	footer("Filter /", "Open Alt+O", "Choose Alt+S", "Up Alt+U", "Home Alt+H", "Hidden Alt+.", "Back Esc")
	clusterKey(t, screen, tcell.KeyRune, '/', tcell.ModShift)
	clusterKey(t, screen, tcell.KeyRune, 'o', 0)
	waitKeyboardState(t, u, "/ did not focus the filter before typing", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		return ok && strings.HasPrefix(field.GetLabel(), "Filter ") && field.GetText() == "o"
	})
	altKey('p')
	waitKeyboardState(t, u, "Alt+P did not focus the browser path", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		return ok && strings.HasPrefix(field.GetLabel(), "Path ") && field.GetText() == dir
	})
	u.post(func() { u.app.GetFocus().(*tview.InputField).SetText("imports") })
	clusterKey(t, screen, tcell.KeyRune, '/', tcell.ModShift)
	waitKeyboardState(t, u, "/ did not remain a path separator while editing Path", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		return ok && strings.HasPrefix(field.GetLabel(), "Path ") && field.GetText() == "imports/"
	})
	altKey('s')
	waitKeyboardState(t, u, "Alt+S did not choose the folder entered in Path", func() bool {
		folders, ok := u.app.GetFocus().(*tview.TextArea)
		return ok && folders.GetText() == importRoot && u.modalDepth == 1
	})
}
