package katui

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/orn1983/katui/internal/webui"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
)

func TestBrowserPayloadSessionLifetime(t *testing.T) {
	value := bytes.Repeat([]byte("x"), 65537)
	size := int64(len(value))
	store := newPayloadStore(t.TempDir(), 2*size)
	defer store.close()
	first, second := store.session(), store.session()
	a := retainedRecord(t, first, value)
	b := retainedRecord(t, second, value)
	if !a.fullAvailable() || !b.fullAvailable() || retainedRecord(t, store, value).fullAvailable() {
		t.Fatal("native and web readers did not share the same quota")
	}
	first.close()
	if store.used.Load() != size || !retainedRecord(t, store, value).fullAvailable() {
		t.Fatal("closing one native session did not return just its quota")
	}
	if _, err := first.save(value); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("reader could spill after session close: %v", err)
	}
	file, err := b.openFull()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	store.close()
	if store.used.Load() != size {
		t.Fatal("an open reader lost its reservation on server shutdown")
	}
	if _, err := second.save(value); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("reader could spill after server shutdown: %v", err)
	}
	file.Close()
	if store.used.Load() != 0 {
		t.Fatal("closing the last reader did not release its reservation")
	}
}

func TestBrowserTerminalHonorsDisabledPayloadStorage(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	cluster := kfake.MustCluster(kfake.SeedTopics(1, "orders"))
	defer cluster.Close()
	b := &webBroker{broker: &broker{options: options{brokers: cluster.ListenAddrs(), timeout: 2 * time.Second}}, store: newPayloadStore("", 0)}
	defer b.store.close()
	client, err := kgo.NewClient(kgo.SeedBrokers(cluster.ListenAddrs()...))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	if err := client.ProduceSync(ctx, &kgo.Record{Topic: "orders", Value: bytes.Repeat([]byte("x"), 65537)}).FirstErr(); err != nil {
		t.Fatal(err)
	}
	input := make(chan webui.TerminalInput, 2)
	started, consuming := false, false
	var status string
	err = b.RunTerminal(ctx, webui.Features{}, 140, 35, input, func(frame webui.TerminalFrame) {
		var screen strings.Builder
		for _, line := range frame.Lines {
			for _, run := range line {
				screen.WriteString(run.Text)
			}
			screen.WriteByte('\n')
		}
		text := screen.String()
		switch {
		case !started && strings.Contains(text, "orders"):
			started = true
			input <- webui.TerminalInput{Kind: "key", Key: "c"}
		case !consuming && strings.Contains(text, "1 / 1 partitions selected"):
			consuming = true
			input <- webui.TerminalInput{Kind: "key", Key: "c", Alt: true}
		case strings.Contains(text, "Captured end reached"):
			status = text
			cancel()
		}
	})
	if err != nil || !strings.Contains(status, "payload quota reached (1 preview-only)") || !strings.Contains(status, "Temp 0 B / 0 B") {
		t.Fatalf("disabled storage was not honored by the browser terminal: %v\n%s", err, status)
	}
	if _, err := b.store.save([]byte("x")); !errors.Is(err, errPayloadQuota) {
		t.Fatalf("server store should remain open: %v", err)
	}
}
