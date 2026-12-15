package katui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
)

func TestPrettyJSONKeepsStructureAndLiteralsWithinBudget(t *testing.T) {
	for _, raw := range []string{
		" \n" + `{"x":[], "x":[{}, 1e002, "escaped \" [{:}] \\ \u00fe", true, null]}` + "\t\r\n",
		strings.Repeat("[", 200) + `"leaf"` + strings.Repeat("]", 200),
	} {
		var want bytes.Buffer
		if err := json.Indent(&want, []byte(raw), "", "  "); err != nil {
			t.Fatal(err)
		}
		got, err := prettyJSON(t.Context(), []byte(raw), want.Len())
		if err != nil || got != want.String() {
			t.Fatalf("formatted JSON differs from json.Indent (error %v)", err)
		}
		if _, err := prettyJSON(t.Context(), []byte(raw), want.Len()-1); !errors.Is(err, errRenderLimit) {
			t.Fatalf("formatting over the display budget: %v", err)
		}
	}
}

func TestPrettyJSONBeyondStandardNesting(t *testing.T) {
	const depth = 10_001
	raw := []byte(strings.Repeat("[", depth) + "1" + strings.Repeat("]", depth))
	// Use a small display budget so the test doesn't need 200 MB of padding.
	if _, err := prettyJSON(t.Context(), raw, len(raw)*2); !errors.Is(err, errRenderLimit) {
		t.Fatalf("deep valid JSON should reach the output budget: %v", err)
	}
	if _, err := prettyJSON(t.Context(), raw[:len(raw)-1], math.MaxInt); err == nil || errors.Is(err, errRenderLimit) {
		t.Fatalf("incomplete JSON accepted as valid: %v", err)
	}
}

func TestFormattedJSONTokenColors(t *testing.T) {
	for _, tc := range []struct {
		line, token string
		color       tcell.Color
	}{
		{`  "a\":b": "escaped \\\\ \"quote\" {}",`, `"a\":b"`, tcell.ColorLightSkyBlue},
		{`  "a\":b": "escaped \\\\ \"quote\" {}",`, `"escaped \\\\ \"quote\" {}"`, tcell.ColorPaleGreen},
		{`  "count": -1.2e+05,`, "-1.2e+05", tcell.ColorWheat},
		{`  "valid": false,`, "false", tcell.ColorLightSalmon},
		{`  "absent": null`, "null", tcell.ColorSilver},
		{`  "items": [],`, "[]", tcell.ColorThistle},
		{`  "nested": {},`, "{}", tcell.ColorLightSkyBlue},
		{"  ],", ",", tcell.ColorDefault},
	} {
		colors := colorJSONLine(t.Context(), tc.line)
		start := strings.Index(tc.line, tc.token)
		if start < 0 {
			t.Fatalf("test token %q missing in %q", tc.token, tc.line)
		}
		for at := start; at < start+len(tc.token); at++ {
			if got := colors.at(at); got != tc.color {
				t.Fatalf("%q at byte %d of %q has color %v, want %v", tc.token, at, tc.line, got, tc.color)
			}
		}
	}
}

func TestFormattedJSONScopesColorsToDecodedRecords(t *testing.T) {
	u := newUI(t.Context(), &broker{})
	records := []*storedRecord{
		retainedRecord(t, nil, []byte(`{"good":true}`)),
		retainedRecord(t, nil, []byte(`{"broken":false`)),
	}
	profiles := map[string]profile{}
	limits := u.b.inspectionLimits(false, false)
	result := u.preparePayload(t.Context(), records, profiles, "pretty", false, true, limits)
	if !result.incomplete || len(result.jsonRanges) != 1 {
		t.Fatalf("expected one colored JSON document in a mixed comparison, got %+v", result)
	}
	span := result.jsonRanges[0]
	if got := result.text[span.start:span.end]; got != "{\n  \"good\": true\n}" {
		t.Fatalf("colored unexpected text %q", got)
	}
	if raw := u.preparePayload(t.Context(), records[:1], profiles, "raw", false, false, limits); len(raw.jsonRanges) != 0 {
		t.Fatalf("raw mode returned syntax colors: %+v", raw.jsonRanges)
	}
}

