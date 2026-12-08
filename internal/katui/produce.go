package katui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"github.com/twmb/franz-go/pkg/kversion"
)

const automaticPartition int32 = -1

type produceDraft struct {
	topic, key, value string
	partition         int32
}

type produceTarget struct {
	cluster    string
	topicID    kadm.TopicID
	partitions int
}

type producePlan struct {
	draft  produceDraft
	target produceTarget
}

func (b *broker) producer(d produceDraft) (*kgo.Client, error) {
	opts, err := b.kafkaOptions(b.config)
	if err != nil {
		return nil, err
	}
	minimum := new(kversion.Versions)
	// Metadata v10 carries topic IDs and supports disabling topic creation.
	minimum.SetMaxKeyVersion(int16(kmsg.Metadata), 10)
	batchBytes := int64(len(d.key)) + int64(len(d.value)) + 1024 // Record and batch headers.
	if batchBytes > 1<<30 {
		return nil, errors.New("record exceeds the Kafka client batch size limit")
	}
	timeout := min(b.timeout, time.Duration(math.MaxInt32)*time.Millisecond)
	partitioner := kgo.StickyKeyPartitioner(nil)
	if d.partition != automaticPartition {
		partitioner = kgo.ManualPartitioner()
	}
	return kgo.NewClient(append(opts, kgo.MinVersions(minimum),
		kgo.RequiredAcks(kgo.AllISRAcks()), kgo.DisableIdempotentWrite(),
		kgo.RecordRetries(0), kgo.UnknownTopicRetries(0),
		kgo.ProduceRequestTimeout(timeout), kgo.ProducerBatchMaxBytes(int32(batchBytes)),
		kgo.RecordPartitioner(partitioner),
	)...)
}

func (d produceDraft) validate() error {
	switch {
	case !topicName.MatchString(d.topic) || d.topic == "." || d.topic == "..":
		return errors.New("choose an existing Kafka topic")
	case d.partition < automaticPartition:
		return errors.New("enter a nonnegative partition or leave it blank for automatic routing")
	case !utf8.ValidString(d.key) || !utf8.ValidString(d.value):
		return errors.New("the key and value must be valid UTF-8 text")
	}
	return nil
}

func (d produceDraft) record() *kgo.Record {
	r := &kgo.Record{Topic: d.topic, Partition: max(0, d.partition), Value: []byte(d.value)}
	if d.key != "" {
		r.Key = []byte(d.key)
	}
	return r
}

func produceDestination(ctx context.Context, client *kgo.Client, d produceDraft) (produceTarget, error) {
	md, topic, err := describeTopic(ctx, client, d.topic)
	if err != nil {
		return produceTarget{}, err
	}
	if md.ClusterID == nil || *md.ClusterID == "" || topic.TopicID == ([16]byte{}) || len(topic.Partitions) == 0 {
		return produceTarget{}, errors.New("Kafka did not provide a cluster ID, topic ID, and partition list")
	}
	target := produceTarget{cluster: *md.ClusterID, topicID: topic.TopicID, partitions: len(topic.Partitions)}
	for _, p := range topic.Partitions {
		if d.partition != automaticPartition && p.Partition != d.partition {
			continue
		}
		if p.ErrorCode == 0 && p.Leader >= 0 {
			return target, nil
		}
	}
	if d.partition != automaticPartition {
		return produceTarget{}, fmt.Errorf("partition %d does not exist or has no available leader", d.partition)
	}
	return produceTarget{}, errors.New("no partition has an available leader")
}

func (b *broker) prepareProduce(ctx context.Context, d produceDraft) (producePlan, error) {
	if err := d.validate(); err != nil {
		return producePlan{}, err
	}
	client, err := b.producer(d)
	if err != nil {
		return producePlan{}, err
	}
	defer client.Close()
	target, err := produceDestination(ctx, client, d)
	return producePlan{draft: d, target: target}, err
}

// The boolean means a send was attempted. A transport failure after that
// point can leave the record committed even when no acknowledgment arrived.
func (b *broker) sendProduce(ctx context.Context, plan producePlan) (*kgo.Record, bool, error) {
	client, err := b.producer(plan.draft)
	if err != nil {
		return nil, false, err
	}
	defer client.Close()
	target, err := produceDestination(ctx, client, plan.draft)
	if err != nil {
		return nil, false, err
	}
	if target.cluster != plan.target.cluster {
		return nil, false, errors.New("cluster identity changed")
	}
	if target.topicID != plan.target.topicID || target.partitions != plan.target.partitions {
		return nil, false, errors.New("topic identity or partition count changed")
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	record := plan.draft.record()
	return record, true, client.ProduceSync(ctx, record).FirstErr()
}

func (p producePlan) preview(cluster string) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Cluster    %s (%s)\nTopic      %s (%s)\n", cluster, p.target.cluster, p.draft.topic, p.target.topicID)
	if p.draft.partition == automaticPartition {
		out.WriteString("Partition  Automatic\n")
	} else {
		fmt.Fprintf(&out, "Partition  %d\n", p.draft.partition)
	}
	if p.draft.key == "" {
		out.WriteString("Key        (none)\n")
	} else {
		fmt.Fprintf(&out, "Key        %q\n", p.draft.key)
	}
	fmt.Fprintf(&out, "\nValue (%s)\n", binarySize(ptr(int64(len(p.draft.value)))))
	out.WriteString(p.draft.value)
	return out.String()
}

func produceOutcome(record *kgo.Record, attempted bool, err error) string {
	if err == nil {
		return fmt.Sprintf("Sent to %s [%d] at offset %s.", record.Topic, record.Partition, integer(record.Offset))
	}
	if !attempted {
		return "Message not sent. " + err.Error() + " · Review again."
	}
	// The broker recognizes these as rejections before appending the batch.
	switch {
	case errors.Is(err, kerr.MessageTooLarge), errors.Is(err, kerr.TopicAuthorizationFailed),
		errors.Is(err, kerr.InvalidRecord):
		return "Message rejected. " + err.Error()
	default:
		return "Delivery unconfirmed. Check the destination before sending again. " + err.Error()
	}
}
