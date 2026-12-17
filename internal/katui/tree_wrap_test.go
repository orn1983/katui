package katui

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/orn1983/katui/internal/webui"
	"github.com/rivo/tview"
)

func TestTreeWrapKeepsFullValues(t *testing.T) {
	value := strings.Repeat("long sentence ", 32) + "tail"
	data := []byte(`{"message":"` + value + `"}`)
	view, err := (&webBroker{}).Inspect(t.Context(), data, webui.InspectOptions{Mode: "tree"})
	if err != nil || view.Tree == nil || view.Tree.Children[0].Label != `message = "`+value+`"` {
		t.Fatalf("JSON field shortened before wrapping: %+v, %v", view, err)
	}
	name := strings.Repeat("tag", 100)
	view, err = (&webBroker{}).Inspect(t.Context(), []byte("<"+name+"/>"), webui.InspectOptions{Mode: "xml-tree"})
	if err != nil || view.Tree == nil || view.Tree.Label != "<"+name+">" {
		t.Fatal("XML tag shortened before wrapping")
	}
	raw := base64.StdEncoding.EncodeToString([]byte(value))
	schema, wire := protoTreeFixture(t, `syntax="proto3"; package demo; message Event { bytes body = 1; }`,
		`{"body":"`+raw+`"}`)
	view, err = schema.Decode(t.Context(), wire, nil, webui.InspectOptions{Mode: "proto-tree", Fallback: "demo.Event"})
	if err != nil || view.Tree == nil {
		t.Fatalf("decode: %v", err)
	}
	field := view.Tree.Children[0]
	if !strings.Contains(field.Label, raw) || field.Format == nil || field.Format.Options[0].Text != field.Label {
		t.Fatal("Protobuf bytes field was shortened")
	}
	for _, option := range field.Format.Options {
		if option.ID == "utf8" && strings.Contains(option.Text, value) {
			return
		}
	}
	t.Fatal("UTF-8 field preview was shortened")
}

func TestWrappedTreeToggleAfterExpansion(t *testing.T) {
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	r := retainedRecord(t, nil, []byte(`{"outer":{"inner":"child value"},"sibling":true}`))
	var p *payloadPane
	u.post(func() {
		u.setTreeWrap(true)
		p = u.payloadDialog(true, []*storedRecord{r}, "tree")
	})
	waitKeyboardState(t, u, "tree was not drawn", func() bool {
		return p.tree.HasFocus() && len(p.tree.nodes) == 3
	})
	clusterKey(t, screen, tcell.KeyRune, 'j', 0)
	clusterKey(t, screen, tcell.KeyRune, 'l', 0)
	waitKeyboardState(t, u, "could not expand wrapped object", func() bool {
		return len(p.tree.nodes) == 4 && p.tree.GetCurrentNode() == p.tree.nodes[1].widget
	})
	clusterKey(t, screen, tcell.KeyRune, 'W', tcell.ModShift)
	waitKeyboardState(t, u, "unwrapping collapsed the branch or lost the selection", func() bool {
		return !u.treeWrap && p.tree.GetRowCount() == 4 && p.tree.GetCurrentNode() == p.tree.GetRoot().GetChildren()[0]
	})
	clusterKey(t, screen, tcell.KeyRune, 'j', 0)
	waitKeyboardState(t, u, "wrong child preview after unwrapping", func() bool {
		return p.nodeView.doc.text == `"child value"`
	})
}

