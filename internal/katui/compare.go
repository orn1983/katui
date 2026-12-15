package katui

import (
	"context"
	"fmt"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// The ordinary payload viewer is the left column. Keep the checked snapshot
// intact for fullscreen search, but only decode the two visible records.
type recordPair struct {
	index       int
	rightActive bool
	right       *payloadText
	result      payloadResult
	document    payloadDocument
	toolbar     *tview.Flex
	prev, next  *tview.Button
}

func (p *payloadPane) initPair() {
	pair := &recordPair{right: newPayloadText(p.copyText), toolbar: tview.NewFlex()}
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
		pair.prev = tview.NewButton(buttonLabel("Prev", "p")).SetSelectedFunc(func() { p.movePair(-1) })
		pair.next = tview.NewButton(buttonLabel("Next", "n")).SetSelectedFunc(func() { p.movePair(1) })
		pair.toolbar.AddItem(pair.prev, 10, 0, false).AddItem(pair.next, 10, 0, false)
	}
}

func (p *payloadPane) updatePair() {
	pair := p.pair
	tab := "Payloads"
	if p.metadataTab {
		tab = "Metadata"
	}
	p.status.SetText(fmt.Sprintf("%s · %d–%d of %d   %s Switch side", tab, pair.index+1, pair.index+2, len(p.records), keyHint("i")))
	if pair.prev != nil {
		pair.prev.SetDisabled(pair.index == 0)
		pair.next.SetDisabled(pair.index+2 == len(p.records))
	}
	for side, viewer := range []*payloadText{p.viewer, pair.right} {
		r := p.records[pair.index+side]
		title := fmt.Sprintf(" P%d @%s · %s ", r.id.Partition, integer(r.id.offset), safe(r.id.Topic, false))
		viewer.SetTitle(tview.Escape(title))
	}
}

func (p *payloadPane) movePair(delta int) {
	next := p.pair.index + delta
	if next < 0 || next+2 > len(p.records) {
		return
	}
	p.pair.index = next
	p.refresh()
	p.focusViewer()
}

func (p *payloadPane) actionRecords() []*storedRecord {
	if p.pair == nil {
		return p.records
	}
	i := p.pair.index
	if p.pair.rightActive {
		i++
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
