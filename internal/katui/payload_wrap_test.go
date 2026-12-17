package katui

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func TestWrappedLineEnd(t *testing.T) {
	for _, tc := range []struct {
		text  string
		width int
		first string
	}{
		{"", 5, ""},
		{"one two three", 9, "one two "},
		{"one two", 3, "one "},
		{"abcdefgh", 3, "abc"},
		{"  indented", 5, "  ind"},
		{"x\tabc", 6, "x\t"},
		{"e\u0301界A", 3, "e\u0301界"},
		{"👩🏽‍💻abc", 1, "👩🏽‍💻"},
		{"a🇮🇸b", 3, "a🇮🇸"},
	} {
		if got := tc.text[:wrappedLineEnd(tc.text, tc.width)]; got != tc.first {
			t.Errorf("wrapping %q at %d cells: got %q, want %q", tc.text, tc.width, got, tc.first)
		}
	}
}

func TestWrappedPayloadKeyboardSelection(t *testing.T) {
	var copied string
	v := newPayloadText(func(s string) { copied = s })
	v.SetRect(0, 0, 5, 2)
	const first = "e\u0301界👩🏽‍💻"
	const text = first + "abc def\nnext"
	v.setDocument(indexPayloadText(t.Context(), text))
	v.setWrap(true)
	key := v.InputHandler()
	for range 3 {
		key(tcell.NewEventKey(tcell.KeyRight, 0, tcell.ModShift), nil)
	}
	if got := v.selectedText(); got != first || v.visualRow(v.cursor) != 1 {
		t.Fatalf("selection ending at a soft break = %q on row %d", got, v.visualRow(v.cursor))
	}
	key(tcell.NewEventKey(tcell.KeyLeft, 0, 0), nil)
	if got := v.selectedText(); got != "e\u0301界" {
		t.Fatalf("left across the soft break split a grapheme: %q", got)
	}
	key(tcell.NewEventKey(tcell.KeyRight, 0, 0), nil)
	key(tcell.NewEventKey(tcell.KeyDown, 0, 0), nil)
	if got := v.selectedText(); got != first+"abc " || v.top != 1 {
		t.Fatalf("moving down a visual row selected %q at top %d", got, v.top)
	}
	key(tcell.NewEventKey(tcell.KeyDown, 0, 0), nil)
	key(tcell.NewEventKey(tcell.KeyRune, 'y', 0), nil)
	if copied != first+"abc def\n" {
		t.Fatalf("copied %q across soft and physical breaks", copied)
	}
}

func TestWrappedPayloadCursorStaysOnShortRows(t *testing.T) {
	v := newPayloadText(nil)
	v.SetRect(0, 0, 6, 2)
	v.setWrap(true)
	v.setDocument(indexPayloadText(t.Context(), "orange fig longer"))
	key := v.InputHandler()
	key(tcell.NewEventKey(tcell.KeyRune, ' ', 0), nil)
	key(tcell.NewEventKey(tcell.KeyEnd, 0, 0), nil)
	if v.cursor != len("orang") {
		t.Fatalf("End jumped past a full visual row to byte %d", v.cursor)
	}
	key(tcell.NewEventKey(tcell.KeyDown, 0, 0), nil)
	if v.cursor != len("orange fig") || v.offsetAt(1, 5) != v.cursor {
		t.Fatalf("moving to the margin skipped a short visual row: cursor=%d", v.cursor)
	}
	key(tcell.NewEventKey(tcell.KeyHome, 0, 0), nil)
	if v.cursor != len("orange ") {
		t.Fatalf("Home moved to byte %d instead of the start of the continuation", v.cursor)
	}
	v.setWrap(false)
	if v.left == 0 || v.top != 0 {
		t.Fatalf("unwrapping lost sight of cursor: top=%d, left=%d", v.top, v.left)
	}
}

