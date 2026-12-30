package katui

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

const previewScrollDelay = 60 * time.Millisecond

type payloadRenderJob struct {
	cancel      context.CancelFunc
	release     func()
	copyRequest uint64
	run         func()
}

type payloadPane struct {
	u                                        *ui
	root, bar, content, treeBar              *tview.Flex
	dialog                                   *dialog
	metadata, navigation, status             *tview.TextView
	viewer, nodeView                         *payloadText
	pair                                     *recordPair
	document                                 payloadDocument
	expanded                                 bool
	mode, loadButton                         *tview.Button
	confirmLoad                              func(bool)
	loadCanceled                             bool
	search                                   *tview.InputField
	tree                                     *payloadTree
	deepestWidget                            int
	delimButton, headerButton, profileButton *tview.Button
	protoType                                *tview.DropDown
	protoSchema                              *loadedSchema
	protoTypeSuffix                          string
	records                                  []*storedRecord
	full, comparison, metadataTab            bool
	modeName, profileTopic                   string
	result                                   payloadResult
	renderJob                                *payloadRenderJob
	searchCancel, nodeCancel                 context.CancelFunc
	revision, searchRevision, nodeRevision   uint64
	textMatches                              [][2]int
	treeMatches                              []*payloadNode
	match                                    int
	rendering                                bool
	previewTimer                             *time.Timer
	previewHidden                            bool
}

func (u *ui) newPayloadPane(full, comparison bool, records []*storedRecord) *payloadPane {
	p := &payloadPane{u: u, full: full, comparison: comparison, records: records, modeName: "raw", match: -1}
	p.root = tview.NewFlex().SetDirection(tview.FlexRow)
	if !full && !comparison {
		p.root.SetBorder(true).SetTitle(" Record inspector ")
	}
	p.bar = tview.NewFlex()
	p.content = tview.NewFlex().SetDirection(tview.FlexRow)
	p.metadata = tview.NewTextView().SetTextColor(tcell.ColorSilver).SetScrollable(true).SetWrap(false)
	p.status = tview.NewTextView().SetDynamicColors(true).SetTextColor(tcell.ColorLightGoldenrodYellow)
	p.navigation = tview.NewTextView().SetDynamicColors(true).SetWordWrap(true)
	p.navigation.SetBackgroundColor(tcell.GetColor("#131b25"))
	p.navigation.SetDrawFunc(func(screen tcell.Screen, x, y, w, h int) (int, int, int, int) {
		style := tcell.StyleDefault.Foreground(tcell.ColorSlateGray)
		for col := range w {
			screen.SetContent(x+col, y, tview.Borders.Horizontal, nil, style)
		}
		return x + 1, y + 1, max(0, w-2), max(0, h-1)
	})
	if !full && !comparison {
		p.sizeViewerFooter(p.root, nil)
	}
	p.viewer = newPayloadText(p.copyText)
	p.nodeView = newPayloadText(p.copyText)
	p.nodeView.setWrap(u.treeWrap)
	p.viewer.jsonColorsOff, p.nodeView.jsonColorsOff = u.jsonColorsOff, u.jsonColorsOff
	p.nodeView.SetDrawFunc(func(screen tcell.Screen, x, y, w, h int) (int, int, int, int) {
		if h < 2 {
			return x, y, w, h
		}
		for col := range w {
			screen.SetContent(x+col, y, tview.Borders.Horizontal, nil, tcell.StyleDefault.Foreground(tcell.ColorSilver))
		}
		return x, y + 1, w, h - 1
	})
	p.viewer.modeChanged, p.nodeView.modeChanged = p.updateNavigation, p.updateNavigation
	if !full && !comparison {
		p.viewer.onSelect, p.nodeView.onSelect = u.stopFollowing, u.stopFollowing
	}
	p.tree = p.newTreeView()
	p.treeBar = p.newTreeBar()
	p.mode = tview.NewButton("").SetSelectedFunc(p.chooseFormat)
	p.delimButton = tview.NewButton(buttonLabel("Delimiter", "d")).SetSelectedFunc(p.delimiterDialog)
	p.headerButton = tview.NewButton(buttonLabel("Header", "Alt+H")).SetSelectedFunc(p.toggleHeader)
	p.profileButton = tview.NewButton(buttonLabel("Columns", "o")).SetSelectedFunc(func() { p.editProfile(csvMode(p.modeName)) })
	p.protoType = tview.NewDropDown().SetLabel(buttonLabel("Type", "T")+" ").
		SetTextOptions("", "", "", " ▾", "Choose type ▾")
	p.search = tview.NewInputField().SetLabel(buttonLabel("Find", "/") + "  ")
	p.search.SetChangedFunc(func(string) { p.scheduleSearch() })
	p.search.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter || key == tcell.KeyEscape {
			p.focusViewer()
		}
	})
	p.metadata.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(ev, nil, p.metadata) })
	if len(records) > 0 {
		p.profileTopic = records[0].id.Topic
		p.modeName = u.profile(p.profileTopic).Mode
	}
	if comparison {
		p.modeName = textMode(p.modeName)
		if len(records) > 1 {
			p.initPair()
		}
	}
	p.rebuild()
	return p
}

