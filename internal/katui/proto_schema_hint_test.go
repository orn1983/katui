package katui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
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
				return strings.Contains(pane.result.warning, "wire-format") && screenHas("Choose schema u") &&
					screenHas("u Schema editor → Alt+B Browse files")
			})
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
				return pane.modeName == "raw" && !pane.rendering && !screenHas("Choose schema u") &&
					!screenHas("Alt+B Browse files")
			})
		})
	}
}
