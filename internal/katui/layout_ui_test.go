package katui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func TestQuitStaysCenteredAndRestoresFocus(t *testing.T) {
	u, screen, done := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	key := func(r rune) { clusterKey(t, screen, tcell.KeyRune, r, 0) }
	u.post(func() {
		screen.SetSize(120, 40)
		u.focus(u.table)
	})
	key('q')
	checkFrame := func(width, height int) {
		t.Helper()
		var debug string
		defer func() {
			if t.Failed() {
				t.Log(debug)
			}
		}()
		waitKeyboardState(t, u, "quit prompt was not centered, readable, and focused on No", func() bool {
			_, page := u.pages.GetFrontPage()
			no, ok := u.app.GetFocus().(*tview.Button)
			x, y, w, h := page.GetRect()
			debug = fmt.Sprintf("frame=%d,%d %dx%d depth=%d focus=%T", x, y, w, h, u.modalDepth, u.app.GetFocus())
			if !ok || !strings.HasPrefix(no.GetLabel(), "No") || u.modalDepth != 1 {
				return false
			}
			if w != min(50, width) || h >= height || x != (width-w)/2 || y != (height-h)/2 {
				return false
			}
			noX, buttonsY, _, _ := no.GetRect()
			_, _, noStyle, _ := screen.GetContent(noX, buttonsY)
			_, noBackground, _ := noStyle.Decompose()
			if noBackground != u.accent {
				return false
			}
			for col := noX - 3; col < noX; col++ {
				ch, _, style, _ := screen.GetContent(col, buttonsY)
				_, bg, _ := style.Decompose()
				if ch != ' ' || bg != tview.Styles.PrimitiveBackgroundColor {
					return false
				}
			}
			var lines []string
			for i := y; i < y+h; i++ {
				var line strings.Builder
				for j := x + 1; j < x+w-1; j++ {
					ch, _, _, _ := screen.GetContent(j, i)
					line.WriteRune(ch)
				}
				lines = append(lines, strings.TrimSpace(line.String()))
			}
			content := strings.Join(lines, " ")
			debug += ": " + content
			return strings.Contains(lines[0], "Quit Katui?") && strings.Contains(content, quitMessage) &&
				strings.Contains(content, "Yes") && strings.Contains(content, "No")
		})
	}
	checkFrame(120, 40)
	var searchX, searchY int
	u.post(func() { searchX, searchY, _, _ = u.search.GetRect() })
	for _, b := range []tcell.ButtonMask{tcell.Button1, tcell.ButtonNone} {
		if err := screen.PostEvent(tcell.NewEventMouse(searchX+2, searchY, b, 0)); err != nil {
			t.Fatal(err)
		}
	}
	u.post(func() { screen.SetSize(34, 18) })
	checkFrame(34, 18)
	key('n')
	waitKeyboardState(t, u, "No did not return to the topic list", func() bool { return u.modalDepth == 0 && u.table.HasFocus() })
	key('q')
	checkFrame(34, 18)
	clusterKey(t, screen, tcell.KeyEscape, 0, 0)
	waitKeyboardState(t, u, "Esc did not restore focus", func() bool { return u.modalDepth == 0 && u.table.HasFocus() })
	key('q')
	checkFrame(34, 18)
	key('y')
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Yes did not quit")
	}
}