func (p *payloadPane) newTreeView() *payloadTree {
	tree := &payloadTree{TreeView: tview.NewTreeView(), pane: p}
	p.deepestWidget = 0
	tree.SetDrawFunc(func(_ tcell.Screen, x, y, width, height int) (int, int, int, int) {
		// Deep connector columns can run outside the viewport and stall
		// tview's drawing loop. Align labels when indentation crowds them out.
		clipped := width <= 12
		if !clipped && p.deepestWidget*3 >= width-12 {
			// A collapsed deep branch should no longer flatten visible siblings.
			tree.GetRoot().Walk(func(w, _ *tview.TreeNode) bool {
				clipped = clipped || w.GetReference().(*payloadNode).widgetDepth*3 >= width-12
				return !clipped && w.IsExpanded()
			})
		}
		tree.flat = clipped
		tree.SetGraphics(!clipped).SetAlign(clipped)
		return x, y, width, height
	})
	tree.SetFocusFunc(p.updateNavigation)
	tree.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		current := tree.GetCurrentNode()
		if current != nil {
			// tview's Home/End scroll without moving the current node. Keep
			// the target for tree actions visible, as in the wrapped view.
			if !p.u.treeWrap && (e.Key() == tcell.KeyHome || e.Key() == tcell.KeyEnd || shortcutRune(e) == 'G') {
				n := tree.GetRoot()
				if e.Key() != tcell.KeyHome {
					for n.IsExpanded() && len(n.GetChildren()) > 0 {
						n = n.GetChildren()[len(n.GetChildren())-1]
					}
				}
				tree.selectNode(n.GetReference().(*payloadNode))
				return nil
			}
			if e.Key() == tcell.KeyLeft {
				if current.IsExpanded() && len(current.GetChildren()) > 0 {
					tree.cancelExpansion()
					current.Collapse()
				} else if n, ok := current.GetReference().(*payloadNode); ok && n.parent != nil {
					tree.SetCurrentNode(n.parent.widget)
					p.showNode(n.parent)
				}
				return nil
			}
			if e.Key() == tcell.KeyRight {
				if !current.IsExpanded() {
					current.Expand()
				} else if children := current.GetChildren(); len(children) > 0 {
					tree.SetCurrentNode(children[0])
					p.showNode(children[0].GetReference().(*payloadNode))
				}
				return nil
			}
		}
		e = p.u.viewerKeys(e, nil, nil)
		if p.u.treeWrap {
			tree.wrappedKey(e)
			return nil
		}
		return e
	})
	tree.SetChangedFunc(func(n *tview.TreeNode) {
		if v, ok := n.GetReference().(*payloadNode); ok {
			p.showNode(v)
		}
	})
	tree.SetSelectedFunc(func(n *tview.TreeNode) {
		if value := p.selectedByteField(); value != nil {
			p.chooseFieldFormat(value)
			return
		}
		if n.IsExpanded() {
			tree.cancelExpansion()
			n.Collapse()
		} else {
			n.Expand()
		}
	})
	return tree
}

func (p *payloadPane) updateNavigation() {
	k := keyHint
	colorsHint := ""
	if jsonColorMode(p.modeName) {
		colorsHint = k(string(toggleColorsKey)) + " " + toggleColorText(p.u.jsonColorsOff) + "   "
	}
	if p.showingTree() {
		state := "[ ]"
		if p.u.treeWrap {
			state = "[x]"
		}
		colorsHint += k("Shift+W") + " Wrap " + tview.Escape(state) + "   "
	}
	if !p.full && !p.comparison && p.profileTopic != "" {
		state := "[ ]"
		if p.u.profile(p.profileTopic).AutoloadLarge {
			state = "[x]"
		}
		colorsHint += k("Shift+L") + " " + autoloadLabel + " " + tview.Escape(state) + "   "
	}
	schemaHint := ""
	if protoMode(p.modeName) || p.modeName == "auto" {
		schemaHint = k("u") + " Schema editor   " + k("Alt+B") + " Browse files"
		if p.modeName == "proto-tree" || p.modeName == "auto" && p.showingTree() {
			schemaHint += "   " + k(string(formatFieldKey)) + " Format field"
		} else if p.modeName == "proto-pretty" && !p.comparison && len(p.records) == 1 && len(p.u.profile(p.profileTopic).FieldFormats) > 0 {
			schemaHint += "   " + k("m") + " Protobuf tree for field formats"
		}
		schemaHint += "\n"
	}
	if p.treeBar.HasFocus() {
		p.navigation.SetText(k("Tab/Shift+Tab") + " Choose tree action   " + k("Enter") + " Apply")
		return
	}
	if p.tree.HasFocus() {
		if p.tree.expanding != nil {
			p.navigation.SetText("Expanding tree…   " + k("-") + " Collapse all")
			return
		}
		p.navigation.SetText(schemaHint + colorsHint + "[::b]Tree[-:-:-]  " + k("Arrows/hjkl") + " Navigate   " +
			k("←/h") + " Collapse or parent   " + k("→/l") + " Expand or child")
		return
	}
	mode := payloadScroll
	viewHint := ""
	if p.pair != nil {
		viewHint = k("i") + " Switch side   "
	}
	if p.viewer.HasFocus() {
		mode = p.viewer.mode
	} else if p.pair != nil && p.pair.right.HasFocus() {
		mode = p.pair.right.mode
	} else if p.nodeView.HasFocus() {
		mode = p.nodeView.mode
		viewHint = "[::b]Node preview[-:-:-] · "
	}
	line := "Scroll · " + k("Arrows/hjkl") + " Scroll  " + k("Space") + " Cursor"
	switch mode {
	case payloadCursor:
		line = "Cursor · " + k("Arrows/hjkl") + " Move  " + k("0/$") + " Line  " + k("v") + " Select"
	case payloadSelection:
		line = "Selection · " + k("Arrows/hjkl") + " Extend  " + k("0/$") + " Line"
	}
	pan := k("Alt+←/→") + " Pan 8  " + k("Ctrl+←/→") + " Pan half  "
	if p.showingTree() && p.u.treeWrap {
		pan = ""
	}
	p.navigation.SetText(schemaHint + colorsHint + viewHint + line + "  " + k("y") + " Copy selection   " + pan + k("Esc") + " Back")
}

