package katui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kgo"
)

func TestChooseSchemaAfterProtobufDecodeFailure(t *testing.T) {
	schemaPath := filepath.Join(t.TempDir(), "event.proto")
	if err := os.WriteFile(schemaPath, []byte(`syntax = "proto3"; message Event { string id = 1; }`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"proto-pretty", "proto-tree"} {
		t.Run(mode, func(t *testing.T) {
			u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
			record := retainedRecord(t, nil, []byte{0xff})
			var pane *payloadPane
			u.post(func() {
				u.changeWorkspace(2)
				u.updateProfile(record.id.Topic, profile{Mode: mode, Protobuf: &protoProfile{Path: schemaPath, Message: "Event", Framing: "raw"}}, "")
				u.buffer(record)
				u.refreshView()
				pane = u.inspector
				if mode == "proto-tree" {
					pane = u.fullscreenRecord()
				}
			})
			screenHas := func(label string) bool {
				cells, _, _ := screen.GetContents()
				var text strings.Builder
				for _, cell := range cells {
					text.WriteString(string(cell.Runes))
				}
				return strings.Contains(text.String(), label)
			}
			waitKeyboardState(t, u, "failed payload did not show the schema action", func() bool {
				return strings.Contains(pane.result.warning, "wire-format") && screenHas("Schema u") && screenHas("Type T") &&
					screenHas("u Schema editor") && screenHas("Alt+B Browse files")
			})
			baseDepth := 0
			if mode == "proto-tree" {
				baseDepth = 1
			}
			clusterKey(t, screen, tcell.KeyRune, 'b', tcell.ModAlt)
			waitKeyboardState(t, u, "Alt+B did not browse from the Protobuf view", func() bool {
				files, ok := u.app.GetFocus().(*tview.Table)
				return ok && u.modalDepth == baseDepth+1 && files.GetRowCount() > 1 && screenHas("Choose schema file")
			})
			clusterKey(t, screen, tcell.KeyEscape, 0, 0)
			waitKeyboardState(t, u, "canceling the direct browser did not return to the viewer", func() bool {
				return u.modalDepth == baseDepth && screenHas("Alt+B Browse files")
			})
			clusterKey(t, screen, tcell.KeyRune, 'b', tcell.ModAlt)
			waitKeyboardState(t, u, "direct browser did not select the current schema", func() bool {
				files, ok := u.app.GetFocus().(*tview.Table)
				if !ok || u.modalDepth != baseDepth+1 {
					return false
				}
				row, _ := files.GetSelection()
				return row > 0 && strings.TrimSpace(files.GetCell(row, 0).Text) == "event.proto"
			})
			clusterKey(t, screen, tcell.KeyEnter, 0, 0)
			waitKeyboardState(t, u, "choosing the file did not load it in the schema editor", func() bool {
				field, ok := u.app.GetFocus().(*tview.InputField)
				return ok && u.modalDepth == baseDepth+1 && field.GetText() == schemaPath && screenHas("Schema ready")
			})
			clusterKey(t, screen, tcell.KeyEscape, 0, 0)
			clusterKey(t, screen, tcell.KeyRune, 'u', 0)
			waitKeyboardState(t, u, "u did not open the editor for the current schema", func() bool {
				field, ok := u.app.GetFocus().(*tview.InputField)
				return ok && field.GetText() == schemaPath && screenHas("Browse Alt+B")
			})
			clusterKey(t, screen, tcell.KeyRune, 'b', tcell.ModAlt)
			waitKeyboardState(t, u, "Alt+B did not open the schema file picker", func() bool {
				files, ok := u.app.GetFocus().(*tview.Table)
				return ok && files.GetRowCount() > 1 && screenHas("Choose schema file")
			})
			clusterKey(t, screen, tcell.KeyEscape, 0, 0)
			clusterKey(t, screen, tcell.KeyEscape, 0, 0)
			clusterKey(t, screen, tcell.KeyRune, 'm', 0)
			clusterKey(t, screen, tcell.KeyHome, 0, 0)
			clusterKey(t, screen, tcell.KeyEnter, 0, 0)
			waitKeyboardState(t, u, "Raw mode retained the Protobuf schema action", func() bool {
				return pane.modeName == "raw" && !pane.rendering && !screenHas("Schema u") && !screenHas("Type T") &&
					!screenHas("Alt+B Browse files")
			})
		})
	}
}

func TestProtobufTypeSwitchesInPlace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.proto")
	schema := `syntax = "proto3"; package parcel;
message Audit { string summary = 1; }
message Dispatch { string destination = 1; }`
	if err := os.WriteFile(path, []byte(schema), 0600); err != nil {
		t.Fatal(err)
	}
	for _, view := range []string{"split", "fullscreen", "comparison"} {
		t.Run(view, func(t *testing.T) {
			u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
			record, err := saveRecord(&kgo.Record{
				Topic: "events", Value: []byte("\x0a\x06Harbor"),
				Headers: []kgo.RecordHeader{{Key: "schema", Value: []byte("parcel.Dispatch")}},
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			topic := record.id.Topic
			var pane *payloadPane
			u.post(func() {
				screen.SetSize(144, 40)
				u.changeWorkspace(2)
				u.updateProfile(topic, profile{Mode: "proto-pretty", Protobuf: &protoProfile{
					Path: path, Message: "parcel.Audit", Framing: "raw",
				}}, "protobuf")
				u.buffer(record)
				u.refreshView()
				pane = u.inspector
				switch view {
				case "fullscreen":
					pane = u.fullscreenRecord()
				case "comparison":
					pane = u.payloadDialog(false, []*storedRecord{record}, "proto-pretty")
				}
			})
			waitKeyboardState(t, u, "expected the header type after loading the saved schema", func() bool {
				_, label := pane.protoType.GetCurrentOption()
				return !pane.rendering && label == "Auto" && strings.Contains(pane.protoTypeSuffix, "Dispatch") &&
					strings.Contains(pane.result.text, `"destination": "Harbor"`)
			})
			depth := 0
			if view != "split" {
				depth = 1
			}
			open := func() {
				t.Helper()
				clusterKey(t, screen, tcell.KeyRune, 'T', tcell.ModShift)
				waitKeyboardState(t, u, "message type options did not draw inline", func() bool {
					if !pane.protoType.IsOpen() || !pane.protoType.HasFocus() || u.modalDepth != depth {
						return false
					}
					cells, _, _ := screen.GetContents()
					var text strings.Builder
					for _, c := range cells {
						text.WriteString(string(c.Runes))
					}
					return strings.Contains(text.String(), "parcel.Dispatch")
				})
			}
			open()
			clusterKey(t, screen, tcell.KeyDown, 0, 0)
			u.post(pane.focusViewer)
			open()
			u.post(func() {
				if u.profile(topic).protoOverride != "" {
					t.Error("reopening the dropdown after focus moved applied the highlighted type")
				}
			})
			clusterKey(t, screen, tcell.KeyEscape, 0, 0)
			waitKeyboardState(t, u, "Escape changed the selection or left the current view", func() bool {
				return !pane.protoType.IsOpen() && pane.viewer.HasFocus() && u.modalDepth == depth &&
					u.profile(topic).protoOverride == ""
			})
			open()
			for _, r := range "parcel.A" {
				clusterKey(t, screen, tcell.KeyRune, r, 0)
			}
			clusterKey(t, screen, tcell.KeyEnter, 0, 0)
			waitKeyboardState(t, u, "type-ahead selection did not refresh the same view", func() bool {
				return !pane.rendering && !pane.protoType.IsOpen() && pane.viewer.HasFocus() && u.modalDepth == depth &&
					u.profile(topic).protoOverride == "parcel.Audit" &&
					strings.Contains(pane.result.text, `"summary": "Harbor"`)
			})
			open()
			clusterKey(t, screen, tcell.KeyHome, 0, 0)
			clusterKey(t, screen, tcell.KeyEnter, 0, 0)
			waitKeyboardState(t, u, "Auto did not restore decoding from the record header", func() bool {
				return !pane.rendering && u.profile(topic).protoOverride == "" &&
					strings.Contains(pane.result.text, `"destination": "Harbor"`)
			})
			clusterKey(t, screen, tcell.KeyRune, ',', 0)
			waitKeyboardState(t, u, "comma did not turn off colors in Protobuf JSON", func() bool {
				return pane.viewer.jsonColorsOff && strings.Contains(pane.navigation.GetText(true), "Toggle color")
			})
			if view != "comparison" {
				u.post(func() { pane.changeMode("proto-tree") })
				waitKeyboardState(t, u, "Protobuf tree did not inherit the saved color setting", func() bool {
					if pane.rendering || !pane.showingTree() {
						return false
					}
					children := pane.tree.GetRoot().GetChildren()
					return len(children) == 1 && children[0].GetColor() == tview.Styles.PrimaryTextColor
				})
				clusterKey(t, screen, tcell.KeyRune, ',', 0)
				waitKeyboardState(t, u, "Protobuf tree did not restore the string color", func() bool {
					return pane.tree.GetRoot().GetChildren()[0].GetColor() == tcell.ColorPaleGreen
				})
			}
			u.post(func() {
				saved := u.prefs.file.Clusters[u.prefs.cluster].Topics[topic].Protobuf
				if saved == nil || saved.Message != "parcel.Audit" {
					t.Errorf("the inline switch changed the saved type: %+v", saved)
				}
			})
		})
	}
}
