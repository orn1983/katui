package katui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func schemaEditorText(screen tcell.SimulationScreen) string {
	cells, _, _ := screen.GetContents()
	var text strings.Builder
	for _, cell := range cells {
		text.WriteString(string(cell.Runes))
	}
	return text.String()
}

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
			text := schemaEditorText(screen)
			for _, label := range labels {
				if !strings.Contains(text, label) {
					return false
				}
			}
			return true
		})
	}
	footer("Browse Alt+B", "Add folder Alt+I", "Apply Alt+A", "Cancel Esc")
	u.post(func() {
		if strings.Contains(schemaEditorText(screen), "Alt+L") {
			t.Error("schema editor still advertises manual loading")
		}
	})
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

func TestSchemaEditorReloadsTypedPathAndImports(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "imports")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "events.proto")
	for file, source := range map[string]string{
		path:                              `syntax = "proto3"; import "kind.proto"; message Event { Kind kind = 1; } message Audit {}`,
		filepath.Join(root, "kind.proto"): `syntax = "proto3"; enum Kind { UNKNOWN = 0; }`,
	} {
		if err := os.WriteFile(file, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	altKey := func(key rune) { clusterKey(t, screen, tcell.KeyRune, key, tcell.ModAlt) }
	var field *tview.InputField
	u.post(func() {
		u.changeWorkspace(2)
		u.inspector.protoEditor("events")
		field = u.app.GetFocus().(*tview.InputField)
		field.SetText(path)
	})
	waitStatus := func(want string) {
		t.Helper()
		waitKeyboardState(t, u, "missing schema status: "+want, func() bool {
			return u.modalDepth == 1 && strings.Contains(schemaEditorText(screen), want)
		})
	}
	waitStatus("choose an import folder")
	clusterKey(t, screen, tcell.KeyTab, 0, 0)
	var imports *tview.TextArea
	waitKeyboardState(t, u, "could not edit import folders", func() bool {
		imports, _ = u.app.GetFocus().(*tview.TextArea)
		return imports != nil
	})
	u.post(func() { imports.SetText(root, true) })
	waitStatus("Schema ready")
	altKey('m')
	waitKeyboardState(t, u, "expected both parsed message types", func() bool {
		types, ok := u.app.GetFocus().(*tview.DropDown)
		return ok && types.GetOptionCount() == 2
	})
	clusterKey(t, screen, tcell.KeyEnter, 0, 0)
	clusterKey(t, screen, tcell.KeyDown, 0, 0)
	clusterKey(t, screen, tcell.KeyEnter, 0, 0)
	altKey('p')
	waitKeyboardState(t, u, "could not return to path", func() bool { return u.app.GetFocus() == field })
	u.post(func() { imports.SetText("", true) })
	altKey('a')
	waitStatus("choose an import folder")
	u.post(func() {
		imports.SetText(root, true)
		field.SetText(filepath.Join(dir, "missing.proto"))
		field.SetText(path)
	})
	waitStatus("Schema ready")
	altKey('a')
	waitKeyboardState(t, u, "latest valid schema and selected type were not applied", func() bool {
		cfg := u.profile("events").Protobuf
		return u.modalDepth == 0 && cfg != nil && cfg.Path == path && cfg.Message == "Event" &&
			len(cfg.Include) == 1 && cfg.Include[0] == root
	})
}