func (u *ui) setTreeWrap(enabled bool) {
	u.treeWrap = enabled
	apply := func(p *payloadPane) {
		p.nodeView.setWrap(enabled)
		p.tree.reveal = true
		p.updateNavigation()
	}
	if u.inspector != nil {
		apply(u.inspector)
	}
	for _, p := range u.modalPayloads {
		apply(p)
	}
}

func (p *payloadPane) toggleAutoload() {
	if len(p.records) == 0 {
		p.notice("Select a record first")
		return
	}
	selected := p.u.profile(p.profileTopic)
	selected.AutoloadLarge = !selected.AutoloadLarge
	p.u.updateProfile(p.profileTopic, selected, "autoload_large")
	p.updateNavigation()
	if p.records[0].truncated() {
		p.refresh()
	}
}

func (p *payloadPane) toggleJSONColors() {
	u := p.u
	u.jsonColorsOff = !u.jsonColorsOff
	if u.inspector != nil {
		u.inspector.applyJSONColors()
	}
	for _, pane := range u.modalPayloads {
		pane.applyJSONColors()
	}
	if err := u.prefs.saveJSONColors(u.jsonColorsOff); err != nil {
		p.notice("Saving preferences: " + err.Error())
	}
}

func (p *payloadPane) applyJSONColors() {
	off := p.u.jsonColorsOff
	p.viewer.jsonColorsOff, p.nodeView.jsonColorsOff = off, off
	if p.pair != nil {
		p.pair.right.jsonColorsOff = off
	}
	if root := p.tree.GetRoot(); root != nil {
		root.Walk(func(w, _ *tview.TreeNode) bool {
			w.SetColor(w.GetReference().(*payloadNode).treeColor(off))
			return true
		})
	}
	p.updateNavigation()
}

func (p *payloadPane) sizeViewerFooter(frame *tview.Flex, notice *tview.TextView) {
	lastWidth := -1
	frame.SetDrawFunc(func(_ tcell.Screen, _, _, _, _ int) (int, int, int, int) {
		x, y, width, height := frame.GetInnerRect()
		if p.comparison && width != lastWidth {
			p.dialog.wrapComparisonButtons(width)
			lastWidth = width
		}
		maxFooterRows := height / 2
		treeBar := notice == nil && p.hasTreeActions()
		if treeBar {
			// Keep the toolbar still between mouse-down and click, even if
			// the new focus changes how many lines the footer needs.
			room := max(0, height-5) // Format, status, toolbar, tree and preview.
			metadata := min(3, room, max(1, room-2))
			frame.ResizeItem(p.metadata, metadata, 0)
			maxFooterRows = min(maxFooterRows, room-metadata)
		} else if notice == nil {
			maxFooterRows = min(maxFooterRows, height-4)
		}
		lines := len(tview.WordWrap(p.navigation.GetText(false), width-2))
		lines = min(lines, max(0, maxFooterRows-1))
		rows := 0
		if lines > 0 {
			rows = lines + 1 // Include the divider.
		}
		frame.ResizeItem(p.navigation, rows, 0)
		if notice == nil && !treeBar {
			frame.ResizeItem(p.metadata, min(3, max(0, height-3-rows)), 0)
		} else if notice != nil {
			rows := 0
			if text := notice.GetText(false); text != "" {
				rows = min(2, len(tview.WordWrap(text, width)))
			}
			frame.ResizeItem(notice, rows, 0)
		}
		return x, y, width, height
	})
}

func (p *payloadPane) rebuildFormatBar() {
	p.mode.SetLabel(buttonLabel("Format", "m") + " · " + modeLabels[indexOf(modes, p.modeName)])
	p.bar.Clear()
	p.bar.AddItem(p.mode, 0, 1, false)
	if csvMode(p.modeName) {
		p.bar.AddItem(p.delimButton, 13, 0, false).AddItem(p.headerButton, 14, 0, false)
		p.profileButton.SetLabel(buttonLabel("Columns", "o"))
		p.bar.AddItem(p.profileButton, 11, 0, false)
	} else if protoMode(p.modeName) || p.modeName == "auto" {
		schemaLabel := "Choose schema"
		if p.modeName == "auto" {
			schemaLabel = "Protobuf schema"
		} else if p.protoSchema != nil {
			schemaLabel = "Schema"
			p.bar.ResizeItem(p.mode, 0, 4)
			p.bar.AddItem(p.protoType, 0, 5, false).AddItem(nil, 1, 0, false)
		}
		label := buttonLabel(schemaLabel, "u")
		p.profileButton.SetLabel(label)
		p.bar.AddItem(p.profileButton, tview.TaggedStringWidth(label)+2, 0, false)
	}
}

func (p *payloadPane) rebuild() {
	p.updateNavigation()
	p.syncProtoType()
	p.rebuildFormatBar()
	p.root.Clear()
	if !p.full && !p.comparison {
		p.root.AddItem(p.metadata, 3, 0, false)
	} else if p.full {
		source := fmt.Sprintf("%d retained records", len(p.records))
		if len(p.records) == 1 {
			source = strings.SplitN(metadataText(p.records[0]), "\n", 2)[0]
		}
		p.metadata.SetText(source)
		p.root.AddItem(p.metadata, 1, 0, false)
	}
	p.root.AddItem(p.bar, 1, 0, false)
	if p.full {
		p.root.AddItem(p.search, 1, 0, false)
	}
	if p.pair != nil {
		p.root.AddItem(p.pair.toolbar, 1, 0, false)
	} else {
		p.root.AddItem(p.status, 1, 0, false)
	}
	p.root.AddItem(p.content, 0, 1, true)
	if !p.full && !p.comparison {
		p.root.AddItem(p.navigation, 2, 0, false)
	}
	p.layout()
	if p.dialog != nil {
		p.dialog.focusables = p.focusables()
	}
}
func (p *payloadPane) showingTree() bool {
	return !p.metadataTab && p.result.tree != nil && (treeMode(p.modeName) || p.modeName == "auto")
}

