package katui

import (
	"math"
	"strings"
	"unicode"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// Keep one selectable TreeNode per field. Soft lines are a property of the
// viewport, never extra children that search or arrow navigation can land on.
type payloadTree struct {
	*tview.TreeView
	pane          *payloadPane
	preview       *tview.TreeNode
	expanding     *treeExpansion
	flat          bool
	nodes         []*payloadNode // expanded tree in logical order
	rows          []treeRow      // screen rows for drawing and mouse hit testing
	top, skip     int            // first logical node and lines skipped within it
	selected      int
	width, height int
	reveal        bool
}

type treeRow struct {
	node *payloadNode
	line int
}

type wrappedLabel struct {
	text  string
	width int
	ends  []int
}

// Only break as much of a long value as is needed to fill the screen.
func (t *payloadTree) label(n *payloadNode, lines int) *wrappedLabel {
	if n.wrapped == nil {
		n.wrapped = &wrappedLabel{text: safe(t.pane.treeText(n, math.MaxInt), false)}
	}
	l := n.wrapped
	width := t.width - t.indent(n)
	if l.width != width {
		l.width, l.ends = width, nil
		if l.text == "" {
			l.ends = []int{0}
		}
	}
	at := 0
	if len(l.ends) > 0 {
		at = l.ends[len(l.ends)-1]
	}
	for len(l.ends) < lines && at < len(l.text) {
		at += wrappedLineEnd(l.text[at:], width)
		l.ends = append(l.ends, at)
	}
	return l
}

func (t *payloadTree) indent(n *payloadNode) int {
	if t.flat {
		return 0
	}
	return n.widgetDepth * 3
}

func (t *payloadTree) Draw(screen tcell.Screen) {
	if !t.pane.u.treeWrap {
		t.TreeView.Draw(screen)
		return
	}
	t.Box.DrawForSubclass(screen, t)
	x, y, width, height := t.GetInnerRect()
	if width < 1 || height < 1 || t.GetRoot() == nil {
		return
	}
	current := t.GetCurrentNode()
	t.selected = 0
	t.nodes = t.nodes[:0]
	t.GetRoot().Walk(func(w, _ *tview.TreeNode) bool {
		if w == current {
			t.selected = len(t.nodes)
		}
		t.nodes = append(t.nodes, w.GetReference().(*payloadNode))
		return w.IsExpanded()
	})
	t.top = min(t.top, len(t.nodes)-1)
	if t.reveal || width != t.width || height != t.height {
		t.width, t.height, t.reveal = width, height, false
		// Fit the selection and as many preceding nodes as possible. A
		// field taller than the window starts at its first line.
		t.top, t.skip = min(t.top, t.selected), 0
		room := height
		for i := t.selected; i >= t.top; i-- {
			room -= len(t.label(t.nodes[i], room+1).ends)
			if room < 0 {
				t.top = min(t.selected, i+1)
				break
			}
		}
	}
	t.layoutRows()
	if missing := height - len(t.rows); missing > 0 && (t.top > 0 || t.skip > 0) {
		// Clamp a partial last page after scrolling or collapsing a branch.
		t.scroll(-missing)
		t.layoutRows()
	}
	for row, item := range t.rows {
		n, i := item.node, item.line
		l := n.wrapped
		style := n.widget.GetTextStyle()
		if n.widget == current {
			style = n.widget.GetSelectedTextStyle()
		}
		t.drawBranch(screen, x, y+row, n, i == 0)
		start := 0
		if i > 0 {
			start = l.ends[i-1]
		}
		text := strings.TrimRightFunc(l.text[start:l.ends[i]], unicode.IsSpace)
		drawRecordLine(screen, x+t.indent(n), y+row, l.width, text, style)
	}
}

func (t *payloadTree) layoutRows() {
	t.rows = t.rows[:0]
	skip := t.skip
	for _, n := range t.nodes[t.top:] {
		l := t.label(n, skip+t.height-len(t.rows))
		for i := skip; i < len(l.ends); i++ {
			t.rows = append(t.rows, treeRow{n, i})
			if len(t.rows) == t.height {
				return
			}
		}
		skip = 0
	}
}

func (t *payloadTree) drawBranch(screen tcell.Screen, x, y int, n *payloadNode, first bool) {
	style := tcell.StyleDefault.Foreground(tview.Styles.GraphicsColor)
	for col := t.indent(n) - 3; col >= 0; col -= 3 {
		siblings := n.parent.widget.GetChildren()
		last := siblings[len(siblings)-1] == n.widget
		if first {
			joint := tview.Borders.LeftT
			if last {
				joint = tview.Borders.BottomLeft
			}
			screen.SetContent(x+col, y, joint, nil, style)
			for i := 1; i <= 2; i++ {
				screen.SetContent(x+col+i, y, tview.Borders.Horizontal, nil, style)
			}
		} else if !last {
			screen.SetContent(x+col, y, tview.Borders.Vertical, nil, style)
		}
		first, n = false, n.parent
	}
}

func (t *payloadTree) scroll(delta int) {
	for delta > 0 && t.top < len(t.nodes) {
		count := len(t.label(t.nodes[t.top], t.skip+delta+1).ends)
		if t.skip+delta < count || t.top == len(t.nodes)-1 {
			t.skip = min(t.skip+delta, count-1)
			break
		}
		delta -= count - t.skip
		t.top++
		t.skip = 0
	}
	for delta < 0 {
		if t.skip+delta >= 0 || t.top == 0 {
			t.skip = max(0, t.skip+delta)
			break
		}
		delta += t.skip
		t.top--
		t.skip = len(t.label(t.nodes[t.top], math.MaxInt).ends)
	}
}

func (t *payloadTree) selectNode(n *payloadNode) {
	t.SetCurrentNode(n.widget)
	t.pane.showNode(n)
}

// TreeView's native input handler caches a single-line layout for the next
// native draw. Keep wrapped movement entirely in the visible-node model so
// switching wrap off always draws the current expansion and selection.
func (t *payloadTree) wrappedKey(event *tcell.EventKey) {
	if len(t.nodes) == 0 {
		return
	}
	key := event.Key()
	current := t.nodes[t.selected]
	switch shortcutRune(event) {
	case ' ':
		key = tcell.KeyEnter
	case 'G':
		key = tcell.KeyEnd
	case 'K':
		if current.parent != nil {
			t.selectNode(current.parent)
		}
		return
	case 'J':
		if children := current.widget.GetChildren(); current.widget.IsExpanded() && len(children) > 0 {
			t.selectNode(children[len(children)-1].GetReference().(*payloadNode))
		}
		return
	}
	switch key {
	case tcell.KeyUp:
		t.selectNode(t.nodes[max(0, t.selected-1)])
		return
	case tcell.KeyDown:
		t.selectNode(t.nodes[min(len(t.nodes)-1, t.selected+1)])
		return
	case tcell.KeyEnter:
		t.GetSelectedFunc()(current.widget)
		return
	case tcell.KeyPgUp, tcell.KeyCtrlB:
		t.scroll(-max(1, t.height-1))
	case tcell.KeyPgDn, tcell.KeyCtrlF:
		t.scroll(max(1, t.height-1))
	case tcell.KeyHome:
		t.top, t.skip = 0, 0
	case tcell.KeyEnd:
		t.top, t.skip = len(t.nodes), 0
		t.scroll(-t.height)
	default:
		return
	}
	if key == tcell.KeyEnd {
		t.selectNode(t.nodes[len(t.nodes)-1])
	} else {
		t.selectNode(t.nodes[t.top])
	}
	t.reveal = false
}

func (t *payloadTree) MouseHandler() func(tview.MouseAction, *tcell.EventMouse, func(tview.Primitive)) (bool, tview.Primitive) {
	return func(action tview.MouseAction, event *tcell.EventMouse, focus func(tview.Primitive)) (bool, tview.Primitive) {
		if !t.pane.u.treeWrap {
			return t.TreeView.MouseHandler()(action, event, func(tview.Primitive) { focus(t) })
		}
		x, y := event.Position()
		if !t.InRect(x, y) {
			return false, nil
		}
		switch action {
		case tview.MouseLeftDown:
			focus(t)
		case tview.MouseLeftClick:
			_, top, _, _ := t.GetInnerRect()
			if i := y - top; i >= 0 && i < len(t.rows) {
				n := t.rows[i].node
				if n.widget != t.GetCurrentNode() {
					t.selectNode(n)
					t.reveal = false
				}
				t.GetSelectedFunc()(n.widget)
			}
		case tview.MouseScrollUp:
			t.scroll(-1)
		case tview.MouseScrollDown:
			t.scroll(1)
		default:
			return false, nil
		}
		return true, nil
	}
}
