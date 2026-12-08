package katui

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

func TestProduceReviewRejectsInvalidAndChangedDestinations(t *testing.T) {
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(2, "events"), kfake.AllowAutoTopicCreation())
	t.Cleanup(cluster.Close)
	b := &broker{options: options{brokers: cluster.ListenAddrs(), timeout: 2 * time.Second}}
	if err := b.open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var writes atomic.Int32
	cluster.ControlKey(int16(kmsg.Produce), func(kmsg.Request) (kmsg.Response, error, bool) {
		writes.Add(1)
		return nil, nil, false
	})
	if _, err := b.prepareProduce(ctx, produceDraft{topic: "events", partition: 2, value: "test"}); err == nil {
		t.Fatal("review accepted a missing partition")
	}
	if _, err := b.prepareProduce(ctx, produceDraft{topic: "missing", partition: automaticPartition}); err == nil {
		t.Fatal("review accepted a missing topic")
	}
	topics, err := b.admin.ListTopics(ctx)
	if _, exists := topics["missing"]; err != nil || exists {
		t.Fatalf("looking up a missing topic created it, or list failed: %v, %v", topics, err)
	}
	plan, err := b.prepareProduce(ctx, produceDraft{topic: "events", partition: 1, value: "test"})
	if err != nil {
		t.Fatal(err)
	}
	otherCluster := plan
	otherCluster.target.cluster = "wrong-cluster"
	if _, attempted, err := b.sendProduce(ctx, otherCluster); attempted || err == nil || !strings.Contains(err.Error(), "cluster identity changed") {
		t.Fatalf("changed cluster: attempted=%v error=%v", attempted, err)
	}
	if _, err := b.admin.DeleteTopic(ctx, "events"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.admin.CreateTopic(ctx, 2, 1, nil, "events"); err != nil {
		t.Fatal(err)
	}
	if _, attempted, err := b.sendProduce(ctx, plan); attempted || err == nil || !strings.Contains(err.Error(), "topic identity") {
		t.Fatalf("recreated topic: attempted=%v error=%v", attempted, err)
	}
	if writes.Load() != 0 {
		t.Fatalf("review or invalid confirmation sent %d produce requests", writes.Load())
	}
}

func TestProduceReportsUnconfirmedDeliveryWithoutRetry(t *testing.T) {
	for _, loseReply := range []bool{false, true} {
		name := "retryable response"
		if loseReply {
			name = "lost acknowledgment"
		}
		t.Run(name, func(t *testing.T) {
			b, cluster, _ := migrationBroker(t)
			plan, err := b.prepareProduce(t.Context(), produceDraft{topic: migrationTopic, partition: 0, value: "test"})
			if err != nil {
				t.Fatal(err)
			}
			var writes atomic.Int32
			cluster.ControlKey(int16(kmsg.Produce), func(req kmsg.Request) (kmsg.Response, error, bool) {
				cluster.KeepControl()
				writes.Add(1)
				if loseReply {
					return nil, nil, true
				}
				request := req.(*kmsg.ProduceRequest)
				topic := request.Topics[0]
				resp := req.ResponseKind().(*kmsg.ProduceResponse)
				resp.Topics = []kmsg.ProduceResponseTopic{{
					Topic: topic.Topic, TopicID: topic.TopicID,
					Partitions: []kmsg.ProduceResponseTopicPartition{{
						Partition: topic.Partitions[0].Partition, ErrorCode: kerr.RequestTimedOut.Code,
					}},
				}}
				return resp, nil, true
			})
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			record, attempted, err := b.sendProduce(ctx, plan)
			if !attempted || err == nil || writes.Load() != 1 {
				t.Fatalf("attempted=%v, writes=%d, err=%v", attempted, writes.Load(), err)
			}
			if outcome := produceOutcome(record, attempted, err); !strings.HasPrefix(outcome, "Delivery unconfirmed.") {
				t.Fatalf("uncertain delivery shown as %q", outcome)
			}
		})
	}
}

func TestProduceAutomaticRoutingAndEmptyValue(t *testing.T) {
	b, cluster, _ := migrationBroker(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	draft := produceDraft{topic: migrationTopic, partition: automaticPartition, key: "shipment-42"}
	var partition int32
	for offset := range 2 {
		plan, err := b.prepareProduce(ctx, draft)
		if err != nil {
			t.Fatal(err)
		}
		record, attempted, err := b.sendProduce(ctx, plan)
		if err != nil || !attempted {
			t.Fatalf("send attempted=%v, err=%v", attempted, err)
		}
		if offset == 0 {
			partition = record.Partition
		}
		if record.Partition != partition || record.Offset != int64(offset) {
			t.Fatalf("automatic key routing returned %+v", record)
		}
	}
	consumer, err := kgo.NewClient(kgo.SeedBrokers(cluster.ListenAddrs()...),
		kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{migrationTopic: {partition: kgo.NewOffset().AtStart()}}))
	if err != nil {
		t.Fatal(err)
	}
	defer consumer.Close()
	fetch := consumer.PollRecords(ctx, 1)
	if err := fetch.Err(); err != nil {
		t.Fatal(err)
	}
	records := fetch.Records()
	if len(records) != 1 || records[0].Value == nil || len(records[0].Value) != 0 || string(records[0].Key) != draft.key {
		t.Fatalf("expected one keyed empty record, received %+v", records)
	}
}