func (p *payloadPane) layout() {
	p.content.Clear()
	if p.pair != nil {
		p.content.AddItem(p.viewer, 0, 1, true).AddItem(p.pair.right, 0, 1, false)
	} else if !p.showingTree() {
		p.content.AddItem(p.viewer, 0, 1, true)
	} else {
		if p.hasTreeActions() {
			p.content.AddItem(p.treeBar, 1, 0, false)
		}
		p.content.AddItem(p.tree, 0, 2, true).AddItem(p.nodeView, 0, 1, false)
	}
}
func (p *payloadPane) focusables() []tview.Primitive {
	controls := []tview.Primitive{p.viewer}
	if p.pair != nil {
		controls = append(controls, p.pair.right)
		if p.pair.prev != nil {
			for _, button := range []*tview.Button{p.pair.pin, p.pair.prev, p.pair.next} {
				if !button.IsDisabled() {
					controls = append(controls, button)
				}
			}
		}
	}
	if p.showingTree() {
		controls = []tview.Primitive{p.tree, p.nodeView}
	}
	if p.full {
		controls = append(controls, p.search)
	}
	controls = append(controls, p.mode)
	if csvMode(p.modeName) {
		controls = append(controls, p.delimButton, p.headerButton, p.profileButton)
	} else if protoMode(p.modeName) || p.modeName == "auto" {
		if p.protoSchema != nil {
			controls = append(controls, p.protoType)
		}
		controls = append(controls, p.profileButton)
	}
	if p.hasTreeActions() {
		for i := range p.treeBar.GetItemCount() {
			if b, ok := p.treeBar.GetItem(i).(*tview.Button); ok {
				controls = append(controls, b)
			}
		}
	}
	return controls
}
func (p *payloadPane) cycle(reverse bool) bool {
	seq := p.focusables()
	i := 0
	for index, w := range seq {
		if w.HasFocus() {
			i = index
			break
		}
	}
	if reverse {
		i--
	} else {
		i++
	}
	if i < 0 || i >= len(seq) {
		return false
	}
	p.u.app.SetFocus(seq[i])
	return true
}
func (p *payloadPane) focusViewer() {
	p.flushPreview()
	p.root.SetBorderColor(p.u.accent)
	if p.showingTree() {
		p.u.app.SetFocus(p.tree)
	} else if p.pair != nil && p.pair.rightActive {
		p.u.app.SetFocus(p.pair.right)
	} else {
		p.u.app.SetFocus(p.viewer)
	}
}

func (p *payloadPane) chooseFormat() {
	list := p.u.newList().ShowSecondaryText(false)
	d := p.u.dialog("Payload format", list, list)
	d.cancel = func() {
		d.close()
		p.focusViewer()
	}
	for i, mode := range modes {
		if p.comparison && treeMode(mode) {
			continue
		}
		list.AddItem(modeLabels[i], "", 0, func() {
			d.close()
			p.changeMode(mode)
			p.focusViewer()
		})
		if mode == p.modeName {
			list.SetCurrentItem(list.GetItemCount() - 1)
		}
	}
	d.hint(keyHint("Enter") + " Choose format  " + keyHint("Esc") + " Back")
	d.button("Back", "Esc", d.cancel)
}
func (p *payloadPane) topics() []string {
	set := map[string]bool{}
	for _, r := range p.records {
		set[r.id.Topic] = true
	}
	return sortedKeys(set)
}
func (p *payloadPane) setRecord(record *storedRecord) {
	first := len(p.records) == 0
	if record == nil {
		p.records = nil
		p.clearRender()
		p.profileTopic = ""
		p.syncProtoType()
		p.updateNavigation()
		p.metadata.SetText("Select a record")
		return
	}
	p.records = []*storedRecord{record}
	if p.previewTimer == nil && !p.previewHidden {
		p.clearRender()
	} else {
		// The previous document was already cleared when scrolling began.
		p.cancelRender()
	}
	if p.profileTopic != record.id.Topic {
		p.profileTopic = record.id.Topic
		p.updateNavigation()
	}
	mode := p.u.profile(p.profileTopic).Mode
	if p.modeName != mode {
		p.modeName = mode
		p.rebuild()
	} else {
		p.syncProtoType()
	}
	if p.previewHidden {
		return
	}
	if first || p.u.followLatest || p.root.HasFocus() {
		p.startRender()
		return
	}
	p.renderAfter(previewScrollDelay)
}

func (p *payloadPane) flushPreview() {
	if p.previewTimer != nil {
		// If the timer has fired, its worker already owns this render.
		if p.previewTimer.Stop() {
			go p.renderJob.run()
		}
		p.previewTimer = nil
	}
}

