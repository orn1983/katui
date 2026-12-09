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
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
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

func TestProduceProtobufFromSchemaFields(t *testing.T) {
	_, cluster, _ := migrationBroker(t)
	u, screen, _ := startClusterUI(t, nil, "-b", cluster.ListenAddrs()[0], "-t", migrationTopic, "-p", "1")
	var writes atomic.Int32
	cluster.ControlKey(int16(kmsg.Produce), func(kmsg.Request) (kmsg.Response, error, bool) {
		writes.Add(1)
		return nil, nil, false
	})
	path := filepath.Join(t.TempDir(), "events.proto")
	source := `syntax = "proto2";
package demo;
message Audit {}
message Shipment {
	message Address { optional string city = 1; }
	required string id = 1;
	optional Address from = 2;
	repeated int32 counts = 3;
	repeated Address stops = 4;
	map<string, int32> scores = 5;
	optional string note = 6;
	optional string unused = 7;
	oneof reference {
		string tracking_id = 8;
		int32 package_id = 9;
	}
}`
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	key := func(k tcell.Key, r rune, mod tcell.ModMask) { clusterKey(t, screen, k, r, mod) }
	alt := func(r rune) { key(tcell.KeyRune, r, tcell.ModAlt) }
	enter := func() { key(tcell.KeyEnter, 0, 0) }
	back := func() { key(tcell.KeyEscape, 0, 0) }
	char := func(r rune) { key(tcell.KeyRune, r, 0) }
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
	selectField := func(name string, depth int) {
		t.Helper()
		waitKeyboardState(t, u, "field was not listed: "+name, func() bool {
			table, ok := u.app.GetFocus().(*tview.Table)
			if !ok || u.modalDepth != depth {
				return false
			}
			for row := 1; row < table.GetRowCount(); row++ {
				if strings.TrimSpace(table.GetCell(row, 0).Text) == name {
					table.Select(row, 0)
					return true
				}
			}
			return false
		})
	}
	editString := func(value string, depth int) {
		t.Helper()
		waitKeyboardState(t, u, "expected a string editor", func() bool {
			edit, ok := u.app.GetFocus().(*tview.TextArea)
			if !ok || u.modalDepth != depth {
				return false
			}
			edit.SetText(value, true)
			return true
		})
		alt('s')
	}
	editNumber := func(value string, depth int) {
		t.Helper()
		waitKeyboardState(t, u, "expected a number editor", func() bool {
			edit, ok := u.app.GetFocus().(*tview.InputField)
			if !ok || u.modalDepth != depth {
				return false
			}
			edit.SetText(value)
			return true
		})
		alt('s')
	}
	char('p')
	waitKeyboardState(t, u, "composer must start in text mode", func() bool {
		_, ok := u.app.GetFocus().(*tview.TextArea)
		return ok && u.modalDepth == 1 && !visible("Format Alt+F")
	})
	alt('u')
	waitKeyboardState(t, u, "schema editor did not focus the path", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		if !ok || !strings.HasPrefix(field.GetLabel(), "Schema path") {
			return false
		}
		field.SetText(filepath.Dir(path))
		return true
	})
	alt('b')
	selectField("../", 3)
	char('/')
	for _, r := range "events" {
		char(r)
	}
	enter()
	waitKeyboardState(t, u, "search did not select the schema", func() bool {
		table, ok := u.app.GetFocus().(*tview.Table)
		if !ok || u.modalDepth != 3 {
			return false
		}
		row, _ := table.GetSelection()
		return strings.TrimSpace(table.GetCell(row, 0).Text) == "events.proto"
	})
	enter()
	waitKeyboardState(t, u, "schema did not load", func() bool {
		return u.modalDepth == 2 && visible("Schema ready")
	})
	alt('m')
	enter()
	key(tcell.KeyDown, 0, 0)
	enter()
	alt('a')
	waitKeyboardState(t, u, "loaded type did not expose empty fields", func() bool {
		table, ok := u.app.GetFocus().(*tview.Table)
		return ok && u.modalDepth == 1 && table.GetRowCount() == 10 &&
			strings.TrimSpace(table.GetCell(1, 0).Text) == "id" && strings.TrimSpace(table.GetCell(1, 2).Text) == ""
	})
	alt('a')
	waitKeyboardState(t, u, "missing required field was not reported", func() bool { return visible("required field") })
	if writes.Load() != 0 {
		t.Fatal("an incomplete message reached Kafka")
	}

	selectField("id", 1)
	char('e')
	waitKeyboardState(t, u, "selected field did not open inline", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		return ok && u.modalDepth == 1 && field.GetText() == ""
	})
	for _, ch := range "abc" {
		char(ch)
	}
	key(tcell.KeyTab, 0, 0)
	waitKeyboardState(t, u, "tab did not save and move to the next scalar field", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		return ok && u.modalDepth == 1 && field.GetText() == "" && visible("\"abc\"")
	})
	enter() // An explicit empty optional string is present.
	selectField("from", 1)
	enter()
	selectField("city", 2)
	enter()
	editString("Reykjavík\nHarbor", 3)
	back()
	selectField("counts", 1)
	enter()
	waitKeyboardState(t, u, "list did not open", func() bool {
		table, ok := u.app.GetFocus().(*tview.Table)
		return ok && u.modalDepth == 2 && table.GetRowCount() == 1
	})
	char('n')
	editNumber("bogus", 3)
	waitKeyboardState(t, u, "invalid list item was accepted", func() bool {
		return u.modalDepth == 3 && visible("enter a valid int32 value")
	})
	editNumber("2", 3)
	selectField("1", 2)
	char('n')
	editNumber("3", 3)
	selectField("2", 2)
	var x, y int
	waitKeyboardState(t, u, "list value cell did not paint", func() bool {
		table, ok := u.app.GetFocus().(*tview.Table)
		if !ok {
			return false
		}
		var width int
		x, y, width = table.GetCell(2, 2).GetLastPosition()
		return width > 3
	})
	for _, buttons := range []tcell.ButtonMask{tcell.Button1, tcell.ButtonNone} {
		if err := screen.PostEvent(tcell.NewEventMouse(x+1, y, buttons, 0)); err != nil {
			t.Fatal(err)
		}
	}
	waitKeyboardState(t, u, "click did not edit the list value in place", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		if !ok || u.modalDepth != 2 || field.GetText() != "3" {
			return false
		}
		fieldX, fieldY, _, _ := field.GetRect()
		if fieldX != x || fieldY != y {
			return false
		}
		field.SetText("4")
		return true
	})
	enter()
	selectField("2", 2)
	char('n')
	editNumber("6", 3)
	selectField("3", 2)
	char('d')
	back()

	selectField("stops", 1)
	enter()
	char('n')
	selectField("city", 3)
	enter()
	editString("Akureyri", 4)
	back()
	back()

	selectField("scores", 1)
	enter()
	char('n')
	editString("west", 3)
	editNumber("25", 3)
	back()

	selectField("unused", 1)
	enter()
	editString("omit this", 2)
	selectField("unused", 1)
	char('d')
	waitKeyboardState(t, u, "omit did not clear the selected field", func() bool {
		table, ok := u.app.GetFocus().(*tview.Table)
		if !ok {
			return false
		}
		row, _ := table.GetSelection()
		return strings.TrimSpace(table.GetCell(row, 0).Text) == "unused" &&
			strings.TrimSpace(table.GetCell(row, 2).Text) == ""
	})
	selectField("tracking_id", 1)
	enter()
	editString("replace this", 2)
	selectField("package_id", 1)
	char('e')
	waitKeyboardState(t, u, "inline number editor did not open", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		if !ok || u.modalDepth != 1 {
			return false
		}
		field.SetText("wrong")
		return true
	})
	alt('r')
	waitKeyboardState(t, u, "review accepted an invalid inline value", func() bool {
		return u.modalDepth == 1 && visible("enter a valid int32 value")
	})
	back()
	selectField("package_id", 1)
	char('e')
	waitKeyboardState(t, u, "canceled inline edit was retained", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		if !ok || u.modalDepth != 1 || field.GetText() != "" {
			return false
		}
		field.SetText("42")
		return true
	})
	alt('r')
	waitKeyboardState(t, u, "review did not show the populated message", func() bool {
		preview, ok := u.app.GetFocus().(*tview.TextView)
		if !ok || u.modalDepth != 2 {
			return false
		}
		text := preview.GetText(false)
		return strings.Contains(text, "demo.Shipment") && strings.Contains(text, "Reykjavík") &&
			strings.Contains(text, "package_id") && !strings.Contains(text, "tracking_id")
	})
	if writes.Load() != 0 {
		t.Fatal("review sent a record")
	}
	back()
	alt('a')
	alt('a')
	waitKeyboardState(t, u, "direct send did not return to the partition list", func() bool {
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
	schema, err := loadSchema(ctx, protoProfile{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	message := dynamicpb.NewMessage(schema.messages["demo.Shipment"])
	records := fetch.Records()
	if len(records) != 1 {
		t.Fatalf("expected one record, got %d", len(records))
	}
	if err := proto.Unmarshal(records[0].Value, message); err != nil {
		t.Fatal(err)
	}
	fields := message.Descriptor().Fields()
	get := func(name protoreflect.Name) protoreflect.Value { return message.Get(fields.ByName(name)) }
	city := func(m protoreflect.Message) string { return m.Get(m.Descriptor().Fields().ByName("city")).String() }
	counts, stops := get("counts").List(), get("stops").List()
	if get("id").String() != "abc" || city(get("from").Message()) != "Reykjavík\nHarbor" ||
		counts.Len() != 2 || counts.Get(0).Int() != 2 || counts.Get(1).Int() != 4 ||
		stops.Len() != 1 || city(stops.Get(0).Message()) != "Akureyri" ||
		get("scores").Map().Get(protoreflect.ValueOfString("west").MapKey()).Int() != 25 ||
		!message.Has(fields.ByName("note")) || get("note").String() != "" || message.Has(fields.ByName("unused")) ||
		get("package_id").Int() != 42 || message.Has(fields.ByName("tracking_id")) {
		t.Fatalf("Kafka record did not preserve the populated fields: %v", message)
	}
	empty, err := buildProducePlan(produceDraft{topic: migrationTopic, protobuf: dynamicpb.NewMessage(schema.messages["demo.Audit"])})
	if err != nil || empty.value == nil || len(empty.value) != 0 {
		t.Fatalf("empty Protobuf message must send a non-null empty value: %v (%v)", empty.value, err)
	}
}
