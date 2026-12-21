package katui

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/orn1983/katui/internal/webui"
)

func TestAutoPayloadDetection(t *testing.T) {
	schema, wire := protoTreeFixture(t,
		`syntax="proto3"; package demo;
		message Event { string id = 1; fixed64 total = 6; }
		message Other { string fallback = 1; fixed64 amount = 6; }`, `{"id":"alpha"}`)
	header := []string{"demo.Event"}
	conflict := []string{"demo.Event", "demo.Other"}
	framed := append([]byte{0, 0, 0, 0, 1, 0}, wire...)
	// ASCII '1' is also field 6 with wire type fixed64, followed by eight bytes.
	ambiguous := []byte("123456789")
	for _, tc := range []struct {
		name                  string
		value                 []byte
		hints                 []string
		framing, format, part string
	}{
		{"header", wire, header, "raw", "proto-tree", "demo.Event"},
		{"header before JSON", ambiguous, header, "raw", "proto-tree", "demo.Event"},
		{"JSON before fallback", ambiguous, nil, "raw", "json", "123456789"},
		{"same type twice", wire, []string{"demo.Event", "demo.Event"}, "raw", "proto-tree", "demo.Event"},
		{"fallback", wire, nil, "raw", "proto-tree", "demo.Other"},
		{"conflict", wire, conflict, "raw", "proto-tree", "demo.Other"},
		{"Confluent", framed, header, "confluent", "proto-tree", "demo.Event"},
		{"invalid header match", []byte("{\"a\":1}"), header, "raw", "json", "\"a\": 1"},
		{"UTF-8 BOM", []byte("\ufeff{\"id\":34}"), nil, "raw", "json", "\"id\": 34"},
		{"XML", []byte("<a><b/></a>"), nil, "raw", "xml", "\n  <b/>"},
		{"unknown fields only", []byte{0x10, 1}, header, "raw", "", ""},
		{"binary", []byte{0xff}, nil, "raw", "", ""},
		{"malformed XML", []byte("<a>"), nil, "raw", "", ""},
		{"text", []byte("plain"), nil, "raw", "", ""},
		{"empty", []byte{}, nil, "raw", "", ""},
		{"empty with header", []byte{}, header, "raw", "proto-tree", "demo.Event"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view, err := schema.Decode(t.Context(), tc.value, tc.hints, webui.InspectOptions{
				Mode: "auto", Fallback: "demo.Other", Framing: tc.framing, Type: "demo.Other",
			})
			if err != nil || view.Format != tc.format || !strings.Contains(view.Text+view.Notice, tc.part) || (view.Tree != nil) != (tc.format == "proto-tree") {
				t.Fatalf("got %+v, %v", view, err)
			}
		})
	}
	if got, err := inspectAuto(t.Context(), wire, header, nil, nil, 100); err != nil || got.format != "" {
		t.Fatalf("no schema: %+v, %v", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := inspectAuto(ctx, wire, header, schema.loadedSchema, &protoProfile{}, 100); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
}

func TestAutoProtobufDefaults(t *testing.T) {
	schema, _ := protoTreeFixture(t, `syntax="proto3"; package demo;
		message Event { int32 count = 1; bool ok = 2; string id = 3; }
		message Other { bool accepted = 1; }`, "{}")
	for _, data := range [][]byte{{8, 0}, {16, 0}, {26, 0}, {8, 0, 32, 42}} {
		out, err := inspectAuto(t.Context(), data, []string{"demo.Event"}, schema.loadedSchema,
			&protoProfile{Message: "demo.Other"}, 100)
		if err != nil || out.message != "demo.Event" {
			t.Errorf("explicit defaults in %x: got %+v, %v", data, out, err)
		}
	}
}

func TestAutoMixedComparison(t *testing.T) {
	s, wire := protoTreeFixture(t,
		`syntax="proto3"; package demo; message Event { bytes ip = 1; }`, `{"ip":"wAACBw=="}`)
	formats := map[string]string{"demo.Event#1": "ip"}
	opts := webui.InspectOptions{Mode: "auto-compare", Fallback: "demo.Event", FieldFormats: formats}
	view, err := s.Decode(t.Context(), wire, nil, opts)
	if err != nil || !strings.Contains(view.Text, "192.0.2.7") || view.Tree != nil {
		t.Fatalf("web comparison: %+v, %v", view, err)
	}
	u := newUI(t.Context(), &broker{})
	profiles := map[string]profile{"events": {Mode: "auto", Protobuf: &protoProfile{Message: opts.Fallback}, schema: s.loadedSchema, FieldFormats: formats}}
	var records []*storedRecord
	for _, data := range [][]byte{wire, []byte("<root><x/></root>"), []byte("{\"count\":7}"), []byte("hello"), {0xff}} {
		records = append(records, retainedRecord(t, nil, data))
	}
	got := u.preparePayload(t.Context(), records, profiles, "auto", true, true, u.b.inspectionLimits(true, false))
	for _, part := range []string{"192.0.2.7", "<root>\n  <x/>", "\"count\": 7", "hello", "/w=="} {
		if !strings.Contains(got.text, part) || got.tree != nil || len(got.jsonRanges) != 2 || got.incomplete {
			t.Fatalf("mixed terminal comparison missing %q: %+v", part, got)
		}
	}
}

func TestAutoInspectorTransitions(t *testing.T) {
	s, wire := protoTreeFixture(t,
		`syntax="proto3"; package demo; message Event { bytes ip = 1; }`, `{"ip":"wAACBw=="}`)
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	r := retainedRecord(t, nil, wire)
	xml := retainedRecord(t, nil, []byte("<root><child>sample</child></root>"))
	u.post(func() {
		screen.SetSize(160, 42)
		u.changeWorkspace(2)
		u.updateProfile(r.id.Topic, profile{Mode: "auto", schema: s.loadedSchema, Protobuf: &protoProfile{Message: "demo.Event"}}, "")
		u.buffer(r)
		u.refreshView()
		u.inspector.focusViewer()
	})
	waitKeyboardState(t, u, "Auto did not focus the Protobuf tree", func() bool {
		return u.inspector.tree.HasFocus() && treeContains(u.inspector.result.tree, "ip")
	})
	// While the palette is open, Follow can replace the tree with text.
	// Closing it must not restore focus to a button that is no longer visible.
	u.post(func() {
		u.followLatest = true
		u.app.SetFocus(u.inspector.treeBar.GetItem(1))
		u.palette()
		xml.id.offset = 1
		u.buffer(xml)
	})
	clusterKey(t, screen, tcell.KeyEscape, 0, 0)
	waitKeyboardState(t, u, "stale Protobuf tree after switching to XML", func() bool {
		p := u.inspector
		return p.viewer.HasFocus() && p.result.tree == nil && strings.Contains(p.result.text, "\n  <child>sample</child>")
	})
	clusterKey(t, screen, tcell.KeyRune, 'm', 0)
	clusterKey(t, screen, tcell.KeyEnd, 0, 0)
	clusterKey(t, screen, tcell.KeyEnter, 0, 0)
	waitKeyboardState(t, u, "XML tree not shown", func() bool {
		return u.inspector.tree.HasFocus() && treeContains(u.inspector.result.tree, "sample")
	})
	clusterKey(t, screen, tcell.KeyRune, 'j', 0)
	waitKeyboardState(t, u, "XML subtree not shown", func() bool {
		return strings.Contains(schemaEditorText(screen), "<child>sample</child>") && u.inspector.tree.GetCurrentNode().GetText() == "<child>"
	})
}

func TestAutoBinaryPreviews(t *testing.T) {
	u := newUI(t.Context(), &broker{})
	binary := retainedRecord(t, nil, []byte(strings.Repeat("\x80", 256)))
	prefixBytes, limited, err := renderValue(t.Context(), binary, 128)
	if err != nil || !limited || len(prefixBytes) != 128 {
		t.Fatalf("binary read limit: got %d bytes, limited=%t, error %v", len(prefixBytes), limited, err)
	}
	const previewSize = 64 << 10
	value := strings.Repeat("\xff", previewSize+1)
	store := newPayloadStore(t.TempDir(), int64(len(value)))
	t.Cleanup(store.close)
	retained := retainedRecord(t, store, []byte(value))
	previewOnly := retainedRecord(t, store, []byte(value))
	// Three 0xff bytes encode as four slashes. The preview ends in one extra byte.
	prefix := strings.Repeat("////", previewSize/3)
	limits := payloadLimits{structured: previewSize, rendered: 2 * previewSize}
	for _, tc := range []struct {
		mode         string
		record       *storedRecord
		full         bool
		want, notice string
	}{
		{"auto", retained, false, prefix + "/w==", "preview truncated"},
		{"auto", previewOnly, true, prefix + "/w==", errPayloadQuota.Error()},
		{"auto-compare", retained, true, prefix + "//8=", "structured input exceeds"},
	} {
		got := u.preparePayload(t.Context(), []*storedRecord{tc.record}, nil, tc.mode, tc.full, false, limits)
		if got.text != tc.want || !got.incomplete || !strings.Contains(got.warning, "Base64") || !strings.Contains(got.warning, tc.notice) {
			t.Errorf("%s: got %d bytes, incomplete=%t, warning=%q", tc.notice, len(got.text), got.incomplete, got.warning)
		}
	}
	raw := u.preparePayload(t.Context(), []*storedRecord{retained}, nil, "raw", false, false, limits)
	if !strings.Contains(raw.text, "�") || strings.Contains(raw.warning, "Base64") {
		t.Error("explicit Raw preview changed to Base64")
	}
	if data, err := retained.full(); err != nil || string(data) != value {
		t.Fatalf("retained binary changed: %v", err)
	}
}