func (p *payloadPane) setPreviewVisible(visible bool) {
	if visible == !p.previewHidden {
		return
	}
	p.previewHidden = !visible
	if visible && p.rendering {
		// A list-only Copy View is already preparing this record.
		p.metadata.SetText("")
		return
	}
	p.refresh()
}
func (p *payloadPane) changeMode(mode string) {
	if p.modeName == mode {
		return
	}
	p.modeName = mode
	if topics := p.topics(); len(topics) == 1 {
		selected := p.u.profile(topics[0])
		selected.Mode = mode
		p.u.updateProfile(topics[0], selected, "mode")
	}
	p.rebuild()
	p.refresh()
}
func (p *payloadPane) notice(text string) {
	if p.confirmLoad != nil {
		return
	}
	if p.dialog != nil {
		p.dialog.say(text)
	} else {
		p.u.say(text)
	}
}
func (p *payloadPane) cancelRender() {
	p.tree.expanding = nil
	if p.previewTimer != nil {
		// A stopped timer never starts the worker that normally releases the file.
		if p.previewTimer.Stop() && p.renderJob.release != nil {
			p.renderJob.release()
		}
		p.previewTimer = nil
	}
	p.rendering = false
	p.revision++
	p.searchRevision++
	p.nodeRevision++
	if p.searchCancel != nil {
		p.searchCancel()
		p.searchCancel = nil
	}
	if p.nodeCancel != nil {
		p.nodeCancel()
		p.nodeCancel = nil
	}
	if job := p.renderJob; job != nil {
		// An explicit copy still owns its source if the selection changes.
		if job.copyRequest == 0 || job.copyRequest != p.u.clipboardRequest.Load() {
			job.cancel()
		}
		p.renderJob = nil
	}
}
func (p *payloadPane) refresh() {
	p.syncProtoType()
	p.clearRender()
	if !p.previewHidden {
		p.startRender()
	}
}

func (p *payloadPane) clearRender() {
	p.cancelRender()
	p.loadCanceled = false
	hadTreeFocus := p.tree.HasFocus() || p.nodeView.HasFocus() || p.treeBar.HasFocus()
	if p.tree.GetRoot() != nil {
		// The widget caches visible nodes with references to the decoded payload.
		p.tree = p.newTreeView()
	}
	p.result = payloadResult{}
	p.textMatches = nil
	p.treeMatches = nil
	p.match = -1
	p.status.SetText("")
	if !p.full && !p.comparison && len(p.records) > 0 {
		p.metadata.SetText("")
	}
	if p.dialog != nil {
		p.dialog.say("")
	}
	p.document = payloadDocument{}
	p.viewer.setDocument(payloadDocument{})
	if p.pair != nil {
		p.pair.result = payloadResult{}
		p.pair.document = payloadDocument{}
		p.pair.right.setDocument(payloadDocument{})
		p.updatePair()
	}
	p.nodeView.setDocument(payloadDocument{})
	p.layout()
	if p.dialog != nil {
		p.dialog.focusables = p.focusables()
	}
	if hadTreeFocus && !p.previewHidden {
		p.focusViewer()
	}
	if p.metadataTab {
		p.showMetadata(true)
	}
}

func (p *payloadPane) startRender() {
	p.renderAfter(0)
}

