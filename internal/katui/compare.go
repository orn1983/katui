package katui

import (
	"context"
	"fmt"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// Keep both sides visible on an 80-column terminal, with room around the
// comparison on larger screens. Fullscreen search uses the entire terminal.
type comparisonFrame struct{ *tview.Flex }

func (f comparisonFrame) SetRect(x, y, width, height int) {
	w := min(160, max(76, width*9/10), max(1, width-4))
	h := min(42, max(1, height*9/10))
	f.Flex.SetRect(x+(width-w)/2, y+(height-h)/2, w, h)
}

// The ordinary payload viewer is the left column. Keep the checked snapshot
// intact for fullscreen search, but only decode the two visible records.
type recordPair struct {
	rightIndex      int
	pinnedIndex     int // -1 for adjacent pairs
	rightActive     bool
	right           *payloadText
	result          payloadResult
	document        payloadDocument
	toolbar         *tview.Flex
	pin, prev, next *tview.Button
}

func (pair *recordPair) leftIndex() int {
	if pair.pinnedIndex >= 0 {
		return pair.pinnedIndex
	}
	return pair.rightIndex - 1
}

// A reference pinned in the middle can be compared with rows on either side.
func (pair *recordPair) neighbor(step, count int) (int, bool) {
	next := pair.rightIndex + step
	if next == pair.pinnedIndex {
		next += step
	}
	return next, next >= 0 && next < count && (pair.pinnedIndex >= 0 || next > 0)
}

func (p *payloadPane) initPair() {
	pair := &recordPair{rightIndex: 1, pinnedIndex: -1, right: newPayloadText(p.copyText), toolbar: tview.NewFlex()}
	p.pair = pair
	pair.right.jsonColorsOff = p.u.jsonColorsOff
	pair.right.modeChanged = p.updateNavigation
	for _, viewer := range []*payloadText{p.viewer, pair.right} {
		viewer.SetBorder(true).SetTitleAlign(tview.AlignLeft)
		viewer.SetFocusFunc(func() {
			pair.rightActive = viewer == pair.right
			p.viewer.SetBorderColor(tcell.ColorSlateGray)
			pair.right.SetBorderColor(tcell.ColorSlateGray)
			viewer.SetBorderColor(p.u.accent)
		})
	}
	// An 80-column terminal leaves 74 cells inside the dialog.
	p.content.SetDrawFunc(func(_ tcell.Screen, x, y, width, height int) (int, int, int, int) {
		if width >= 74 {
			p.content.SetDirection(tview.FlexColumn)
		} else {
			p.content.SetDirection(tview.FlexRow)
		}
		return x, y, width, height
	})
	pair.toolbar.AddItem(p.status, 0, 1, false)
	if len(p.records) > 2 {
		pair.pin = tview.NewButton(buttonLabel("Pin left", "f")).SetSelectedFunc(p.togglePairPin)
		pair.prev = tview.NewButton(buttonLabel("Prev", "p")).SetSelectedFunc(func() { p.movePair(-1) })
		pair.next = tview.NewButton(buttonLabel("Next", "n")).SetSelectedFunc(func() { p.movePair(1) })
		pair.toolbar.AddItem(pair.pin, 14, 0, false).AddItem(pair.prev, 9, 0, false).AddItem(pair.next, 9, 0, false)
	}
}

func (p *payloadPane) updatePair() {
	pair := p.pair
	tab := "Payloads"
	if p.metadataTab {
		tab = "Metadata"
	}
	label, separator, prefix := "Pin left", "–", ""
	if pair.pinnedIndex >= 0 {
		label, separator, prefix = "Unpin left", " vs ", "Pinned · "
	}
	p.status.SetText(fmt.Sprintf("%s · %d%s%d of %d", tab, pair.leftIndex()+1, separator, pair.rightIndex+1, len(p.records)))
	if pair.prev != nil {
		_, prev := pair.neighbor(-1, len(p.records))
		_, next := pair.neighbor(1, len(p.records))
		pair.pin.SetLabel(buttonLabel(label, "f"))
		pair.prev.SetDisabled(!prev)
		pair.next.SetDisabled(!next)
	}
	title := func(i int, prefix string) string {
		r := p.records[i]
		return tview.Escape(fmt.Sprintf(" %sP%d @%s · %s ", prefix, r.id.Partition, integer(r.id.offset), safe(r.id.Topic, false)))
	}
	p.viewer.SetTitle(title(pair.leftIndex(), prefix))
	pair.right.SetTitle(title(pair.rightIndex, ""))
	if p.dialog != nil {
		p.dialog.focusables = p.focusables()
	}
}

func (p *payloadPane) togglePairPin() {
	pair := p.pair
	if pair.pin == nil {
		return
	}
	if pair.pinnedIndex < 0 {
		pair.pinnedIndex = pair.leftIndex()
	} else {
		left := pair.pinnedIndex
		pair.pinnedIndex = -1
		pair.rightIndex = max(1, pair.rightIndex)
		if left != pair.leftIndex() {
			p.refresh()
		}
	}
	p.updatePair()
	p.focusViewer()
}

func (p *payloadPane) pinnedPayloadReady() bool {
	// Even an empty payload has one indexed line. A format or schema
	// change clears the index until the new decode has been published.
	return p.pair != nil && p.pair.pinnedIndex >= 0 && len(p.document.lines) > 0
}

func (p *payloadPane) movePair(delta int) {
	pair := p.pair
	next, ok := pair.neighbor(delta, len(p.records))
	if !ok {
		return
	}
	pair.rightIndex = next
	if pair.pinnedIndex < 0 {
		p.refresh()
	} else {
		// Invalidate any pending decode without clearing the reference pane.
		p.cancelRender()
		p.dialog.say("")
		pair.result, pair.document = payloadResult{}, payloadDocument{}
		pair.right.setDocument(p.comparisonDocument(next, pair.document))
		p.updatePair()
		p.startRender()
	}
	p.focusViewer()
}

func (p *payloadPane) comparisonDocument(index int, payload payloadDocument) payloadDocument {
	if p.metadataTab {
		return indexPayloadText(p.u.ctx, metadataText(p.records[index]))
	}
	return payload
}

func (p *payloadPane) actionRecords() []*storedRecord {
	if p.pair == nil {
		return p.records
	}
	i := p.pair.leftIndex()
	if p.pair.rightActive {
		i = p.pair.rightIndex
	}
	return p.records[i : i+1]
}

// A wire-format prefix isn't a usable Protobuf preview. Read the retained
// value for this column only, keeping the ordinary preview budgets.
func (u *ui) prepareProtobufColumn(ctx context.Context, record *storedRecord, profiles map[string]profile, mode string, combined bool, limits payloadLimits) payloadResult {
	if !record.fullAvailable() {
		return payloadResult{incomplete: true, text: errPayloadQuota.Error()}
	}
	if record.valueSize > limits.structured {
		return payloadResult{incomplete: true, text: "Protobuf exceeds the preview limit.\nPress z for Fullscreen."}
	}
	result := u.preparePayload(ctx, []*storedRecord{record}, profiles, mode, true, combined, limits)
	if result.incomplete && len(result.jsonRanges) == 0 {
		result.text = "Cannot preview Protobuf.\n" + safe(result.warning, true)
		result.warning = ""
	}
	return result
}

// The comparison has a fixed set of actions. Wrap whole buttons on resize so
// the last actions remain visible and clickable in a stacked layout.
func (d *dialog) wrapComparisonButtons(width int) {
	d.footer.Clear().SetDirection(tview.FlexRow)
	var row *tview.Flex
	used := 0
	for _, button := range d.buttons {
		size := tview.TaggedStringWidth(button.GetLabel()) + 2
		if row == nil || used+size > width {
			row = tview.NewFlex()
			d.footer.AddItem(row, 1, 0, false)
			used = 0
		}
		row.AddItem(button, size, 0, false)
		used += size
	}
	d.root.ResizeItem(d.footer, d.footer.GetItemCount(), 0)
}
