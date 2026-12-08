package katui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

func TestProduceReviewedRecordWithHeadersReturnsToPartitions(t *testing.T) {
	_, cluster, _ := migrationBroker(t)
	u, screen, _ := startClusterUI(t, nil, "-b", cluster.ListenAddrs()[0], "-t", migrationTopic, "-p", "1")
	var writes atomic.Int32
	cluster.ControlKey(int16(kmsg.Produce), func(kmsg.Request) (kmsg.Response, error, bool) {
		writes.Add(1)
		return nil, nil, false
	})
	key := func(k tcell.Key, r rune, mod tcell.ModMask) { clusterKey(t, screen, k, r, mod) }
	key(tcell.KeyRune, 'p', 0)
	waitKeyboardState(t, u, "p did not open the composer with Value focused", func() bool {
		value, ok := u.app.GetFocus().(*tview.TextArea)
		return ok && strings.HasPrefix(value.GetLabel(), "Value")
	})
	key(tcell.KeyRune, 'p', tcell.ModAlt)
	waitKeyboardState(t, u, "selected partition was not carried into Produce", func() bool {
		part, ok := u.app.GetFocus().(*tview.InputField)
		return ok && strings.HasPrefix(part.GetLabel(), "Partition") && part.GetText() == "1"
	})
	key(tcell.KeyRune, 'k', tcell.ModAlt)
	waitKeyboardState(t, u, "Alt+K did not focus the record key", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		return ok && strings.HasPrefix(field.GetLabel(), "Key")
	})
	u.post(func() { u.app.GetFocus().(*tview.InputField).SetText("batch 7") })
	key(tcell.KeyRune, 'v', tcell.ModAlt)
	key(tcell.KeyRune, 'a', 0)
	key(tcell.KeyEnter, 0, 0)
	key(tcell.KeyRune, 'é', 0)
	const value = "a\né"
	waitKeyboardState(t, u, "producer editor did not keep the newline and UTF-8", func() bool {
		field, ok := u.app.GetFocus().(*tview.TextArea)
		return ok && field.GetText() == value
	})
	key(tcell.KeyRune, 'h', tcell.ModAlt)
	addHeader := func(h produceHeader) {
		t.Helper()
		key(tcell.KeyRune, 'n', 0)
		waitKeyboardState(t, u, "new header did not focus its key", func() bool {
			field, ok := u.app.GetFocus().(*tview.InputField)
			if !ok || !strings.HasPrefix(field.GetLabel(), "Header key") {
				return false
			}
			field.SetText(h.key)
			return true
		})
		key(tcell.KeyRune, 'v', tcell.ModAlt)
		waitKeyboardState(t, u, "new header did not focus its value", func() bool {
			field, ok := u.app.GetFocus().(*tview.InputField)
			if !ok || !strings.HasPrefix(field.GetLabel(), "Header value") {
				return false
			}
			field.SetText(h.value)
			return true
		})
		key(tcell.KeyRune, 's', tcell.ModAlt)
		waitKeyboardState(t, u, "saved header did not return to the headers list", func() bool {
			_, ok := u.app.GetFocus().(*tview.Table)
			return ok && u.modalDepth == 2
		})
	}
	addHeader(produceHeader{"tag", "first"})
	addHeader(produceHeader{"tag", ""})
	key(tcell.KeyEscape, 0, 0)
	review := func() {
		t.Helper()
		key(tcell.KeyRune, 'r', tcell.ModAlt)
		waitKeyboardState(t, u, "producer review did not open", func() bool {
			preview, ok := u.app.GetFocus().(*tview.TextView)
			return ok && u.modalDepth == 2 && strings.Contains(preview.GetText(false), "\"tag\" = \"first\"\n  \"tag\" = \"\"")
		})
	}
	review()
	key(tcell.KeyEscape, 0, 0)
	waitKeyboardState(t, u, "cancelling review discarded the draft", func() bool {
		field, ok := u.app.GetFocus().(*tview.TextArea)
		return ok && u.modalDepth == 1 && field.GetText() == value
	})
	if writes.Load() != 0 {
		t.Fatal("review or cancellation sent a record")
	}
	review()
	key(tcell.KeyRune, 'a', tcell.ModAlt)
	key(tcell.KeyRune, 'a', tcell.ModAlt)
	waitKeyboardState(t, u, "Kafka acknowledgment did not show the partition and offset", func() bool {
		return strings.Contains(u.message, "Sent to "+migrationTopic+" [1] at offset 0.")
	})
	waitKeyboardState(t, u, "successful production did not return to the partition list", func() bool {
		return u.modalDepth == 0 && u.current().kind == "topic" && u.table.HasFocus()
	})
	if writes.Load() != 1 {
		t.Fatalf("one confirmation sent %d records", writes.Load())
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	consumer, err := kgo.NewClient(kgo.SeedBrokers(cluster.ListenAddrs()...),
		kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{migrationTopic: {1: kgo.NewOffset().AtStart()}}))
	if err != nil {
		t.Fatal(err)
	}
	defer consumer.Close()
	fetch := consumer.PollRecords(ctx, 1)
	if err := fetch.Err(); err != nil {
		t.Fatal(err)
	}
	records := fetch.Records()
	if len(records) != 1 || string(records[0].Key) != "batch 7" || string(records[0].Value) != value {
		t.Fatalf("did not read the exact reviewed record: %+v", records)
	}
	headers := records[0].Headers
	if len(headers) != 2 || headers[0].Key != "tag" || string(headers[0].Value) != "first" ||
		headers[1].Key != "tag" || headers[1].Value == nil || len(headers[1].Value) != 0 {
		t.Fatalf("expected ordered, repeated headers with an empty value, received %+v", headers)
	}
}