func (p *payloadPane) renderAfter(delay time.Duration) {
	if len(p.records) == 0 {
		p.updateLoadButton()
		return
	}
	ctx, cancel := context.WithCancel(p.u.ctx)
	job := &payloadRenderJob{cancel: cancel}
	p.renderJob = job
	revision := p.revision
	records := p.records
	split := p.pair != nil
	keepLeft := p.pinnedPayloadReady()
	var result payloadResult
	var doc payloadDocument
	if split {
		records = []*storedRecord{records[p.pair.leftIndex()], records[p.pair.rightIndex]}
		if keepLeft {
			result, doc = p.result, p.document
		}
	} else {
		records = append([]*storedRecord(nil), records...)
	}
	preferences := map[string]profile{}
	for _, record := range records {
		preferences[record.id.Topic] = p.u.profile(record.id.Topic)
	}
	mode := p.modeName
	// Keep the comparison's field formats in its all-records search view.
	if mode == "proto-pretty" && (p.comparison || len(records) > 1) {
		mode = "proto-compare"
	} else if mode == "auto" && (p.comparison || len(records) > 1) {
		mode = "auto-compare"
	}
	autoload := func(r *storedRecord) bool {
		return r.truncated() && r.fullAvailable() && preferences[r.id.Topic].AutoloadLarge
	}
	previewLimits := p.u.b.inspectionLimits(false, false)
	fullLimits := p.u.b.inspectionLimits(true, p.expanded)
	inspector := !p.full && !p.comparison
	if !inspector || autoload(records[0]) {
		job.release = p.u.holdPayloads(records)
	}
	p.rendering = true
	p.updateLoadButton()
	if !split && (!inspector || !p.previewHidden && p.root.HasFocus()) {
		status := "Preparing payload…"
		if p.expanded {
			status = "Loading full payload…"
		}
		if p.full {
			status += "  " + keyHint("Esc") + " Cancel"
		}
		p.status.SetText(status)
	}
	run := func() {
		defer cancel()
		prepare := func(batch []*storedRecord, combined bool) (payloadResult, payloadDocument) {
			var result payloadResult
			full := p.full || autoload(batch[0])
			limits := previewLimits
			if full {
				limits = fullLimits
			}
			if p.comparison && protoMode(mode) {
				result = p.u.prepareProtobufColumn(ctx, batch[0], preferences, mode, combined, limits)
			} else {
				// A comparison can read retained values within the preview budget.
				full = full || p.comparison && (mode == "auto-compare" || mode == "xml")
				result = p.u.preparePayload(ctx, batch, preferences, mode, full, combined, limits)
			}
			// Reuse a schema loaded for the first column in the second column.
			for topic, schema := range result.schemas {
				pref := preferences[topic]
				pref.schema = schema
				preferences[topic] = pref
			}
			return result, indexPayloadText(ctx, result.text, result.jsonRanges...)
		}
		var right payloadResult
		var rightDoc payloadDocument
		if split {
			// Publish both columns in one revision, even if a decoder is slow.
			if !keepLeft {
				result, doc = prepare(records[:1], false)
			}
			right, rightDoc = prepare(records[1:], false)
		} else {
			result, doc = prepare(records, len(records) > 1 || p.comparison)
		}
		var metadata string
		if inspector && ctx.Err() == nil {
			metadata = metadataText(records[0])
		}
		if ctx.Err() != nil && job.release == nil {
			return
		}
		p.u.post(func() {
			if job.release != nil {
				job.release()
			}
			if ctx.Err() != nil {
				return
			}
			if job.copyRequest != 0 && job.copyRequest == p.u.clipboardRequest.Load() {
				p.copyRendered(job.copyRequest, result)
			}
			if p.revision != revision {
				return
			}
			p.rendering = false
			p.renderJob = nil
			p.previewTimer = nil
			for topic, pref := range preferences {
				if pref.schema == nil {
					continue
				}
				current := p.u.profile(topic)
				if current.schema == nil && current.Protobuf == pref.Protobuf {
					current.schema = pref.schema
					p.u.updateProfile(topic, current, "")
				}
			}
			p.syncProtoType()
			if p.previewHidden {
				return
			}
			if inspector {
				p.metadata.SetText(metadata)
			}
			p.result = result
			p.document = doc
			if treeMode(p.modeName) || p.modeName == "auto" {
				p.updateNavigation()
			}
			p.updateLoadButton()
			if split {
				p.pair.result, p.pair.document = right, rightDoc
				p.updatePair()
			} else if !p.full {
				p.showRenderStatus()
			}
			if p.dialog != nil && (result.warning != "" || right.warning != "") {
				p.dialog.say(strings.TrimSpace(result.warning + "\n" + right.warning))
			}
			if !p.metadataTab {
				if !keepLeft {
					p.viewer.setDocument(doc)
				}
				if split {
					p.pair.right.setDocument(rightDoc)
				}
				if result.tree != nil {
					root := p.treeWidget(result.tree)
					p.tree.SetRoot(root).SetCurrentNode(root)
					root.Expand()
					p.showNode(result.tree)
				}
				p.layout()
				if result.tree != nil && p.viewer.HasFocus() || result.tree == nil && (p.tree.HasFocus() || p.nodeView.HasFocus()) {
					p.focusViewer()
				}
			}
			if p.dialog != nil {
				p.dialog.focusables = p.focusables()
			}
			if p.full {
				p.scheduleSearch()
			}
		})
	}
	if delay > 0 {
		// Start decoding off the event loop. Only a completed preview needs a draw.
		job.run = run
		p.previewTimer = time.AfterFunc(delay, run)
	} else {
		go run()
	}
}
func (n *payloadNode) treeColor(off bool) tcell.Color {
	if !off {
		switch n.treeKind() {
		case "object":
			return jsonObjectColor
		case "array":
			return jsonArrayColor
		case "string":
			return jsonStringColor
		case "number":
			return jsonNumberColor
		case "enum":
			return tcell.ColorGold
		case "bytes":
			return tcell.ColorTurquoise
		case "boolean":
			return jsonBoolColor
		case "null":
			return jsonNullColor
		}
	}
	return tview.Styles.PrimaryTextColor
}

func (p *payloadPane) treeWidget(n *payloadNode) *tview.TreeNode {
	if n.widget == nil {
		n.widget = tview.NewTreeNode(p.treeLabel(n)).SetColor(n.treeColor(p.u.jsonColorsOff)).SetReference(n).SetExpanded(false)
	}
	return n.widget
}

func (p *payloadPane) materialize(n *payloadNode) {
	w := p.treeWidget(n)
	if len(w.GetChildren()) == 0 {
		for _, child := range n.childNodes() {
			child.widgetDepth = n.widgetDepth + 1
			p.deepestWidget = max(p.deepestWidget, child.widgetDepth)
			w.AddChild(p.treeWidget(child))
		}
	}
}

func (p *payloadPane) showNode(n *payloadNode) {
	p.tree.reveal = true
	if p.tree.preview == n.widget {
		return
	}
	p.tree.preview = n.widget
	p.materialize(n)
	if p.nodeCancel != nil {
		p.nodeCancel()
	}
	p.nodeRevision++
	generation := p.nodeRevision
	if n.parent == nil && (!p.result.incomplete || n.value == nil && len(n.children) > 0) {
		p.nodeView.setDocument(p.document)
		return
	}
	p.nodeView.setDocument(payloadDocument{})
	ctx, cancel := context.WithCancel(p.u.ctx)
	p.nodeCancel = cancel
	limit := p.u.b.inspectionLimits(p.full, p.expanded).rendered
	isXML := p.modeName == "xml-tree"
	go func() {
		defer cancel()
		out := renderText{limit: limit}
		var jsonRanges []payloadJSONRange
		if isXML {
			out.writeXMLPreview(ctx, n)
		} else {
			raw, err := marshalJSONNode(ctx, n.value, limit)
			var text string
			if err == nil {
				text, err = prettyJSON(ctx, raw, limit)
			}
			if err != nil {
				out.WriteString("Node cannot be formatted within the display limits. Select a smaller branch.")
			} else {
				out.writeSafe(ctx, text)
				jsonRanges = []payloadJSONRange{{0, out.builder.Len()}}
			}
		}
		doc := indexPayloadText(ctx, out.String(), jsonRanges...)
		p.u.post(func() {
			if p.nodeRevision == generation && ctx.Err() == nil {
				p.nodeView.setDocument(doc)
				if out.limited {
					p.notice("Node text reached the display limit. Select a smaller branch.")
				}
			}
		})
	}()
}