func TestProtobufTreeWordWrap(t *testing.T) {
	value := strings.Repeat("alpha beta ", 25) + "lastword"
	schema, wire := protoTreeFixture(t, `syntax="proto3"; package demo; message Event { string body = 1; int32 count = 2; }`,
		`{"body":"`+value+`","count":7}`)
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	rec := retainedRecord(t, nil, wire)
	var p *payloadPane
	u.post(func() {
		screen.SetSize(140, 52)
		u.changeWorkspace(2)
		u.updateProfile(rec.id.Topic, profile{Mode: "proto-tree", schema: schema.loadedSchema, Protobuf: &protoProfile{Path: "event.proto", Message: "demo.Event"}}, "")
		u.buffer(rec)
		u.refreshView()
		p = u.inspector
		p.focusViewer()
	})
	wait := func(reason string, check func() bool) {
		t.Helper()
		waitKeyboardState(t, u, reason, check)
	}
	key := func(ch rune) { clusterKey(t, screen, tcell.KeyRune, ch, 0) }
	wrap := func() { clusterKey(t, screen, tcell.KeyRune, 'W', tcell.ModShift) }
	wait("tree did not start with wrapping off", func() bool {
		return p.tree.HasFocus() && strings.Contains(p.navigation.GetText(true), "Shift+W Wrap [ ]")
	})
	key('j')
	wait("could not select Protobuf field", func() bool { return p.nodeView.doc.text == prettyValue(value) })
	var x, y int
	wrap()
	wait("the wrapped tree or preview lost the field tail", func() bool {
		x, y, _, _ = p.tree.GetInnerRect()
		return p.tree.HasFocus() && p.nodeView.wrap && strings.Count(schemaEditorText(screen), "lastword") == 2 &&
			strings.Contains(p.navigation.GetText(true), "Shift+W Wrap [x]") && p.tree.GetRoot().IsExpanded()
	})
	key('j')
	wait("Down should skip continuation rows", func() bool { return p.nodeView.doc.text == "7" })
	for _, b := range []tcell.ButtonMask{tcell.Button1, tcell.ButtonNone} {
		if err := screen.PostEvent(tcell.NewEventMouse(x+5, y+2, b, 0)); err != nil {
			t.Fatal(err)
		}
	}
	wait("clicking a continuation did not select the field", func() bool {
		return p.tree.HasFocus() && p.nodeView.doc.text == prettyValue(value)
	})
	key('j')
	wait("preview stale after switching back to keys", func() bool { return p.nodeView.doc.text == "7" })
	key('k')
	key('z')
	wait("fullscreen did not inherit wrap", func() bool {
		if len(u.modalPayloads) != 1 {
			return false
		}
		p = u.modalPayloads[0]
		return p.tree.HasFocus() && p.nodeView.wrap && strings.Contains(p.navigation.GetText(true), "Shift+W")
	})
	key('j')
	clusterKey(t, screen, tcell.KeyTab, 0, 0)
	wait("node preview not focused", func() bool { return p.nodeView.HasFocus() && p.nodeView.doc.text == prettyValue(value) })
	wrap()
	wait("toggling from the node preview lost selection or failed to save", func() bool {
		return !u.treeWrap && !u.inspector.nodeView.wrap && !p.nodeView.wrap && p.nodeView.HasFocus() &&
			p.nodeView.doc.text == prettyValue(value) && p.tree.GetCurrentNode() == p.tree.GetRoot().GetChildren()[0] &&
			u.prefs.file.TreeWrap != nil && !*u.prefs.file.TreeWrap
	})
}

func TestTreeWrapLargeField(t *testing.T) {
	store := newPayloadStore(t.TempDir(), payloadQuota)
	t.Cleanup(store.close)
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	value := strings.Repeat("x", 128<<10) + " tail"
	r := retainedRecord(t, store, []byte(`{"body":"`+value+`"}`))
	var p *payloadPane
	u.post(func() {
		screen.SetSize(80, 34)
		u.setTreeWrap(true)
		p = u.payloadDialog(true, []*storedRecord{r}, "tree")
	})
	waitKeyboardState(t, u, "first paint should measure just the visible lines", func() bool {
		if !p.tree.HasFocus() || len(p.tree.rows) < 2 {
			return false
		}
		body := p.tree.rows[1].node
		return body.widget.GetColor() == jsonStringColor && len(body.wrapped.ends) <= p.tree.height
	})
	clusterKey(t, screen, tcell.KeyEnd, 0, 0)
	waitKeyboardState(t, u, "End did not reach the last wrapped line", func() bool {
		return strings.Contains(schemaEditorText(screen), `tail"`)
	})
	clusterKey(t, screen, tcell.KeyHome, 0, 0)
	clusterKey(t, screen, tcell.KeyPgDn, 0, 0)
	waitKeyboardState(t, u, "paging did not move through the long field", func() bool {
		return p.tree.skip > 0 && !strings.Contains(schemaEditorText(screen), `tail"`)
	})
	clusterKey(t, screen, tcell.KeyRune, '?', 0)
	waitKeyboardState(t, u, "wrap not in commands", func() bool {
		list, ok := u.app.GetFocus().(*tview.List)
		return ok && len(list.FindItems("Toggle word wrap", "", false, false)) == 1
	})
}