func TestProduceProtobufDirectlyFromBrowsedSchema(t *testing.T) {
	_, cluster, _ := migrationBroker(t)
	u, screen, _ := startClusterUI(t, nil, "-b", cluster.ListenAddrs()[0], "-t", migrationTopic, "-p", "1")
	var writes atomic.Int32
	cluster.ControlKey(int16(kmsg.Produce), func(kmsg.Request) (kmsg.Response, error, bool) {
		writes.Add(1)
		return nil, nil, false
	})
	path := filepath.Join(t.TempDir(), "events.proto")
	source := `syntax = "proto3";
package demo;
message Audit {}
message Shipment {
	message Address { string city = 1; }
	string id = 1;
	Address from = 2;
	repeated int32 counts = 3;
}`
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	key := func(k tcell.Key, r rune, mod tcell.ModMask) { clusterKey(t, screen, k, r, mod) }
	alt := func(r rune) { key(tcell.KeyRune, r, tcell.ModAlt) }
	visible := func(fragment string) bool {
		cells, width, _ := screen.GetContents()
		var text strings.Builder
		for i, cell := range cells {
			if i%width == 0 {
				text.WriteByte('\n')
			}
			text.WriteString(string(cell.Runes))
		}
		return strings.Contains(text.String(), fragment)
	}
	key(tcell.KeyRune, 'p', 0)
	alt('u')
	waitKeyboardState(t, u, "schema editor did not focus the path", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		if !ok || !strings.HasPrefix(field.GetLabel(), "Schema path") {
			return false
		}
		field.SetText(path)
		return true
	})
	alt('b')
	waitKeyboardState(t, u, "schema browser did not select events.proto", func() bool {
		table, ok := u.app.GetFocus().(*tview.Table)
		if !ok || u.modalDepth != 3 {
			return false
		}
		row, _ := table.GetSelection()
		return row > 0 && strings.TrimSpace(table.GetCell(row, 0).Text) == "events.proto"
	})
	key(tcell.KeyEnter, 0, 0)
	// The schema file exposes several messages. Select Shipment by name.
	waitKeyboardState(t, u, "schema did not load", func() bool {
		return u.modalDepth == 2 && visible("Schema ready")
	})
	alt('m')
	key(tcell.KeyEnter, 0, 0)
	key(tcell.KeyDown, 0, 0)
	key(tcell.KeyEnter, 0, 0)
	alt('a')
	waitKeyboardState(t, u, "schema selection did not return to the editor", func() bool {
		field, ok := u.app.GetFocus().(*tview.TextArea)
		if !ok || u.modalDepth != 1 {
			return false
		}
		field.SetText(`{"typo":42}`, true)
		return true
	})
	alt('i')
	waitKeyboardState(t, u, "the field reference did not show selected Protobuf fields", func() bool {
		view, ok := u.app.GetFocus().(*tview.TextView)
		return ok && strings.Contains(view.GetText(false), "demo.Shipment.Address")
	})
	key(tcell.KeyEscape, 0, 0)
	alt('a')
	waitKeyboardState(t, u, "invalid Protobuf JSON did not show a validation error", func() bool {
		return u.modalDepth == 1 && visible("unknown field")
	})
	if writes.Load() != 0 {
		t.Fatal("invalid Protobuf JSON sent a record")
	}
	waitKeyboardState(t, u, "invalid Protobuf JSON discarded the editor", func() bool {
		field, ok := u.app.GetFocus().(*tview.TextArea)
		if !ok {
			return false
		}
		field.SetText(`{"id":"abc","from":{"city":"Reykjavík"},"counts":[2,4]}`, true)
		return true
	})
	alt('a')
	alt('a')
	waitKeyboardState(t, u, "direct Protobuf send did not return to the partition list", func() bool {
		return u.modalDepth == 0 && u.current().kind == "topic" &&
			strings.Contains(u.message, "Sent to "+migrationTopic+" [1] at offset 0.")
	})
	if writes.Load() != 1 {
		t.Fatalf("direct send produced %d requests", writes.Load())
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	consumer, err := kgo.NewClient(kgo.SeedBrokers(cluster.ListenAddrs()...),
		kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{migrationTopic: {1: kgo.NewOffset().AtStart()}}))
	if err != nil {
		t.Fatal(err)
	}
	defer consumer.Close()
	fetch := consumer.PollRecords(ctx, 1)
	if err := fetch.Err(); err != nil {
		t.Fatal(err)
	}
	cfg := protoProfile{Path: path, Framing: "raw", Message: "demo.Shipment"}
	schema, err := loadSchema(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	result, _, err := schema.decode(&cfg, fetch.Records()[0].Value)
	if err != nil || !strings.Contains(string(result), "Reykjavík") || !strings.Contains(string(result), "\"counts\"") {
		t.Fatalf("Kafka record did not decode as the nested Shipment: %s (%v)", result, err)
	}
	empty, err := schema.encode("demo.Audit", "{}")
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty Protobuf message must send a non-null empty value: %v (%v)", empty, err)
	}
}