func TestWrappedPayloadMouseAndColors(t *testing.T) {
	var copied string
	v := newPayloadText(func(s string) { copied = s })
	v.SetRect(0, 0, 8, 4)
	text := "\"key\": \"abcd def ghi\"\n\"long\": \"" + strings.Repeat("é", 300) + "\""
	v.setDocument(indexPayloadText(t.Context(), text, payloadJSONRange{0, len(text)}))
	v.setWrap(true)
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	check := func(row int, want rune, color tcell.Color) {
		t.Helper()
		v.Draw(screen)
		r, _, style, _ := screen.GetContent(0, row)
		if fg, _, _ := style.Decompose(); r != want || fg != color {
			t.Fatalf("row %d at top %d: got %q in %s, want %q in %s", row, v.top, r, fg, want, color)
		}
	}
	check(2, 'd', jsonStringColor)
	check(3, '"', jsonObjectColor)
	mouse := func(x, y int, action tview.MouseAction, button tcell.ButtonMask) {
		v.MouseHandler()(action, tcell.NewEventMouse(x, y, button, 0), func(tview.Primitive) {})
	}
	mouse(1, 1, tview.MouseLeftDown, tcell.Button1)
	mouse(3, 2, tview.MouseLeftUp, tcell.ButtonNone)
	v.InputHandler()(tcell.NewEventKey(tcell.KeyRune, 'y', 0), nil)
	if copied != "abcd def" {
		t.Fatalf("dragging over a wrap copied %q", copied)
	}
	mouse(0, 0, tview.MouseScrollDown, tcell.WheelDown)
	check(0, '"', jsonObjectColor)
	v.InputHandler()(tcell.NewEventKey(tcell.KeyEnd, 0, tcell.ModCtrl), nil)
	check(0, 'é', jsonStringColor)
	if v.left != 0 || v.selectedText() != copied {
		t.Fatal("scrolling a wrapped preview changed horizontal position or selection")
	}
}

func TestWrappedPayloadReflowAndLazyIndex(t *testing.T) {
	v := newPayloadText(nil)
	v.SetRect(0, 0, 20, 4)
	v.setWrap(true)
	v.setDocument(indexPayloadText(t.Context(), strings.Repeat("a", 1<<20)))
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	v.Draw(screen)
	key := v.InputHandler()
	key(tcell.NewEventKey(tcell.KeyCtrlA, 0, tcell.ModCtrl), nil)
	key(tcell.NewEventKey(tcell.KeyRune, ' ', 0), nil)
	key(tcell.NewEventKey(tcell.KeyRune, ' ', 0), nil)
	if len(v.wrapped.breaks) != 4 {
		t.Fatalf("indexed %d breaks for a four-row viewport", len(v.wrapped.breaks))
	}
	key(tcell.NewEventKey(tcell.KeyPgDn, 0, 0), nil)
	v.SetRect(0, 0, 10, 4)
	v.Draw(screen)
	if v.top != 6 || v.offsetAt(v.top, 0) != 60 {
		t.Fatalf("resize lost the top byte: top=%d, offset=%d", v.top, v.offsetAt(v.top, 0))
	}
	v.setDocument(indexPayloadText(t.Context(), "first\n\nlast line\n"))
	v.Draw(screen)
	if v.top != 0 || len(v.wrapped.breaks) != 0 || v.offsetAt(3, 0) != len(v.doc.text) {
		t.Fatal("stale wrap data or missing blank lines after replacing the document")
	}
	v.SetRect(0, 0, 5, 4)
	v.Draw(screen)
	if got := v.offsetAt(3, 0); got != len("first\n\nlast ") {
		t.Fatalf("continuation starts at byte %d", got)
	}
	v.setWrap(false)
	v.InputHandler()(tcell.NewEventKey(tcell.KeyRight, 0, 0), nil)
	if v.left == 0 || v.offsetAt(3, 0) != len(v.doc.text) {
		t.Fatal("disabling wrap did not restore horizontal scrolling and physical lines")
	}
}