func TestFormattedJSONColorsWhilePanningAndCopying(t *testing.T) {
	text := "{\n  \"name\": \"" + strings.Repeat("é", 300) + "\"\n}"
	doc := indexPayloadText(t.Context(), text, payloadJSONRange{0, len(text)})
	if len(doc.longJSONLines) != 1 {
		t.Fatal("expected the long JSON line to have its color offsets indexed")
	}
	var copied string
	view := newPayloadText(func(s string) { copied = s })
	view.setDocument(doc)
	view.SetBackgroundColor(tcell.ColorDarkSlateGray)
	view.SetRect(0, 0, 10, 3)

	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	view.Draw(screen)
	// A terminal's default background can differ from the pane fill.
	for _, cell := range [][2]int{{0, 1}, {3, 1}, {9, 2}} {
		_, _, style, _ := screen.GetContent(cell[0], cell[1])
		if _, bg, _ := style.Decompose(); bg != view.GetBackgroundColor() {
			t.Fatalf("cell %v has background %v, want pane background %v", cell, bg, view.GetBackgroundColor())
		}
	}
	view.left = 256
	check := func(wantFG, wantBG tcell.Color) {
		t.Helper()
		view.Draw(screen)
		r, _, style, _ := screen.GetContent(0, 1)
		fg, bg, _ := style.Decompose()
		if r != 'é' || fg != wantFG || bg != wantBG {
			t.Fatalf("panned cell %q has style %v/%v, want é with %v/%v", r, fg, bg, wantFG, wantBG)
		}
	}
	check(tcell.ColorPaleGreen, view.GetBackgroundColor())
	copySelection := func() { view.InputHandler()(tcell.NewEventKey(tcell.KeyRune, 'y', 0), nil) }
	copySelection()
	if copied != "" {
		t.Fatalf("copied %q without a selection", copied)
	}
	view.jsonColorsOff = true
	check(tcell.ColorDefault, view.GetBackgroundColor())
	at := view.offsetAt(1, 0)
	view.match = [2]int{at, at + len("é")}
	check(tcell.ColorBlack, tcell.ColorYellow)
	view.selectRange(at, at+len("é"))
	check(tcell.ColorBlack, tcell.ColorLightSkyBlue)
	copySelection()
	if copied != "é" {
		t.Fatalf("copied %q from colored text", copied)
	}
	view.match = [2]int{}
	view.anchor = view.cursor
	view.jsonColorsOff = false
	check(tcell.ColorPaleGreen, view.GetBackgroundColor())
}

func TestRenderTextKeepsUTF8AndHonorsBudget(t *testing.T) {
	const limit = 256
	text := renderText{limit: limit}
	_, _ = text.WriteString(strings.Repeat("a", limit-1))
	_, _ = text.WriteString("☃")
	_, _ = text.WriteString("x")
	if !text.limited || len(text.String()) != limit-1 || !utf8.ValidString(text.String()) {
		t.Fatal("render output exceeded its budget or produced invalid UTF-8")
	}
}

func TestBoundedDisplayKeepsOriginalPayload(t *testing.T) {
	const value = "abc☃def"
	store := newPayloadStore(t.TempDir(), 64)
	t.Cleanup(store.close)
	path, err := store.save([]byte(value))
	if err != nil {
		t.Fatal(err)
	}
	record := &storedRecord{valueSize: len(value), fullPath: path, store: store}
	prefix, limited, err := renderValue(context.Background(), record, 4)
	if err != nil || !limited || string(prefix) != "abc" {
		t.Fatalf("display prefix %q, limited %t, error %v", prefix, limited, err)
	}
	display, limited, err := renderValue(t.Context(), record, math.MaxInt)
	if err != nil || limited || string(display) != value {
		t.Fatalf("full display %q, limited %t, error %v", display, limited, err)
	}
	full, err := record.full()
	if err != nil || string(full) != value {
		t.Fatalf("retained payload %q, error %v", full, err)
	}
}