func (p *payloadPane) showMetadata(on bool) {
	if pair := p.pair; pair != nil {
		p.metadataTab = on
		p.viewer.setDocument(p.comparisonDocument(pair.leftIndex(), p.document))
		pair.right.setDocument(p.comparisonDocument(pair.rightIndex, pair.document))
		p.updatePair()
		return
	}
	hadFocus := p.viewer.HasFocus() || p.tree.HasFocus() || p.nodeView.HasFocus() || p.treeBar.HasFocus()
	p.metadataTab = on
	if on {
		var out strings.Builder
		for _, r := range p.records {
			out.WriteString(metadataText(r))
			out.WriteString("\n\n")
		}
		doc := indexPayloadText(p.u.ctx, out.String())
		p.viewer.setDocument(doc)
	} else {
		p.viewer.setDocument(p.document)
	}
	p.layout()
	if hadFocus {
		p.focusViewer()
	}
}

func (p *payloadPane) canLoadFull() bool {
	return p.full && !p.rendering && !p.expanded && p.result.canExpand
}

func (p *payloadPane) updateLoadButton() {
	if p.loadButton == nil {
		return
	}
	d := p.dialog
	show := p.canLoadFull() || p.loadCanceled
	label := "Load full"
	if p.loadCanceled {
		label = "Retry"
	}
	p.loadButton.SetLabel(buttonLabel(label, "Alt+L"))
	p.loadButton.SetDisabled(!show)
	d.footer.Clear()
	for _, button := range d.buttons {
		if button != p.loadButton || show {
			d.footer.AddItem(button, tview.TaggedStringWidth(button.GetLabel())+2, 0, false)
		}
	}
}

func (p *payloadPane) loadFull() {
	if p.loadCanceled {
		p.refresh()
		return
	}
	if !p.canLoadFull() || p.confirmLoad != nil {
		return
	}
	d := p.dialog
	buttons, focusables := d.buttons, d.focusables
	previousHint := d.status.GetText(false)
	p.confirmLoad = func(load bool) {
		p.confirmLoad = nil
		d.buttons, d.focusables = buttons, focusables
		p.updateLoadButton()
		p.focusViewer()
		if load {
			p.expanded = true
			p.refresh()
		} else {
			d.hint(previousHint)
		}
	}
	d.buttons, d.focusables = nil, nil
	d.footer.Clear()
	load := d.button("Load", "Enter", func() { p.confirmLoad(true) })
	d.button("Cancel", "Esc", func() { p.confirmLoad(false) })
	d.hint("Load the entire retained payload?\nParsing and formatting may use substantial memory.")
	p.u.app.SetFocus(load)
}

func (p *payloadPane) showRenderStatus() {
	notice := tview.Escape(safe(strings.ReplaceAll(p.result.warning, "\n", " · "), false))
	if p.canLoadFull() {
		notice = keyHint("Alt+L") + " Load full · " + notice
	}
	if notice == "" && p.dialog == nil {
		k := keyHint
		notice = k("?") + " Copy actions · " + k("s") + " Save · " + k("z") + " Fullscreen"
	}
	p.status.SetText(notice)
}