func TestQuitFromFullscreenMessage(t *testing.T) {
	u, screen, done := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	record := retainedRecord(t, nil, []byte(`{"queue":"orders"}`))
	u.post(func() {
		u.changeWorkspace(2)
		u.buffer(record)
		u.refreshView()
		u.inspector.changeMode("tree")
		u.inspectSelectedRecord()
	})
	key := func(r rune) { clusterKey(t, screen, tcell.KeyRune, r, 0) }
	key('z')
	var pane *payloadPane
	waitKeyboardState(t, u, "fullscreen message did not open on the tree", func() bool {
		if len(u.modalPayloads) != 1 {
			return false
		}
		pane = u.modalPayloads[0]
		return pane.tree.HasFocus() && !pane.rendering
	})
	key('/')
	key('q')
	waitKeyboardState(t, u, "q did not type in fullscreen search", func() bool {
		return pane.search.HasFocus() && pane.search.GetText() == "q" && u.modalDepth == 1
	})
	clusterKey(t, screen, tcell.KeyRune, 'q', tcell.ModAlt)
	waitKeyboardState(t, u, "Alt+Q did not open quit confirmation from Find", func() bool {
		return u.quitPending != nil && u.modalDepth == 2
	})
	key('n')
	waitKeyboardState(t, u, "No did not return to the search term", func() bool {
		return u.quitPending == nil && u.modalDepth == 1 && pane.search.HasFocus() && pane.search.GetText() == "q"
	})
	clusterKey(t, screen, tcell.KeyEnter, 0, 0)
	key('q')
	key('q')
	waitKeyboardState(t, u, "q did not open quit confirmation from the tree", func() bool {
		return u.quitPending != nil && u.modalDepth == 2
	})
	key('n')
	waitKeyboardState(t, u, "No did not return to the tree after repeated q", func() bool {
		return u.quitPending == nil && u.modalDepth == 1 && pane.tree.HasFocus()
	})
	clusterKey(t, screen, tcell.KeyTab, 0, 0)
	waitKeyboardState(t, u, "Tab did not focus the node text", pane.nodeView.HasFocus)
	key('q')
	waitKeyboardState(t, u, "q did not open quit confirmation from the node text", func() bool {
		return u.quitPending != nil && u.modalDepth == 2
	})
	key('y')
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Yes did not quit from fullscreen")
	}
}

func TestQuitFromStartupClusterPicker(t *testing.T) {
	u, screen, done := startClusterUI(t, map[string]connectionProfile{
		"Saved cluster": {Brokers: []string{"example.test:9092"}},
		"Other cluster": {Brokers: []string{"other.example.test:9092"}},
	})
	clusterKey(t, screen, tcell.KeyRune, 'q', 0)
	waitKeyboardState(t, u, "q bypassed confirmation in the startup picker", func() bool {
		return u.quitPending != nil && u.modalDepth == 2
	})
	clusterKey(t, screen, tcell.KeyRune, 'n', 0)
	waitKeyboardState(t, u, "No did not return to the startup picker", func() bool {
		_, listFocused := u.app.GetFocus().(*tview.List)
		return u.quitPending == nil && u.modalDepth == 1 && listFocused
	})
	clusterKey(t, screen, tcell.KeyEscape, 0, 0)
	waitKeyboardState(t, u, "the startup Quit button bypassed confirmation", func() bool {
		return u.quitPending != nil && u.modalDepth == 2
	})
	clusterKey(t, screen, tcell.KeyRune, 'y', 0)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Yes did not quit from the startup picker")
	}
}

