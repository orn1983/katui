package katui

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func TestTreeActionsFullscreen(t *testing.T) {
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	r := retainedRecord(t, nil, []byte(`{"a":{"child":{"deep":{"title":"needle"}},"id":7},"b":{"other":{"title":"needle"}}}`))
	var p *payloadPane
	u.post(func() {
		p = u.payloadDialog(true, []*storedRecord{r}, "tree")
	})
	key := func(ch rune) {
		t.Helper()
		var mod tcell.ModMask
		if strings.ContainsRune("ORW+", ch) {
			mod = tcell.ModShift
		}
		clusterKey(t, screen, tcell.KeyRune, ch, mod)
	}
	rows := func(want int, reason string) {
		t.Helper()
		waitKeyboardState(t, u, reason, func() bool {
			if u.treeWrap {
				return p.tree.HasFocus() && len(p.tree.nodes) == want
			}
			return p.tree.HasFocus() && p.tree.GetRowCount() == want
		})
	}
	rows(3, "initial tree should have only the root open")
	key('o')
	rows(6, "Children should expand exactly one level")
	key('j')
	key('r')
	rows(8, "Subtree should open all of a without opening b.other")
	key('O')
	rows(6, "collapse children should leave a open")
	key('o')
	rows(8, "one-level collapse lost state below a.child")
	key('R')
	rows(4, "collapse subtree should close a and leave b open")
	key('l')
	rows(6, "collapse subtree did not reset descendants")
	key('+')
	rows(9, "expand all did not include the other branch")
	key('W')
	waitKeyboardState(t, u, "wrapping or expanding all moved selection away from a", func() bool {
		return u.treeWrap && len(p.tree.nodes) == 9 && p.tree.GetCurrentNode() == p.tree.GetRoot().GetChildren()[0]
	})

	// All bulk shortcuts are literal characters in Find.
	key('/')
	for _, ch := range "oOrR+-" {
		key(ch)
	}
	waitKeyboardState(t, u, "tree keys interrupted search input", func() bool {
		return p.search.GetText() == "oOrR+-" && len(p.tree.nodes) == 9
	})
	u.post(func() { p.search.SetText("needle") })
	waitKeyboardState(t, u, "first search hit was not selected", func() bool {
		return len(p.treeMatches) == 2 && p.tree.GetCurrentNode() == p.treeMatches[0].widget
	})
	clusterKey(t, screen, tcell.KeyEnter, 0, 0)
	key('R')
	rows(8, "a leaf should collapse its containing branch")
	waitKeyboardState(t, u, "selection or node preview left on hidden child", func() bool {
		return p.tree.GetCurrentNode() == p.treeMatches[0].parent.widget && strings.Contains(p.nodeView.doc.text, `"title"`)
	})
	key('-')
	rows(1, "collapse all did not return to the root")
	key('n')
	rows(5, "next match did not reopen only its ancestors")
	waitKeyboardState(t, u, "next match lost the leaf selection or preview", func() bool {
		return p.tree.GetCurrentNode() == p.treeMatches[1].widget && p.nodeView.doc.text == `"needle"`
	})
}

func TestTreeActionsSplitInspector(t *testing.T) {
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	r := retainedRecord(t, nil, []byte(`<root><branch><item>value</item></branch><sibling id="2"/></root>`))
	var p *payloadPane
	u.post(func() {
		screen.SetSize(80, 30)
		u.changeWorkspace(2)
		u.updateProfile(r.id.Topic, profile{Mode: "xml-tree"}, "")
		u.buffer(r)
		u.refreshView()
		p = u.inspector
		p.focusViewer()
	})
	waitKeyboardState(t, u, "split tree did not load", func() bool {
		_, _, _, height := p.tree.GetInnerRect()
		return p.tree.HasFocus() && p.tree.GetRowCount() == 3 && height > 0
	})
	key := func(ch rune) { clusterKey(t, screen, tcell.KeyRune, ch, 0) }
	key('j')
	key('r')
	waitKeyboardState(t, u, "refresh intercepted r in the tree", func() bool {
		return p.tree.GetRowCount() == 5
	})
	key('?')
	waitKeyboardState(t, u, "tree commands missing", func() bool {
		list, ok := u.app.GetFocus().(*tview.List)
		return ok && len(list.FindItems("Expand subtree", "", false, false)) == 1
	})
	key('-')
	waitKeyboardState(t, u, "collapse all in the palette did not focus the tree", func() bool {
		return p.tree.HasFocus() && p.tree.GetRowCount() == 1
	})
	var x, y int
	u.post(func() {
		for i := range p.treeBar.GetItemCount() {
			if b, ok := p.treeBar.GetItem(i).(*tview.Button); ok && b.GetLabel() == "+" {
				x, y, _, _ = b.GetRect()
			}
		}
	})
	for _, mask := range []tcell.ButtonMask{tcell.Button1, tcell.ButtonNone} {
		if err := screen.PostEvent(tcell.NewEventMouse(x, y, mask, 0)); err != nil {
			t.Fatal(err)
		}
	}
	waitKeyboardState(t, u, "clicking Expand all should restore tree focus", func() bool {
		return p.tree.HasFocus() && p.tree.GetRowCount() == 6
	})
	key('W')
	waitKeyboardState(t, u, "stacked inspector hid the wrapped tree", func() bool {
		return u.treeWrap && len(p.tree.rows) > 0
	})
	key('b')
	key('-')
	waitKeyboardState(t, u, "a list shortcut changed the inspector tree", func() bool {
		return u.table.HasFocus() && len(p.tree.nodes) == 6
	})
}

