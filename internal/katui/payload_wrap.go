package katui

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"
)

// wrappedLineEnd returns the first soft break or the end of text. Prefer
// wrapping after whitespace, but keep as much of a long token as will fit.
func wrappedLineEnd(text string, width int) int {
	width = max(1, width)
	// Only tabs can occupy more cells than their UTF-8 byte count.
	if len(text) <= width && !strings.Contains(text, "\t") {
		return len(text)
	}
	var cells, lastBreak int
	var hasWord bool
	for at := 0; at < len(text); {
		size, columns, space := 1, 1, text[at] == ' '
		// ASCII followed by a non-ASCII rune can start a combined grapheme.
		if text[at] >= utf8.RuneSelf || text[at] < ' ' || at+1 < len(text) && text[at+1] >= utf8.RuneSelf {
			cluster, _, w, _ := uniseg.FirstGraphemeClusterInString(text[at:], -1)
			r, _ := utf8.DecodeRuneInString(cluster)
			size, columns, space = len(cluster), graphemeWidth(cluster, w), unicode.IsSpace(r)
		}
		if cells+columns > width {
			// Consume a separator after an exactly full word so that the next
			// row starts with its first letter. Always fit at least one cluster.
			if at == 0 || space && hasWord {
				return at + size
			}
			if lastBreak > 0 {
				return lastBreak
			}
			return at
		}
		at += size
		cells += columns
		if !space {
			hasWord = true
		} else if hasWord {
			lastBreak = at
		}
	}
	return len(text)
}

// Cache only the extra row starts introduced by wrapping. Physical line
// starts, selection offsets and syntax colors all refer to the original text.
type payloadBreak struct {
	row, offset int
}

type payloadWrapping struct {
	width            int
	physical, offset int // next line and byte to measure
	breaks           []payloadBreak
}

func (v *payloadText) setWrap(enabled bool) {
	v.wrap = enabled
	_, _, width, _ := v.GetInnerRect()
	v.reflow(width)
}

func (v *payloadText) reflow(width int) {
	if !v.wrap {
		width = 0
	} else if width <= 0 {
		return
	}
	if v.wrapped.width == width {
		return
	}
	// Keep the first visible byte in view when resizing or toggling wrap.
	top := v.visualLine(v.top).start
	v.wrapped = payloadWrapping{width: width}
	v.top, v.left = v.visualRow(top), 0
	if v.mode != payloadScroll {
		v.ensureVisible()
	}
}

// Measure only as far as the requested visual row or document offset, even
// if a single string in the document is many megabytes long.
func (v *payloadText) wrapThrough(row, offset int) {
	w := &v.wrapped
	if w.width == 0 || v.doc.width <= w.width {
		return
	}
	for w.physical < len(v.doc.lines) && (w.physical+len(w.breaks) <= row || w.offset < offset) {
		_, end := v.line(w.physical)
		w.offset += wrappedLineEnd(v.doc.text[w.offset:end], w.width)
		if w.offset == end {
			w.physical++
			w.offset++ // physical newline
		} else {
			w.breaks = append(w.breaks, payloadBreak{w.physical + len(w.breaks) + 1, w.offset})
		}
	}
}

func (v *payloadText) visualRow(offset int) int {
	v.wrapThrough(-1, offset)
	breaks := v.wrapped.breaks
	return v.row(offset) + sort.Search(len(breaks), func(i int) bool { return breaks[i].offset > offset })
}

type payloadVisualLine struct {
	physical, start, end int
}

func (v *payloadText) visualLine(row int) payloadVisualLine {
	v.wrapThrough(row, 0)
	breaks := v.wrapped.breaks
	i := sort.Search(len(breaks), func(i int) bool { return breaks[i].row > row })
	physical := row - i
	start, end := v.line(physical)
	if i > 0 && breaks[i-1].row == row {
		start = breaks[i-1].offset
	}
	if i < len(breaks) && breaks[i].row == row+1 {
		end = breaks[i].offset
	}
	return payloadVisualLine{physical, start, end}
}

func (v *payloadText) clampRow(row int) int {
	v.wrapThrough(row, 0)
	return max(0, min(row, len(v.doc.lines)+len(v.wrapped.breaks)-1))
}

func (v *payloadText) clampTop(top, height int) int {
	page := max(0, height-1)
	return max(0, v.clampRow(top+page)-page)
}

func (v *payloadText) position(line payloadVisualLine, target int, byCell bool) payloadColumn {
	if target == 0 {
		return payloadColumn{}
	}
	text := v.doc.text[line.start:line.end]
	if !v.wrap {
		return v.doc.position(line.physical, text, target, byCell)
	}
	// Checkpoints for a physical line don't apply to a substring of it.
	return scanPayloadLine(text, payloadColumn{}, target, byCell)
}

// The end offset of a soft line belongs to the next row. Clicking in the
// margin or moving vertically to a shorter line should stay on this row.
func (v *payloadText) cursorAt(line payloadVisualLine, column int) int {
	at := line.start + v.position(line, column, true).byteOffset
	if at == line.end && at < len(v.doc.text) && v.doc.text[at] != '\n' {
		at = line.start + v.position(line, line.end-line.start-1, false).byteOffset
	}
	return at
}
