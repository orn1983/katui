package katui

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func TestProtobufFieldFormatter(t *testing.T) {
	schema, wire := protoTreeFixture(t,
		`syntax = "proto3"; package demo;
		message Event { bytes customer_ip = 1; bytes exporter_ip = 2; bytes token = 3; }`,
		`{"customerIp":"wAACBw==","exporterIp":"wAACCw==","token":"wAACCw=="}`)
	t.Setenv("SSH_CONNECTION", "test")
	screen := clipboardScreen{tcell.NewSimulationScreen("UTF-8"), make(chan string, 1)}
	u, _ := startClusterUIWithScreen(t, nil, screen, "-b", "127.0.0.1:1")
	r := retainedRecord(t, nil, wire)
	var p *payloadPane
	u.post(func() {
		screen.SetSize(160, 42)
		u.changeWorkspace(2)
		u.updateProfile(r.id.Topic, profile{
			Mode: "proto-tree", schema: schema.loadedSchema,
			Protobuf: &protoProfile{Path: "event.proto", Message: "demo.Event", Framing: "raw"},
		}, "")
		u.buffer(r)
		u.refreshView()
		p = u.inspector
		p.focusViewer()
	})
	wait := func(failure string, check func() bool) {
		t.Helper()
		waitKeyboardState(t, u, failure, check)
	}
	key := func(ch rune) {
		t.Helper()
		clusterKey(t, screen, tcell.KeyRune, ch, 0)
	}
	picker := func(current, address string) {
		t.Helper()
		wait("field picker did not show the current format and IP preview", func() bool {
			list, ok := u.app.GetFocus().(*tview.List)
			if !ok || list.GetItemCount() < 2 {
				return false
			}
			selected, _ := list.GetItemText(list.GetCurrentItem())
			text := schemaEditorText(screen)
			return strings.Contains(selected, current) && strings.Contains(text, "IP address (suggested)") &&
				strings.Contains(text, address) && strings.Contains(text, "Copy Base64 g") && strings.Contains(text, "Copy preview .")
		})
	}
	wait("split tree missing the field shortcut", func() bool {
		return p.tree.HasFocus() && strings.Contains(schemaEditorText(screen), "F Format field")
	})
	key('j')
	wait("first bytes field not selected", func() bool { return p.selectedByteField() != nil })
	clusterKey(t, screen, tcell.KeyRune, 'F', tcell.ModShift)
	picker("Base64", "192.0.2.7")
	key('j')
	clusterKey(t, screen, tcell.KeyEnter, 0, 0)
	wait("choosing IP lost focus, altered other fields, or changed ProtoJSON", func() bool {
		if !p.tree.HasFocus() || p.selectedByteField() == nil {
			return false
		}
		return p.tree.GetCurrentNode().GetText() == "customerIp = 192.0.2.7" &&
			strings.Contains(p.tree.GetRoot().GetChildren()[1].GetText(), "base64") &&
			strings.Contains(p.result.text, "wAACBw==")
	})
	key('z')
	wait("fullscreen tree did not inherit the selected format", func() bool {
		if len(u.modalPayloads) != 1 {
			return false
		}
		p = u.modalPayloads[0]
		return p.tree.HasFocus() && len(p.tree.GetRoot().GetChildren()) == 3 &&
			strings.Contains(p.tree.GetRoot().GetChildren()[0].GetText(), "192.0.2.7")
	})
	key('j')
	wait("fullscreen field was not selected", func() bool { return p.selectedByteField() != nil })
	for _, tc := range []struct {
		key  rune
		want string
	}{{'.', "192.0.2.7"}, {'g', "wAACBw=="}} {
		clusterKey(t, screen, tcell.KeyEnter, 0, 0)
		picker("IP address", "192.0.2.7")
		key(tc.key)
		select {
		case got := <-screen.copied:
			if got != tc.want {
				t.Fatalf("%c copied %q, want %q", tc.key, got, tc.want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%c did not copy the field", tc.key)
		}
	}
	key('F')
	picker("IP address", "192.0.2.7")
	key('a')
	wait("matching IP rule did not respect field names", func() bool {
		if !p.tree.HasFocus() || p.selectedByteField() == nil {
			return false
		}
		nodes := p.tree.GetRoot().GetChildren()
		return nodes[1].GetText() == "exporterIp = 192.0.2.11" && strings.Contains(nodes[2].GetText(), "base64")
	})
	key('/')
	for _, ch := range "192.0.2.11" {
		key(ch)
	}
	wait("formatted addresses were not searchable", func() bool {
		return len(p.treeMatches) == 1 && p.tree.GetCurrentNode() == p.tree.GetRoot().GetChildren()[1]
	})
	clusterKey(t, screen, tcell.KeyEnter, 0, 0)
	key('F')
	picker("IP address", "192.0.2.11")
	key('a')
	wait("reset did not clear the IP rule", func() bool {
		return p.tree.HasFocus() && len(u.profile(r.id.Topic).FieldFormats) == 0 &&
			strings.Contains(p.tree.GetRoot().GetChildren()[0].GetText(), "base64")
	})
}

func TestProtobufFieldFormatMouseAndLiteralPreview(t *testing.T) {
	schema, wire := protoTreeFixture(t, `syntax = "proto3"; package demo; message Event { bytes title = 1; }`,
		`{"title":"W3JlZF1uYW1lChs="}`) // "[red]name\n\x1b"
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	r := retainedRecord(t, nil, wire)
	var p *payloadPane
	u.post(func() {
		u.updateProfile(r.id.Topic, profile{
			schema:   schema.loadedSchema,
			Protobuf: &protoProfile{Path: "event.proto", Message: "demo.Event", Framing: "raw"},
		}, "")
		p = u.payloadDialog(true, []*storedRecord{r}, "proto-tree")
	})
	var x, y int
	click := func(row int) {
		t.Helper()
		for _, button := range []tcell.ButtonMask{tcell.Button1, tcell.ButtonNone} {
			if err := screen.PostEvent(tcell.NewEventMouse(x+4, y+row, button, 0)); err != nil {
				t.Fatal(err)
			}
		}
	}
	waitKeyboardState(t, u, "tree did not draw title", func() bool {
		x, y, _, _ = p.tree.GetInnerRect()
		return p.tree.HasFocus() && strings.Contains(schemaEditorText(screen), "title = base64")
	})
	click(1)
	waitKeyboardState(t, u, "click did not show a literal escaped UTF-8 preview", func() bool {
		list, ok := u.app.GetFocus().(*tview.List)
		if !ok || list.GetItemCount() != 3 {
			return false
		}
		x, y, _, _ = list.GetInnerRect()
		return strings.Contains(schemaEditorText(screen), `[red]name\n\x1b`)
	})
	click(2)
	waitKeyboardState(t, u, "click did not apply escaped UTF-8 to tree", func() bool {
		return p.tree.HasFocus() && strings.Contains(schemaEditorText(screen), `title = UTF-8 "[red]name\n\u001b"`)
	})
}

func TestProtobufRememberOnlyChosenField(t *testing.T) {
	schema, wire := protoTreeFixture(t, `syntax = "proto3"; package demo; message Event { bytes client_ip = 1; bytes server_ip = 2; }`,
		`{"clientIp":"wAACBw==","serverIp":"wAACCw=="}`)
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	record := retainedRecord(t, nil, wire)
	topic := record.id.Topic
	var pane *payloadPane
	u.post(func() {
		screen.SetSize(140, 40)
		u.updateProfile(topic, profile{
			schema: schema.loadedSchema, Protobuf: &protoProfile{Path: "event.proto", Message: "demo.Event", Framing: "raw"},
			FieldFormats: map[string]string{"demo.Event#1": "hex"},
		}, "field_formats")
		pane = u.payloadDialog(true, []*storedRecord{record}, "proto-tree")
	})
	key := func(ch rune) { clusterKey(t, screen, tcell.KeyRune, ch, 0) }
	wait := func(text string) {
		t.Helper()
		waitKeyboardState(t, u, "missing "+text, func() bool { return strings.Contains(schemaEditorText(screen), text) })
	}
	selectIP := func() {
		clusterKey(t, screen, tcell.KeyHome, 0, 0)
		key('j')
		clusterKey(t, screen, tcell.KeyEnter, 0, 0)
	}
	wait("clientIp = 0x")
	key('j')
	key('F')
	wait("Remember for this topic s")
	wait("Save in shared settings")
	key('s')
	wait("This session only")
	selectIP()
	wait("clientIp = 192.0.2.7")
	key('j')
	key('F')
	wait("This session only")
	key('s')
	clusterKey(t, screen, tcell.KeyEscape, 0, 0)
	waitKeyboardState(t, u, "canceling a format changed the remember preference", func() bool {
		return pane.tree.HasFocus() && u.profile(topic).temporaryFormats
	})
	// Another client edited a different setting while the TUI was open.
	other := loadPreferences(u.prefs.path, u.prefs.cluster)
	if err := other.edit(topic, func(saved *profile) { saved.FieldFormats["demo.Other#1"] = "utf8" }); err != nil {
		t.Fatal(err)
	}
	key('F')
	wait("This session only")
	key('s')
	selectIP()
	wait("serverIp = 192.0.2.11")
	saved := loadPreferences(other.path, other.cluster).saved(topic).FieldFormats
	want := map[string]string{"demo.Event#1": "hex", "demo.Event#2": "ip", "demo.Other#1": "utf8"}
	if !maps.Equal(saved, want) {
		t.Fatalf("saved %v, want %v", saved, want)
	}
}

func TestRememberedSchemaDefaultsToTreeAndRespectsExplicitJSON(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	path, err := filepath.Abs("event.proto")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`syntax = "proto3"; message Event { bytes ip = 1; }`), 0600); err != nil {
		t.Fatal(err)
	}
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	record := retainedRecord(t, nil, []byte{10, 4, 192, 0, 2, 7})
	topic := record.id.Topic
	u.post(func() {
		screen.SetSize(144, 40)
		u.changeWorkspace(2)
		u.buffer(record)
		u.refreshView()
		u.inspector.focusViewer()
	})
	alt := func(key rune) { clusterKey(t, screen, tcell.KeyRune, key, tcell.ModAlt) }
	edit := func() {
		t.Helper()
		clusterKey(t, screen, tcell.KeyRune, 'u', 0)
		waitKeyboardState(t, u, "schema editor missing", func() bool {
			_, ok := u.app.GetFocus().(*tview.InputField)
			return ok && strings.Contains(schemaEditorText(screen), "Remember for this topic Alt+S")
		})
	}
	edit()
	u.post(func() { u.app.GetFocus().(*tview.InputField).SetText("event.proto") })
	waitKeyboardState(t, u, "schema did not load", func() bool { return strings.Contains(schemaEditorText(screen), "Schema ready") })
	alt('s')
	alt('a')
	waitKeyboardState(t, u, "new schema did not default to tree", func() bool {
		v := u.prefs.saved(topic)
		return u.inspector.showingTree() && v.Mode == "proto-tree" && v.Protobuf != nil && v.Protobuf.Path == path
	})
	u.post(func() { u.inspector.changeMode("proto-pretty") })
	edit()
	alt('a')
	waitKeyboardState(t, u, "reapplying a schema lost the explicit JSON mode", func() bool {
		return u.modalDepth == 0 && u.prefs.saved(topic).Mode == "proto-pretty" && u.inspector.modeName == "proto-pretty"
	})
	edit()
	alt('d')
	waitKeyboardState(t, u, "forget did not clear the saved schema and mode or changed the current session", func() bool {
		v := u.prefs.saved(topic)
		return v.Protobuf == nil && v.Mode == "" && u.profile(topic).Protobuf != nil &&
			strings.Contains(schemaEditorText(screen), "Forgot the saved schema")
	})
}
