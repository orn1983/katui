package katui

import (
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

var treeActions = []struct {
	scope       string
	open, close rune
}{
	{"Children", 'o', 'O'},
	{"Subtree", 'r', 'R'},
	{"All", '+', '-'},
}

func (p *payloadPane) hasTreeActions() bool {
	return p.showingTree() && p.tree.GetRoot() != nil && len(p.tree.GetRoot().GetChildren()) > 0
}

func (p *payloadPane) newTreeBar() *tview.Flex {
	bar := tview.NewFlex()
	// Keep the three pairs together in a wide fullscreen inspector.
	bar.SetDrawFunc(func(_ tcell.Screen, x, y, w, h int) (int, int, int, int) {
		return x, y, min(w, 57), h
	})
	for _, action := range treeActions {
		label := tview.NewTextView().SetWrap(false).SetTextAlign(tview.AlignCenter).SetText(action.scope)
		bar.AddItem(label, 0, len(action.scope)+1, false)
		for _, key := range []rune{action.open, action.close} {
			sign := "+"
			if key == action.close {
				sign = "−"
				bar.AddItem(nil, 1, 0, false)
			}
			text := sign
			if key != '+' && key != '-' {
				text += keyHint(string(key))
			}
			b := tview.NewButton(text).SetSelectedFunc(func() { p.treeAction(key) })
			b.SetFocusFunc(p.updateNavigation)
			bar.AddItem(b, 0, 2, false)
		}
	}
	return bar
}

func (p *payloadPane) treeAction(key rune) bool {
	if !p.hasTreeActions() {
		return false
	}
	t := p.tree
	target := t.GetCurrentNode()
	if target == nil || key == '+' || key == '-' {
		target = t.GetRoot()
	} else if n := target.GetReference().(*payloadNode); len(target.GetChildren()) == 0 && n.parent != nil {
		// A scalar acts on its containing branch.
		target = n.parent.widget
	}
	switch key {
	case 'o', 'O':
		t.cancelExpansion()
		target.Expand()
		for _, child := range target.GetChildren() {
			if key == 'o' {
				p.materialize(child.GetReference().(*payloadNode))
			}
			child.SetExpanded(key == 'o' && len(child.GetChildren()) > 0)
		}
	case 'r', '+':
		if t.expanding == nil || t.expanding.root != target {
			t.expand(&treeExpansion{target, []*tview.TreeNode{target}})
		}
	case 'R', '-':
		t.cancelExpansion()
		target.CollapseAll()
		t.selectNode(target.GetReference().(*payloadNode))
	default:
		return false
	}
	t.reveal = true
	if !t.HasFocus() {
		p.focusViewer()
	}
	return true
}

type treeExpansion struct {
	root  *tview.TreeNode
	stack []*tview.TreeNode
}

func (t *payloadTree) cancelExpansion() {
	if t.expanding != nil {
		t.expanding = nil
		t.pane.updateNavigation()
	}
}

// Prepare lazy branches in short turns on the UI thread. Open them together
// at the end so a long operation doesn't redraw a growing tree every frame.
func (t *payloadTree) expand(job *treeExpansion) {
	start := time.Now()
	for len(job.stack) > 0 {
		last := len(job.stack) - 1
		w := job.stack[last]
		job.stack = job.stack[:last]
		t.pane.materialize(w.GetReference().(*payloadNode))
		for _, child := range w.GetChildren() {
			n := child.GetReference().(*payloadNode)
			if n.lazyChildren != nil || len(n.children) != 0 {
				job.stack = append(job.stack, child)
			}
		}
		if len(job.stack) > 0 && time.Since(start) >= 8*time.Millisecond {
			if t.expanding != job {
				t.expanding = job
				t.pane.updateNavigation()
			}
			go t.pane.u.post(func() {
				if t.expanding == job {
					t.expand(job)
				}
			})
			return
		}
	}
	job.root.ExpandAll()
	t.reveal = true
	t.cancelExpansion()
}
