package katui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"github.com/twmb/franz-go/pkg/kversion"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"
)

const automaticPartition int32 = -1

type produceHeader struct{ key, value string }

type produceDraft struct {
	topic, key, value string
	partition         int32
	headers           []produceHeader
	protobuf          *dynamicpb.Message
}

type produceTarget struct {
	cluster    string
	topicID    kadm.TopicID
	partitions int
}

type producePlan struct {
	draft  produceDraft
	target produceTarget
	value  []byte
}

func (b *broker) producer(plan producePlan) (*kgo.Client, error) {
	opts, err := b.kafkaOptions(b.config)
	if err != nil {
		return nil, err
	}
	minimum := new(kversion.Versions)
	// Metadata v10 carries topic IDs and supports disabling topic creation.
	minimum.SetMaxKeyVersion(int16(kmsg.Metadata), 10)
	batchBytes := int64(len(plan.draft.key)) + int64(len(plan.value)) + 1024 // Record and batch headers.
	for _, h := range plan.draft.headers {
		batchBytes += int64(len(h.key)) + int64(len(h.value)) + 10 // Header length varints.
	}
	if batchBytes > 1<<30 {
		return nil, errors.New("record exceeds the Kafka client batch size limit")
	}
	timeout := min(b.timeout, time.Duration(math.MaxInt32)*time.Millisecond)
	partitioner := kgo.StickyKeyPartitioner(nil)
	if plan.draft.partition != automaticPartition {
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
	for _, h := range d.headers {
		if h.key == "" || !utf8.ValidString(h.key) || !utf8.ValidString(h.value) {
			return errors.New("headers require a nonempty UTF-8 key and a UTF-8 value")
		}
	}
	return nil
}

func (d produceDraft) matches(other produceDraft) bool {
	return d.topic == other.topic && d.partition == other.partition && d.key == other.key &&
		d.value == other.value && d.protobuf == other.protobuf && slices.Equal(d.headers, other.headers)
}

func buildProducePlan(d produceDraft) (producePlan, error) {
	if err := d.validate(); err != nil {
		return producePlan{}, err
	}
	if d.protobuf == nil {
		return producePlan{draft: d, value: []byte(d.value)}, nil
	}
	value, err := proto.Marshal(d.protobuf)
	if err != nil {
		return producePlan{}, err
	}
	if value == nil {
		value = []byte{}
	}
	return producePlan{draft: d, value: value}, nil
}

func (p producePlan) record() *kgo.Record {
	d := p.draft
	r := &kgo.Record{Topic: d.topic, Partition: max(0, d.partition), Value: p.value}
	if d.key != "" {
		r.Key = []byte(d.key)
	}
	for _, h := range d.headers {
		r.Headers = append(r.Headers, kgo.RecordHeader{Key: h.key, Value: []byte(h.value)})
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
	plan, err := buildProducePlan(d)
	if err != nil {
		return producePlan{}, err
	}
	client, err := b.producer(plan)
	if err != nil {
		return producePlan{}, err
	}
	defer client.Close()
	plan.target, err = produceDestination(ctx, client, d)
	return plan, err
}

// The boolean means a send was attempted. A transport failure after that
// point can leave the record committed even when no acknowledgment arrived.
func (b *broker) sendProduce(ctx context.Context, plan producePlan) (*kgo.Record, bool, error) {
	if b.disableProduce {
		return nil, false, errors.New("Producing is disabled. Start katui-web with --enable-produce.")
	}
	if b.requireProduceReview && plan.target == (produceTarget{}) {
		return nil, false, errors.New("Review the record before sending.")
	}
	client, err := b.producer(plan)
	if err != nil {
		return nil, false, err
	}
	defer client.Close()
	target, err := produceDestination(ctx, client, plan.draft)
	if err != nil {
		return nil, false, err
	}
	if plan.target != (produceTarget{}) {
		if target.cluster != plan.target.cluster {
			return nil, false, errors.New("cluster identity changed")
		}
		if target.topicID != plan.target.topicID || target.partitions != plan.target.partitions {
			return nil, false, errors.New("topic identity or partition count changed")
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	record := plan.record()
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
	if len(p.draft.headers) == 0 {
		out.WriteString("Headers    (none)\n")
	} else {
		out.WriteString("Headers\n")
		for _, h := range p.draft.headers {
			fmt.Fprintf(&out, "  %q = %q\n", h.key, h.value)
		}
	}
	size := binarySize(ptr(int64(len(p.value))))
	if message := p.draft.protobuf; message != nil {
		fmt.Fprintf(&out, "\nProtobuf value · %s · %s on wire\n", message.Descriptor().FullName(), size)
		if len(p.value) == 0 {
			out.WriteString("(empty message)")
		} else {
			out.WriteString(prototext.Format(message))
		}
		return out.String()
	}
	fmt.Fprintf(&out, "\nText value (%s)\n", size)
	out.WriteString(p.draft.value)
	return out.String()
}

func produceOutcome(record *kgo.Record, attempted bool, err error) string {
	if err == nil {
		return fmt.Sprintf("Sent to %s [%d] at offset %s.", record.Topic, record.Partition, integer(record.Offset))
	}
	if !attempted {
		return "Message not sent. " + err.Error()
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
