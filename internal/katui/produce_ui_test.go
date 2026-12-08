package katui

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

func TestProduceFromPartitionRequiresReviewAndSendsOneRecord(t *testing.T) {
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
	review := func() {
		t.Helper()
		key(tcell.KeyRune, 'r', tcell.ModAlt)
		waitKeyboardState(t, u, "producer review did not open", func() bool {
			input, ok := u.app.GetFocus().(*tview.InputField)
			return ok && u.modalDepth == 2 && strings.TrimSpace(input.GetLabel()) == "Exact topic name"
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
	u.post(func() { u.app.GetFocus().(*tview.InputField).SetText("wrong topic") })
	key(tcell.KeyRune, 'a', tcell.ModAlt)
	waitKeyboardState(t, u, "incorrect topic confirmation changed the composer", func() bool {
		input, ok := u.app.GetFocus().(*tview.InputField)
		return ok && input.GetText() == "wrong topic" && u.modalDepth == 2
	})
	if writes.Load() != 0 {
		t.Fatal("an incorrect confirmation sent a record")
	}
	u.post(func() { u.app.GetFocus().(*tview.InputField).SetText(migrationTopic) })
	key(tcell.KeyRune, 'a', tcell.ModAlt)
	key(tcell.KeyRune, 'a', tcell.ModAlt)
	waitKeyboardState(t, u, "Kafka acknowledgment did not show the partition and offset", func() bool {
		return strings.Contains(u.message, "Sent to "+migrationTopic+" [1] at offset 0.")
	})
	key(tcell.KeyEscape, 0, 0)
	waitKeyboardState(t, u, "successful production did not return to the partition", func() bool {
		return u.modalDepth == 0 && u.current().kind == "topic-detail" && u.detail.HasFocus()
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
}