func TestTreeActionsLazyRanges(t *testing.T) {
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	value := "[" + strings.Repeat("0,", 20000) + "1]"
	r := retainedRecord(t, nil, []byte(value))
	var p *payloadPane
	u.post(func() { p = u.payloadDialog(true, []*storedRecord{r}, "tree") })
	waitKeyboardState(t, u, "lazy tree did not load", func() bool {
		return p.tree.HasFocus() && p.hasTreeActions()
	})
	u.post(func() {
		p.treeAction('-')
		if len(p.tree.GetRoot().GetChildren()[0].GetChildren()) != 0 {
			t.Error("collapsing unopened ranges created additional widgets")
		}
		// Cancel while the first expansion may still have queued work.
		p.treeAction('+')
		p.treeAction('-')
	})
	waitKeyboardState(t, u, "collapse left pending work", func() bool {
		return p.tree.expanding == nil && p.tree.GetRowCount() == 1
	})
	clusterKey(t, screen, tcell.KeyRune, '+', tcell.ModShift)
	waitKeyboardState(t, u, "expand all did not reach the end of a grouped array", func() bool {
		return p.tree.expanding == nil && p.tree.GetRowCount() > 20001
	})
	clusterKey(t, screen, tcell.KeyEnd, 0, 0)
	waitKeyboardState(t, u, "last item was not materialized", func() bool {
		return strings.HasPrefix(p.tree.GetCurrentNode().GetReference().(*payloadNode).label, "[20000]") && p.nodeView.doc.text == "1"
	})
}

func TestTreeActionsAutoProtobuf(t *testing.T) {
	schema, wire := protoTreeFixture(t, `syntax="proto3"; package demo;
		message Event { repeated Item items = 1; } message Item { bytes ip = 1; }`,
		`{"items":[{"ip":"wAACBw=="}]}`)
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	r := retainedRecord(t, nil, wire)
	var p *payloadPane
	u.post(func() {
		u.updateProfile(r.id.Topic, profile{schema: schema.loadedSchema, Protobuf: &protoProfile{
			Message: "demo.Event", Path: "event.proto", Framing: "raw",
		}}, "")
		p = u.payloadDialog(true, []*storedRecord{r}, "auto")
	})
	waitKeyboardState(t, u, "Auto did not show a Protobuf tree", func() bool {
		return p.tree.HasFocus() && p.hasTreeActions()
	})
	clusterKey(t, screen, tcell.KeyRune, '+', 0)
	clusterKey(t, screen, tcell.KeyEnd, 0, 0)
	waitKeyboardState(t, u, "expand all lost the nested Protobuf field type", func() bool {
		return p.selectedByteField() != nil
	})
	clusterKey(t, screen, tcell.KeyRune, 'R', tcell.ModShift)
	waitKeyboardState(t, u, "collapse subtree should keep the list open", func() bool {
		return p.tree.GetRowCount() == 3 && p.tree.GetCurrentNode().GetReference().(*payloadNode).parent.widget.IsExpanded()
	})
	clusterKey(t, screen, tcell.KeyHome, 0, 0)
	waitKeyboardState(t, u, "Home did not restore root selection", func() bool {
		return p.tree.GetCurrentNode() == p.tree.GetRoot()
	})
}
