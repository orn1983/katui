package katui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func TestSchemaFileFilterHighlightsMatch(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"other.proto", "shipment.proto", "shipment_v2.proto"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("syntax = \"proto3\";"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	picked := make(chan string, 1)
	u.post(func() {
		u.changeWorkspace(2)
		u.fileBrowser(filePicker{initial: dir, title: "Choose schema file", accept: schemaExtension, preview: true},
			func(path string) { picked <- path })
	})
	var files *tview.Table
	waitKeyboardState(t, u, "schema files did not load", func() bool {
		files, _ = u.app.GetFocus().(*tview.Table)
		return files != nil && files.GetRowCount() == 5
	})
	key := func(k tcell.Key, r rune) { clusterKey(t, screen, k, r, 0) }
	highlight := func(want string) {
		t.Helper()
		waitKeyboardState(t, u, "expected to highlight "+want, func() bool {
			row, _ := files.GetSelection()
			return strings.TrimSpace(files.GetCell(row, 0).Text) == want
		})
	}
	highlight("../")
	key(tcell.KeyRune, '/')
	for _, ch := range "SHIPMENT" {
		key(tcell.KeyRune, ch)
	}
	highlight("shipment.proto")
	if !u.post(func() {
		if files.GetRowCount() != 4 || strings.TrimSpace(files.GetCell(1, 0).Text) != "../" {
			t.Error("the filtered list should retain the parent and both matches")
		}
	}) {
		t.Fatal("file browser closed during search")
	}
	key(tcell.KeyEnter, 0)
	key(tcell.KeyDown, 0)
	highlight("shipment_v2.proto")
	key(tcell.KeyRune, '/')
	key(tcell.KeyRune, '_')
	highlight("shipment_v2.proto")
	key(tcell.KeyEnter, 0)
	key(tcell.KeyEnter, 0)
	var result string
	waitKeyboardState(t, u, "Enter did not open the highlighted schema", func() bool {
		select {
		case result = <-picked:
			return true
		default:
			return false
		}
	})
	if result != filepath.Join(dir, "shipment_v2.proto") {
		t.Fatalf("opened %q", result)
	}
}

func TestPickedSchemaLoadsAndApplies(t *testing.T) {
	for _, withImport := range []bool{false, true} {
		name := "standalone"
		if withImport {
			name = "additional import root"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "event.proto")
			root := filepath.Join(dir, "imports")
			source := `syntax = "proto3"; message Audit {} message Event { string id = 1; }`
			if withImport {
				source = `syntax = "proto3"; import "shared/type.proto"; message Event { Kind kind = 1; }`
				if err := os.MkdirAll(filepath.Join(root, "shared"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "shared", "type.proto"), []byte(`syntax = "proto3"; enum Kind { UNSET = 0; }`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(path, []byte(source), 0600); err != nil {
				t.Fatal(err)
			}

			u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
			alt := func(r rune) { clusterKey(t, screen, tcell.KeyRune, r, tcell.ModAlt) }
			visible := func(fragment string) {
				t.Helper()
				var lastScreen string
				defer func() {
					if t.Failed() {
						t.Log(lastScreen)
					}
				}()
				waitKeyboardState(t, u, "expected to see "+fragment, func() bool {
					cells, width, _ := screen.GetContents()
					var text strings.Builder
					for i, cell := range cells {
						if i%width == 0 {
							text.WriteByte('\n')
						}
						text.WriteString(string(cell.Runes))
					}
					lastScreen = text.String()
					return u.modalDepth == 1 && strings.Contains(lastScreen, fragment)
				})
			}
			u.post(func() {
				u.changeWorkspace(2)
				u.inspector.protoEditor("events")
				u.app.GetFocus().(*tview.InputField).SetText(path)
			})
			alt('b')
			waitKeyboardState(t, u, "browser did not highlight the schema file", func() bool {
				table, ok := u.app.GetFocus().(*tview.Table)
				if !ok || u.modalDepth != 2 {
					return false
				}
				row, _ := table.GetSelection()
				return row > 0 && strings.TrimSpace(table.GetCell(row, 0).Text) == "event.proto"
			})
			clusterKey(t, screen, tcell.KeyEnter, 0, 0)
			if withImport {
				visible("choose an import folder")
				alt('a')
				alt('i')
				waitKeyboardState(t, u, "import picker did not list the additional root", func() bool {
					table, ok := u.app.GetFocus().(*tview.Table)
					if !ok || u.modalDepth != 2 {
						return false
					}
					for i := 1; i < table.GetRowCount(); i++ {
						if strings.TrimSpace(table.GetCell(i, 0).Text) == "imports/" {
							table.Select(i, 0)
							return true
						}
					}
					return false
				})
				alt('s')
			}
			visible("Schema ready")
			u.post(func() {
				if withImport {
					if _, ok := u.app.GetFocus().(*tview.TextArea); !ok {
						t.Errorf("automatic load moved focus away from import folders")
					}
				} else if _, ok := u.app.GetFocus().(*tview.InputField); !ok {
					t.Errorf("automatic load moved focus away from the schema path")
				}
			})
			if !withImport {
				alt('m')
				clusterKey(t, screen, tcell.KeyEnter, 0, 0)
				clusterKey(t, screen, tcell.KeyDown, 0, 0)
				clusterKey(t, screen, tcell.KeyEnter, 0, 0)
			}
			alt('a')
			waitKeyboardState(t, u, "Apply did not activate the selected schema", func() bool {
				p := u.profile("events")
				if u.modalDepth != 0 || p.Protobuf == nil || p.schema == nil || p.Protobuf.Message != "Event" || p.Protobuf.Path != path {
					return false
				}
				if withImport {
					return len(p.Protobuf.Include) == 1 && p.Protobuf.Include[0] == root
				}
				return len(p.Protobuf.Include) == 0
			})
		})
	}
}
