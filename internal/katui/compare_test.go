package katui

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/encoding/protowire"
)

func TestCheckedRecordPairs(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "test")
	screen := clipboardScreen{tcell.NewSimulationScreen("UTF-8"), make(chan string, 1)}
	u, _ := startClusterUIWithScreen(t, nil, screen, "-b", "127.0.0.1:1")
	records := []*storedRecord{
		retainedRecord(t, nil, []byte("first")),
		retainedRecord(t, nil, []byte("second")),
		retainedRecord(t, nil, []byte("third")),
	}
	u.post(func() {
		screen.SetSize(140, 36)
		u.changeWorkspace(2)
		for i, r := range records {
			r.id.offset = int64(i + 10)
			u.buffer(r)
		}
		u.refreshView()
	})
	press := func(key rune) { clusterKey(t, screen, tcell.KeyRune, key, 0) }
	copyAndCheck := func(key rune, want string) {
		t.Helper()
		press(key)
		select {
		case got := <-screen.copied:
			if got != want {
				t.Fatalf("copied %q, want %q", got, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("no clipboard request")
		}
	}
	press('a')
	press('w')
	var p *payloadPane
	waitKeyboardState(t, u, "first pair did not appear side by side", func() bool {
		p = u.activePayloadPane()
		if p == nil || p.pair == nil || p.rendering {
			return false
		}
		x, y, w, _ := p.viewer.GetInnerRect()
		x2, y2, w2, _ := p.pair.right.GetInnerRect()
		return w > 0 && w2 > 0 && x+w < x2 && y == y2 && p.viewer.HasFocus() &&
			p.viewer.doc.text == "first" && p.pair.right.doc.text == "second" && p.pair.prev.IsDisabled()
	})
	clusterKey(t, screen, tcell.KeyTab, 0, 0)
	copyAndCheck(copyValueKey, "second")
	press('2')
	copyAndCheck(copyViewKey, metadataText(records[1]))
	press('n')
	press('n')
	waitKeyboardState(t, u, "metadata got overwritten or moved past the final pair", func() bool {
		return !p.rendering && p.pair.next.IsDisabled() && p.pair.right.HasFocus() &&
			p.viewer.doc.text == metadataText(records[1]) && p.pair.right.doc.text == metadataText(records[2])
	})
	press('1')
	copyAndCheck(copyViewKey, "third")
	press('z')
	waitKeyboardState(t, u, "fullscreen lost part of the checked snapshot", func() bool {
		full := u.activePayloadPane()
		return full.full && !full.rendering && strings.Contains(full.viewer.doc.text, "first") && strings.Contains(full.viewer.doc.text, "third")
	})
	press('z')
	waitKeyboardState(t, u, "lost right focus after fullscreen", p.pair.right.HasFocus)
	press('i')
	copyAndCheck(copyValueKey, "second")
	press('f')
	press('p')
	waitKeyboardState(t, u, "previous did not skip the pinned record", func() bool {
		return !p.rendering && p.pair.prev.IsDisabled() && p.viewer.doc.text == "second" && p.pair.right.doc.text == "first"
	})
	copyAndCheck(copyValueKey, "second")
	press('i')
	copyAndCheck(copyValueKey, "first")
	press('2')
	copyAndCheck(copyViewKey, metadataText(records[0]))
	press('1')
	press('f')
	u.post(func() { screen.SetSize(65, 32) })
	waitKeyboardState(t, u, "narrow comparison did not stack the first two records", func() bool {
		x, y, _, h := p.viewer.GetInnerRect()
		x2, y2, _, h2 := p.pair.right.GetInnerRect()
		bx, by, bw, _ := p.dialog.buttons[len(p.dialog.buttons)-1].GetRect()
		return x == x2 && y+h < y2 && h > 0 && h2 > 0 && p.viewer.doc.text == "first" && p.pair.right.doc.text == "second" &&
			bw > 0 && bx+bw <= 62 && by > y2+h2 && by < 30
	})
	clusterKey(t, screen, tcell.KeyEscape, 0, 0)
	waitKeyboardState(t, u, "lost selection after comparison", func() bool {
		return len(u.checked) == 3 && u.modalDepth == 0 && u.table.HasFocus()
	})
}

func TestPinnedComparisonPreservesReference(t *testing.T) {
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	var records []*storedRecord
	for i, label := range []string{"first", "reference", "third", "fourth", "last"} {
		r := retainedRecord(t, nil, []byte(label))
		r.id.offset = int64(i)
		records = append(records, r)
	}
	var p *payloadPane
	u.post(func() {
		screen.SetSize(200, 50)
		p = u.payloadDialog(false, records, "raw")
	})
	press := func(key rune) { clusterKey(t, screen, tcell.KeyRune, key, 0) }
	waitKeyboardState(t, u, "comparison was not floating and centered", func() bool {
		x, y, width, height := p.dialog.root.GetRect()
		return !p.rendering && x > 2 && y > 1 && x == (200-width)/2 && y == (50-height)/2
	})
	press('n')
	waitKeyboardState(t, u, "reference was not ready", func() bool {
		return !p.rendering && p.viewer.doc.text == "reference"
	})
	press('f')
	clusterKey(t, screen, tcell.KeyRight, 0, tcell.ModShift)
	press('n')
	press('n')
	waitKeyboardState(t, u, "paging replaced the reference or cleared its selection", func() bool {
		return !p.rendering && p.viewer.selectedText() == "r" && p.pair.right.doc.text == "last" &&
			strings.Contains(p.viewer.GetTitle(), "Pinned") && p.pair.next.IsDisabled()
	})
	press('2')
	press('p')
	waitKeyboardState(t, u, "pinned metadata was out of sync", func() bool {
		return !p.rendering && p.viewer.doc.text == metadataText(records[1]) && p.pair.right.doc.text == metadataText(records[3])
	})
	press('1')
	press('f')
	waitKeyboardState(t, u, "unpinning did not resume adjacent pairs", func() bool {
		return !p.rendering && p.viewer.doc.text == "third" && p.pair.right.doc.text == "fourth" &&
			!strings.Contains(p.viewer.GetTitle(), "Pinned")
	})
}

func TestComparisonDecodesEachRecordSeparately(t *testing.T) {
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	left := retainedRecord(t, nil, []byte(`{"id":1}`))
	right := retainedRecord(t, nil, []byte(`{"id":2}`))
	right.id.offset = 1
	var p *payloadPane
	u.post(func() {
		p = u.payloadDialog(false, []*storedRecord{left, right}, "pretty")
		p.showMetadata(true)
	})
	waitKeyboardState(t, u, "decoder replaced metadata or lost a JSON range", func() bool {
		return !p.rendering && p.viewer.doc.text == metadataText(left) && p.pair.right.doc.text == metadataText(right) &&
			len(p.result.jsonRanges) == 1 && len(p.pair.result.jsonRanges) == 1
	})
	clusterKey(t, screen, tcell.KeyRune, '1', 0)
	clusterKey(t, screen, tcell.KeyRune, 'i', 0)
	clusterKey(t, screen, tcell.KeyRune, toggleColorsKey, 0)
	clusterKey(t, screen, tcell.KeyRight, 0, tcell.ModShift)
	waitKeyboardState(t, u, "right pane selection or shared JSON colors failed", func() bool {
		return p.viewer.doc.text == "{\n  \"id\": 1\n}" && p.pair.right.doc.text == "{\n  \"id\": 2\n}" &&
			p.viewer.jsonColorsOff && p.pair.right.jsonColorsOff && p.pair.right.selectedText() == "{" && p.viewer.selectedText() == ""
	})
	clusterKey(t, screen, tcell.KeyEscape, 0, 0)
	waitKeyboardState(t, u, "Esc closed the comparison during selection", func() bool {
		return u.modalDepth == 1 && p.pair.right.mode != payloadSelection
	})
}

func TestCheckedProtobufRecordsUseInspectorSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.proto")
	if err := os.WriteFile(path, []byte(`syntax = "proto3"; package parcel;
message Audit { string summary = 1; }
message Dispatch { string destination = 1; }`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"proto-tree", "proto-pretty"} {
		t.Run(mode, func(t *testing.T) {
			u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
			var rows []*storedRecord
			for i, value := range []string{"Dock", "Gate", "Yard"} {
				// Both messages share the same wire format. Only the middle row
				// supplies its own type, so the other rows must use the fallback.
				r := &kgo.Record{Topic: "events", Offset: int64(i), Value: []byte("\x0a\x04" + value)}
				if i == 1 {
					r.Headers = []kgo.RecordHeader{{Key: "message-type", Value: []byte("parcel.Dispatch")}}
				}
				stored, err := saveRecord(r, nil)
				if err != nil {
					t.Fatal(err)
				}
				rows = append(rows, stored)
			}
			u.post(func() {
				screen.SetSize(140, 36)
				u.changeWorkspace(2)
				u.updateProfile("events", profile{Mode: mode, Protobuf: &protoProfile{
					Path: path, Message: "parcel.Audit", Framing: "raw",
				}}, "protobuf")
				for _, r := range rows {
					u.buffer(r)
				}
				u.refreshView()
			})
			waitKeyboardState(t, u, "inspector did not decode the first record", func() bool {
				return !u.inspector.rendering && strings.Contains(u.inspector.result.text, `"summary": "Dock"`)
			})
			checkPair := func(left, right string) {
				t.Helper()
				waitKeyboardState(t, u, "expected decoded fields "+left+" and "+right, func() bool {
					p := u.activePayloadPane()
					return p != nil && p.pair != nil && !p.rendering && p.modeName == "proto-pretty" &&
						strings.Contains(p.viewer.doc.text, left) && strings.Contains(p.pair.right.doc.text, right)
				})
			}
			clusterKey(t, screen, tcell.KeyRune, 'a', 0)
			clusterKey(t, screen, tcell.KeyRune, 'w', 0)
			checkPair(`"summary": "Dock"`, `"destination": "Gate"`)
			clusterKey(t, screen, tcell.KeyRune, 'n', 0)
			checkPair(`"destination": "Gate"`, `"summary": "Yard"`)
			clusterKey(t, screen, tcell.KeyRune, 'f', 0)
			clusterKey(t, screen, tcell.KeyRune, 'p', 0)
			checkPair(`"destination": "Gate"`, `"summary": "Dock"`)
			clusterKey(t, screen, tcell.KeyRune, 'T', tcell.ModShift)
			clusterKey(t, screen, tcell.KeyDown, 0, 0)
			clusterKey(t, screen, tcell.KeyEnter, 0, 0)
			checkPair(`"summary": "Gate"`, `"summary": "Dock"`)
		})
	}
}

func TestCheckedProtobufFieldFormats(t *testing.T) {
	schema, wire := protoTreeFixture(t, `syntax = "proto3"; package demo;
		message Event { bytes src_ip = 1; bytes dst_ip = 2; string label = 3; }`,
		`{"srcIp":"wAACBw==","dstIp":"wAACCw==","label":"wAACBw=="}`)
	// The same wire value belongs to different topics, each with its own rules.
	left, right := retainedRecord(t, nil, wire), retainedRecord(t, nil, wire)
	right.id.Topic = "other"
	short := retainedRecord(t, nil, protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), []byte{0xff}))
	short.id.offset = 1
	u, screen, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	u.post(func() {
		u.changeWorkspace(2)
		pref := profile{
			Mode:         "proto-pretty",
			schema:       schema.loadedSchema,
			Protobuf:     &protoProfile{Path: "event.proto", Message: "demo.Event", Framing: "raw"},
			FieldFormats: map[string]string{"@ip": "ip", "demo.Event#2": "base64"},
		}
		u.updateProfile("events", pref, "field_formats")
		pref.FieldFormats = map[string]string{"demo.Event#2": "ip"}
		u.updateProfile("other", pref, "field_formats")
		for _, record := range []*storedRecord{left, right, short} {
			u.buffer(record)
		}
		u.refreshView()
	})
	waitKeyboardState(t, u, "ordinary ProtoJSON lost its Base64 values", func() bool {
		return !u.inspector.rendering && strings.Contains(u.inspector.viewer.doc.text, `"srcIp": "wAACBw=="`) &&
			strings.Contains(u.inspector.viewer.doc.text, `"dstIp": "wAACCw=="`)
	})
	press := func(key rune) { clusterKey(t, screen, tcell.KeyRune, key, 0) }
	press('a')
	press('w')
	var pane *payloadPane
	waitKeyboardState(t, u, "comparison did not finish", func() bool {
		pane = u.activePayloadPane()
		return pane != nil && pane.pair != nil && !pane.rendering
	})
	u.post(func() {
		l, r := pane.viewer.doc.text, pane.pair.right.doc.text
		if !strings.Contains(l, `"srcIp": "192.0.2.7"`) || !strings.Contains(l, `"dstIp": "wAACCw=="`) ||
			!strings.Contains(r, `"srcIp": "wAACBw=="`) || !strings.Contains(r, `"dstIp": "192.0.2.11"`) ||
			!strings.Contains(l, `"label": "wAACBw=="`) {
			t.Errorf("comparison did not respect each topic's field rules:\nleft %s\nright %s", l, r)
		}
	})
	press('f')
	press('n')
	waitKeyboardState(t, u, "comparison did not page", func() bool {
		return !pane.rendering && pane.pair.rightIndex == 2
	})
	u.post(func() {
		if !strings.Contains(pane.viewer.doc.text, `"srcIp": "192.0.2.7"`) || !strings.Contains(pane.pair.right.doc.text, `"srcIp": "/w=="`) {
			t.Error("pinning lost the reference format or incompatible bytes did not fall back to Base64")
		}
		if !bytes.Equal(left.value, wire) || !bytes.Equal(right.value, wire) {
			t.Error("comparison modified the retained Protobuf bytes")
		}
	})
	press('/')
	waitKeyboardState(t, u, "checked-record search lost the per-topic formats", func() bool {
		full := u.activePayloadPane()
		return full != nil && full.full && !full.rendering && full.search.HasFocus() &&
			strings.Contains(full.viewer.doc.text, `"srcIp": "192.0.2.7"`) &&
			strings.Contains(full.viewer.doc.text, `"dstIp": "192.0.2.11"`)
	})
}

