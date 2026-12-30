package katui

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/orn1983/katui/internal/webui"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

func TestWebReopensLargeValuesWithoutDiskStorage(t *testing.T) {
	b, _, producer := migrationBroker(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	web := &webBroker{broker: b}
	// Two messages with the same size and identical first 64 KiB.
	const size = 462921
	const suffix = `","tail":"A"}`
	prefix := `{"rows":"`
	value := prefix + strings.Repeat("v", size-len(prefix)-len(suffix)) + suffix
	next := strings.Replace(value, suffix, `","tail":"B"}`, 1)
	produce := func(data string) {
		t.Helper()
		if err := producer.ProduceSync(ctx, &kgo.Record{Topic: migrationTopic, Partition: 1, Value: []byte(data)}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	produce(value)
	produce(next)
	var rows []webui.Record
	read := webui.ReadOptions{Topic: migrationTopic, Partitions: []int32{1}, Start: "beginning"}
	if err := web.Read(ctx, read, nil, func(update webui.Update) bool {
		if update.State == "ERROR" {
			t.Fatalf("read failed: %s", update.Info)
		}
		rows = append(rows, update.Records...)
		return true
	}); err != nil || len(rows) != 2 {
		t.Fatalf("received %d rows: %v", len(rows), err)
	}
	for i, want := range []string{value, next} {
		row := rows[i]
		if !row.CanDownload || row.Payload == nil || !row.Value.Truncated || len(row.Value.Text) != 8192 || row.ValueBytes != size {
			t.Fatalf("row %d: missing preview or full value access", i)
		}
		reader, err := row.Payload.Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(reader)
		reader.Close()
		if err != nil || string(data) != want {
			t.Fatalf("row %d: wrong payload (%d bytes): %v", i, len(data), err)
		}
		view, err := web.Inspect(ctx, data, webui.InspectOptions{Mode: "json"})
		if err != nil || !strings.Contains(view.Text, []string{`"tail": "A"`, `"tail": "B"`}[i]) {
			t.Fatalf("row %d: missing final field: %v", i, err)
		}
	}

	// A stale record ID must never read new data, even when lengths match.
	metadata, err := b.metadata(ctx, migrationTopic)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := saveRecord(&kgo.Record{Topic: migrationTopic, Partition: 1, Offset: 0, Value: []byte(next)}, newPayloadStore("", 0))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := web.webPayload(metadata[migrationTopic].ID, changed).Open(ctx); !errors.Is(err, webui.ErrPayloadExpired) {
		t.Fatalf("accepted a different value at the same offset: %v", err)
	}
	var offsets kadm.Offsets
	offsets.AddOffset(migrationTopic, 1, 1, -1)
	res, err := b.admin.DeleteRecords(ctx, offsets)
	if err := errors.Join(err, res.Error()); err != nil {
		t.Fatal(err)
	}
	if _, err := rows[0].Payload.Open(ctx); !errors.Is(err, webui.ErrPayloadExpired) {
		t.Fatalf("expected expired offset, got %v", err)
	}
	if _, err := b.admin.DeleteTopic(ctx, migrationTopic); err != nil {
		t.Fatal(err)
	}
	if _, err := b.admin.CreateTopic(ctx, 2, 1, nil, migrationTopic); err != nil {
		t.Fatal(err)
	}
	producer.PurgeTopicsFromClient(migrationTopic)
	produce(value)
	produce(next)
	if _, err := rows[1].Payload.Open(ctx); !errors.Is(err, webui.ErrPayloadExpired) {
		t.Fatalf("expected replaced topic to invalidate even identical bytes: %v", err)
	}
}

func TestWebFormattedJSONExpansion(t *testing.T) {
	// The formatted form can easily exceed 1 MiB on a sub-MiB document.
	data := append([]byte(`{"data":[`), bytes.Repeat([]byte("0,"), 200000)...)
	data = append(data, `"end"]}`...)
	for _, mode := range []string{"auto", "json"} {
		view, err := new(webBroker).Inspect(t.Context(), data, webui.InspectOptions{Mode: mode})
		if err != nil || len(view.Text) < 1<<20 || !strings.Contains(view.Text, `"end"`) {
			t.Fatalf("mode %s: %d formatted bytes, error %v", mode, len(view.Text), err)
		}
	}
}