func TestTreeDividerInSplitAndFullscreen(t *testing.T) {
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	rec := retainedRecord(t, nil, []byte(`{"order":{"id":42}}`))
	var p *payloadPane
	u.post(func() {
		screen.SetSize(120, 40)
		u.changeWorkspace(2)
		u.buffer(rec)
		u.refreshView()
		p = u.inspector
		p.changeMode("tree")
	})
	checkDivider := func() {
		t.Helper()
		waitKeyboardState(t, u, "expected a horizontal divider between tree and node text", func() bool {
			if p.rendering || !p.showingTree() || !strings.Contains(p.nodeView.doc.text, "42") {
				return false
			}
			_, ty, _, th := p.tree.GetRect()
			x, y, w, h := p.nodeView.GetInnerRect()
			if ty+th != y-1 || h < 1 || w < 2 {
				return false
			}
			for j := x; j < x+w; j++ {
				ch, _, _, _ := screen.GetContent(j, y-1)
				if ch != tview.Borders.Horizontal {
					return false
				}
			}
			return true
		})
	}
	checkDivider()
	checkTreeFocus := func() {
		t.Helper()
		u.post(p.focusViewer)
		clusterKey(t, screen, tcell.KeyDown, 0, 0)
		waitKeyboardState(t, u, "Down did not select the child node", func() bool {
			node := p.tree.GetCurrentNode()
			return p.tree.HasFocus() && node != nil && strings.HasPrefix(node.GetText(), "order ")
		})
		clusterKey(t, screen, tcell.KeyTab, 0, 0)
		waitKeyboardState(t, u, "Tab did not focus the selected node's preview", func() bool {
			return p.nodeView.HasFocus() && strings.HasPrefix(p.tree.GetCurrentNode().GetText(), "order ") &&
				strings.Contains(p.navigation.GetText(true), "Node preview") &&
				!strings.Contains(p.navigation.GetText(true), "Tab")
		})
		clusterKey(t, screen, tcell.KeyBacktab, 0, tcell.ModShift)
		waitKeyboardState(t, u, "Shift+Tab did not return to the selected tree node", func() bool {
			return p.tree.HasFocus() && strings.HasPrefix(p.tree.GetCurrentNode().GetText(), "order ")
		})
	}
	checkTreeFocus()
	u.post(func() { p = u.fullscreenRecord() })
	checkDivider()
	checkTreeFocus()
	toggleColors := func() [2]tcell.Color {
		x, y, _, _ := p.navigation.GetInnerRect()
		_, _, first, _ := screen.GetContent(x+2, y) // After the comma keycap and space.
		_, _, last, _ := screen.GetContent(x+1+len(toggleColorLabel), y)
		fgFirst, _, _ := first.Decompose()
		fgLast, _, _ := last.Decompose()
		return [2]tcell.Color{fgFirst, fgLast}
	}
	var legendText string
	waitKeyboardState(t, u, "the enabled toggle did not draw in multiple colors", func() bool {
		legendText = p.navigation.GetText(true)
		return strings.Contains(legendText, "Toggle color") &&
			toggleColors() == [2]tcell.Color{jsonBoolColor, jsonArrayColor}
	})
	clusterKey(t, screen, tcell.KeyRune, ',', 0)
	waitKeyboardState(t, u, "turning colors off changed the tree or missed an open pane", func() bool {
		root, node := p.tree.GetRoot(), p.tree.GetCurrentNode()
		return u.inspector.nodeView.jsonColorsOff && p.nodeView.jsonColorsOff && p.viewer.jsonColorsOff &&
			root.IsExpanded() && strings.HasPrefix(node.GetText(), "order ") &&
			node.GetColor() == tview.Styles.PrimaryTextColor && p.navigation.GetText(true) == legendText &&
			toggleColors() == [2]tcell.Color{tcell.ColorSilver, tcell.ColorSilver}
	})
	clusterKey(t, screen, tcell.KeyRune, ',', 0)
	waitKeyboardState(t, u, "turning colors on did not restore the tree palette", func() bool {
		return !p.nodeView.jsonColorsOff && p.tree.GetCurrentNode().GetColor() == tcell.ColorLightSkyBlue &&
			p.navigation.GetText(true) == legendText && toggleColors() == [2]tcell.Color{jsonBoolColor, jsonArrayColor}
	})
	checkFooter := func(legendRows, noticeRows int) {
		t.Helper()
		waitKeyboardState(t, u, "viewer legend was not directly above the buttons", func() bool {
			x, y, w, h := p.navigation.GetRect()
			_, fy, _, _ := p.dialog.footer.GetRect()
			_, sy, _, sh := p.dialog.status.GetRect()
			if !p.tree.HasFocus() || h != legendRows || y+h != fy || sh != noticeRows || sy+sh != y || w < 1 {
				return false
			}
			for col := x; col < x+w; col++ {
				ch, _, _, _ := screen.GetContent(col, y)
				if ch != tview.Borders.Horizontal {
					return false
				}
			}
			var legend strings.Builder
			for row := y + 1; row < fy; row++ {
				for col := x; col < x+w; col++ {
					ch, _, _, _ := screen.GetContent(col, row)
					legend.WriteRune(ch)
				}
				legend.WriteByte('\n')
			}
			return strings.Contains(legend.String(), "Arrows/hjkl") && strings.Contains(legend.String(), "child") &&
				!strings.Contains(legend.String(), "Tab")
		})
	}
	checkFooter(2, 0)
	u.post(func() {
		screen.SetSize(68, 33)
		p.dialog.say("Copied selected node text")
	})
	checkFooter(3, 1)
	u.post(func() { p.changeMode("raw") })
	waitKeyboardState(t, u, "raw mode did not reclaim the tree and divider space", func() bool {
		cx, cy, cw, ch := p.content.GetInnerRect()
		vx, vy, vw, vh := p.viewer.GetRect()
		return !p.rendering && p.viewer.doc.text == string(rec.value) && cx == vx && cy == vy && cw == vw && ch == vh
	})
}
