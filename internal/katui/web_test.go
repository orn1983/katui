package katui

import (
	"context"
	"testing"
	"time"

	"github.com/orn1983/katui/internal/webui"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
)

func TestWebBrokerReusesLiveKafkaReader(t *testing.T) {
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "orders"))
	defer cluster.Close()
	b := &broker{options: options{brokers: cluster.ListenAddrs(), timeout: 2 * time.Second}}
	if err := b.open(); err != nil {
		t.Fatal(err)
	}
	defer b.close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	web := &webBroker{broker: b}
	sample := web.Monitor(ctx, nil, nil)
	if sample.TopicsError != nil || len(sample.Topics) != 1 || sample.Topics[0].Name != "orders" || len(sample.Topics[0].Partitions) != 1 {
		t.Fatalf("topics = %+v; error = %v", sample.Topics, sample.TopicsError)
	}
	producer, err := kgo.NewClient(kgo.SeedBrokers(cluster.ListenAddrs()...))
	if err != nil {
		t.Fatal(err)
	}
	defer producer.Close()
	updates := make(chan webui.Update)
	finished := make(chan error, 1)
	go func() {
		finished <- web.Read(ctx, webui.ReadOptions{Topic: "orders", Partitions: []int32{0}, Start: "recent", Recent: 20, Follow: true}, nil, func(update webui.Update) bool {
			select {
			case updates <- update:
				return true
			case <-ctx.Done():
				return false
			}
		})
	}()
	next := func() webui.Update {
		t.Helper()
		select {
		case update := <-updates:
			if update.State == "ERROR" {
				t.Fatal("Kafka read failed")
			}
			return update
		case err := <-finished:
			t.Fatalf("reader ended before a record arrived: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return webui.Update{}
	}
	for next().State != "READING" {
	}
	if err := producer.ProduceSync(ctx, &kgo.Record{Topic: "orders", Key: []byte("key"), Value: []byte(`{"id":9007199254740993}`)}).FirstErr(); err != nil {
		t.Fatal(err)
	}
	for {
		u := next()
		if len(u.Records) == 0 {
			continue
		}
		r := u.Records[0]
		if r.Offset != "0" || r.Key.Text != "key" || r.Value.Encoding != "json" ||
			r.Value.Text != "{\n  \"id\": 9007199254740993\n}" {
			t.Fatalf("unexpected record: %+v", r)
		}
		break
	}
	cancel()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Kafka reader did not terminate")
	}
}

func TestWebMonitorReportsGroupLagAndTopicOffsets(t *testing.T) {
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "orders"))
	defer cluster.Close()
	b := &broker{options: options{brokers: cluster.ListenAddrs(), timeout: 5 * time.Second}}
	if err := b.open(); err != nil {
		t.Fatal(err)
	}
	defer b.close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	record := &kgo.Record{Topic: "orders", Value: []byte("order")}
	if err := b.client.ProduceSync(ctx, record).FirstErr(); err != nil {
		t.Fatal(err)
	}
	var commits kadm.Offsets
	commits.AddOffset("orders", 0, 0, -1)
	seedTestGroup(t, ctx, b.admin, "fulfillment", commits)
	web := &webBroker{broker: b}
	first := web.Monitor(ctx, []string{"orders"}, []string{"fulfillment"})
	if first.GroupsError != nil || len(first.Groups) != 1 || len(first.GroupDetails["fulfillment"].Partitions) != 1 {
		t.Fatalf("groups = %+v; error = %v; details = %+v", first.Groups, first.GroupsError, first.GroupDetails)
	}
	partition := first.GroupDetails["fulfillment"].Partitions[0]
	if partition.Commit != "0" || partition.End != "1" || partition.Lag != "1" {
		t.Fatalf("unexpected group partition: %+v", partition)
	}
	if rows := first.TopicDetails["orders"].Partitions; len(rows) != 1 || rows[0].Low != "0" || rows[0].End != "1" {
		t.Fatalf("unexpected topic partitions: %+v", rows)
	}
	second := web.Monitor(ctx, []string{"orders"}, []string{"fulfillment"})
	if rows := second.GroupDetails["fulfillment"].Partitions; len(rows) != 1 || rows[0].Rate == nil || *rows[0].Rate != 0 {
		t.Fatalf("a known zero should appear after two samples: %+v", rows)
	}
}

func TestWebPreviewsAreBoundedAndLosslessForSmallJSON(t *testing.T) {
	if got := webPreview([]byte("abcá"), 4, false); got.Text != "abc" || !got.Truncated || got.Encoding != "text" {
		t.Errorf("UTF-8 preview: %+v", got)
	}
	if got := webPreview([]byte{0xff, 0x00, 0x42}, 2, false); got.Text != "/wA=" || !got.Truncated || got.Encoding != "base64" {
		t.Errorf("binary preview: %+v", got)
	}
}