func TestComparisonDecodesRetainedProtobufWithinPreviewBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.proto")
	if err := os.WriteFile(path, []byte(`syntax = "proto3"; message Event { string id = 1; }`), 0600); err != nil {
		t.Fatal(err)
	}
	store := newPayloadStore(t.TempDir(), payloadQuota)
	t.Cleanup(store.close)
	u, _, _ := startClusterUI(t, nil, "-b", "127.0.0.1:1")
	value := func(size int) []byte {
		return protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), strings.Repeat("x", size)+"-tail")
	}
	records := []*storedRecord{
		retainedRecord(t, store, value(64<<10)),
		retainedRecord(t, store, []byte{0xff}),
		retainedRecord(t, store, value(maxPreviewInput)),
	}
	var pane *payloadPane
	u.post(func() {
		u.updateProfile("events", profile{Mode: "proto-pretty", Protobuf: &protoProfile{
			Path: path, Message: "Event", Framing: "raw",
		}}, "")
		pane = u.payloadDialog(false, records, "proto-pretty")
	})
	waitKeyboardState(t, u, "comparison did not load", func() bool { return !pane.rendering })
	u.post(func() {
		if !strings.Contains(pane.viewer.doc.text, `"id": "xxx`) || !strings.Contains(pane.viewer.doc.text, `-tail"`) {
			t.Error("comparison showed a serialized prefix instead of the decoded retained value")
		}
		if !pane.pair.result.incomplete || !strings.Contains(pane.pair.right.doc.text, "wire-format") {
			t.Error("the malformed column did not identify its decoding error")
		}
		pane.movePair(1)
	})
	waitKeyboardState(t, u, "next pair did not load", func() bool { return !pane.rendering })
	u.post(func() {
		if !pane.pair.result.incomplete || !strings.Contains(pane.pair.right.doc.text, "Fullscreen") {
			t.Error("oversized Protobuf should offer Fullscreen instead of decoding or showing binary data")
		}
		pane = u.payloadDialog(false, records[:1], "proto-pretty")
	})
	waitKeyboardState(t, u, "single checked record showed the binary prefix", func() bool {
		return !pane.rendering && strings.Contains(pane.viewer.doc.text, `-tail"`)
	})
}