func (p *payloadPane) scheduleSearch() {
	if !p.full || p.rendering {
		return
	}
	p.searchRevision++
	revision := p.searchRevision
	if p.searchCancel != nil {
		p.searchCancel()
		p.searchCancel = nil
	}
	query := p.search.GetText()
	tree, text := p.result.tree, p.result.text
	p.match = -1
	p.textMatches = nil
	p.treeMatches = nil
	p.viewer.match = [2]int{}
	if query == "" {
		p.showRenderStatus()
		return
	}
	if len(query) > 4096 {
		p.status.SetText("Search text is limited to 4 KiB")
		return
	}
	ctx, cancel := context.WithCancel(p.u.ctx)
	p.searchCancel = cancel
	p.status.SetText("Searching…")
	formats := make(map[string]map[string]string)
	if tree != nil && (protoMode(p.modeName) || p.modeName == "auto") {
		for _, topic := range p.topics() {
			formats[topic] = p.u.profile(topic).FieldFormats
		}
	}
	go func() {
		defer cancel()
		timer := time.NewTimer(200 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		pattern, err := regexp.Compile("(?i)" + regexp.QuoteMeta(query))
		if err != nil {
			p.u.post(func() {
				if p.searchRevision == revision {
					p.status.SetText("Could not search for that text")
				}
			})
			return
		}
		var positions [][2]int
		var matches []*payloadNode
		if tree != nil {
			stack := []*payloadNode{tree}
			for len(stack) > 0 && ctx.Err() == nil {
				n := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if pattern.MatchString(n.search) {
					matches = append(matches, n)
				} else if b, ok := n.value.(protoBytes); ok {
					if id, value := b.formatted(formats[b.topic]); id != "base64" && pattern.MatchString(value) {
						matches = append(matches, n)
					}
				}
				children := n.childNodes()
				for i := len(children) - 1; i >= 0; i-- {
					stack = append(stack, children[i])
				}
			}
		} else {
			for offset := 0; offset < len(text) && ctx.Err() == nil; {
				hit := pattern.FindStringIndex(text[offset:])
				if hit == nil {
					break
				}
				positions = append(positions, [2]int{offset + hit[0], offset + hit[1]})
				offset += hit[1]
			}
		}
		if ctx.Err() != nil {
			return
		}
		p.u.post(func() {
			if p.searchRevision != revision {
				return
			}
			p.textMatches = positions
			p.treeMatches = matches
			p.advance(1)
		})
	}()
}
func (p *payloadPane) advance(change int) {
	total := len(p.textMatches) + len(p.treeMatches)
	if total == 0 {
		p.status.SetText("No matches")
		return
	}
	if p.match < 0 {
		if change > 0 {
			p.match = 0
		} else {
			p.match = total - 1
		}
	} else {
		p.match = (p.match + change + total) % total
	}
	p.status.SetText(fmt.Sprintf("Match %d / %d  ·  ", p.match+1, total) + keyHint("n") + " Next  " + keyHint("p") + " Previous")
	if len(p.treeMatches) > 0 {
		node := p.treeMatches[p.match]
		path := []*payloadNode{node}
		for n := node.parent; n != nil; n = n.parent {
			path = append(path, n)
		}
		for i := len(path) - 1; i >= 0; i-- {
			n := path[i]
			p.materialize(n)
			if i > 0 {
				n.widget.Expand()
			}
		}
		p.tree.SetCurrentNode(node.widget)
		p.showNode(node)
	} else {
		hit := p.textMatches[p.match]
		p.viewer.match = hit
		p.viewer.selectBy(hit[0], false)
	}
}
func (p *payloadPane) shortcut(key rune) bool {
	var action func()
	switch key {
	case 'm':
		action = p.chooseFormat
	case formatFieldKey:
		if !p.showingTree() || p.modeName != "proto-tree" && p.modeName != "auto" {
			return false
		}
		if node := p.selectedByteField(); node != nil {
			p.chooseFieldFormat(node)
		} else {
			p.notice("Select a Protobuf bytes field to format it")
		}
		return true
	case toggleColorsKey:
		if !jsonColorMode(p.modeName) {
			return false
		}
		action = p.toggleJSONColors
	case toggleWrapKey:
		if !p.showingTree() {
			return false
		}
		p.u.setTreeWrap(!p.u.treeWrap)
		if err := p.u.prefs.saveTreeWrap(p.u.treeWrap); err != nil {
			p.notice("Saving preferences: " + err.Error())
		}
		return true
	case 'd':
		if !csvMode(p.modeName) {
			return false
		}
		action = p.delimiterDialog
	case 'h':
		if !csvMode(p.modeName) {
			return false
		}
		action = p.toggleHeader
	case 'o':
		if !csvMode(p.modeName) {
			return false
		}
		action = func() { p.editProfile(true) }
	case 'u':
		if p.metadataTab {
			return false
		}
		action = func() { p.editProfile(false) }
	case 'T':
		if p.protoSchema == nil || p.previewHidden {
			return false
		}
		action = func() {
			if p.protoType.IsOpen() {
				p.closeProtoTypes()
			}
			p.u.app.SetFocus(p.protoType)
			p.sendProtoTypeKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
		}
	case copyViewKey:
		p.copyView()
		return true
	case copyValueKey:
		p.copyValue()
		return true
	case 's', 'E':
		p.exportValue()
		return true
	case 'l', 'L':
		if !p.full {
			return false
		}
		p.loadFull()
		return true
	default:
		return false
	}
	if p == p.u.inspector && p.u.tableZoom {
		p.u.inspectSelectedRecord()
	}
	action()
	return true
}

func (p *payloadPane) chooseTopic(action func(string)) {
	choices := p.topics()
	if len(choices) == 0 {
		p.notice("Select a record first")
		return
	}
	if len(choices) == 1 {
		p.profileTopic = choices[0]
		p.syncProtoType()
		if action != nil {
			action(choices[0])
		}
		return
	}
	list := p.u.newList().ShowSecondaryText(false)
	d := p.u.dialog("Profile topic", list, list)
	for _, topic := range choices {
		list.AddItem(tview.Escape(safe(topic, false)), "", 0, func() {
			p.profileTopic = topic
			p.syncProtoType()
			d.close()
			if action != nil {
				action(topic)
			}
		})
	}
	d.button("Cancel", "Esc", d.close)
}
func (p *payloadPane) activeTopic(action func(string)) {
	if p.profileTopic != "" {
		action(p.profileTopic)
	} else {
		p.chooseTopic(action)
	}
}
func (p *payloadPane) toggleHeader() {
	p.activeTopic(func(topic string) {
		profile := p.u.profile(topic)
		profile.Header = !profile.Header
		p.u.updateProfile(topic, profile, "header")
		p.refresh()
		p.notice(fmt.Sprintf("CSV header row %t · %s", profile.Header, topic))
	})
}
func (p *payloadPane) delimiterDialog() {
	p.activeTopic(func(topic string) {
		profile := p.u.profile(topic)
		choices := []string{"Auto", ",", ";", "Tab", "|", "Custom"}
		current := profile.Delimiter
		if current == "" {
			current = "Auto"
		}
		i := indexOf(choices, current)
		if i == 0 && current != "Auto" {
			i = 5
		}
		form := tview.NewForm()
		selected := dropdown(form, "Delimiter", choices, i, nil)
		custom := field(form, "Custom delimiter", current)
		d := p.u.dialog("CSV delimiter · "+topic, form, form)
		apply := func() {
			idx, value := selected.GetCurrentOption()
			if idx == 5 {
				value = custom.GetText()
			}
			if _, err := delimiter(value, ""); err != nil {
				d.say(err.Error())
				return
			}
			profile.Delimiter = value
			p.u.updateProfile(topic, profile, "delimiter")
			d.close()
			p.refresh()
		}
		d.button("Apply", "a", apply)
		d.button("Cancel", "Esc", d.close)
	})
}
func (p *payloadPane) editProfile(csv bool) {
	p.chooseTopic(func(topic string) {
		if csv {
			p.csvEditor(topic)
		} else {
			p.protoEditor(topic)
		}
	})
}
