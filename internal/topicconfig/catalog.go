// Package topicconfig provides setting hints and lossless conversions for both clients.
package topicconfig

import (
	"slices"
	"strings"
)

type Hint struct {
	Name     string   `json:"name"`
	Help     string   `json:"help"`
	Examples []string `json:"examples"`
}

// Settings gives examples for new topics. Kafka determines defaults and validity.
// For existing topics, offer only editable keys returned by DescribeConfigs.
// https://kafka.apache.org/41/configuration/topic-configs/
var Settings = []Hint{
	{"cleanup.policy", "Delete old segments, compact by key, or do both.", []string{"delete", "compact", "compact,delete"}},
	{"compression.gzip.level", "Gzip compression level (1–9, -1 for the codec default).", []string{"-1", "6", "9"}},
	{"compression.lz4.level", "LZ4 compression level (1–17).", []string{"1", "9"}},
	{"compression.type", "Keep the producer's compression or choose a batch codec.", []string{"producer", "uncompressed", "gzip", "snappy", "lz4", "zstd"}},
	{"compression.zstd.level", "Zstandard compression level (-131072 to 22).", []string{"1", "3", "9"}},
	{"delete.retention.ms", "How long compaction retains delete markers (tombstones).", []string{"1d", "2d"}},
	{"file.delete.delay.ms", "Delay before removing a deleted segment from disk.", []string{"1m", "5m"}},
	{"flush.messages", "Record count that triggers a disk flush.", []string{"10000", "100000"}},
	{"flush.ms", "Time between forced disk flushes.", []string{"1s", "1m"}},
	{"follower.replication.throttled.replicas", "Follower replicas to throttle as partition:broker pairs, or * for all.", []string{"0:1,1:2", "*"}},
	{"index.interval.bytes", "Data between offset index entries.", []string{"4KiB", "8KiB"}},
	{"leader.replication.throttled.replicas", "Leader replicas to throttle as partition:broker pairs, or * for all.", []string{"0:1,1:2", "*"}},
	{"local.retention.bytes", "Local storage per partition with tiering. -2 follows retention.bytes.", []string{"-2", "10GiB"}},
	{"local.retention.ms", "Local retention with tiering. -2 follows retention.ms.", []string{"-2", "12h", "1d"}},
	{"max.compaction.lag.ms", "Maximum wait for records to become eligible for compaction.", []string{"1h", "1d"}},
	{"max.message.bytes", "Largest accepted record batch, measured after compression.", []string{"1MiB", "5MiB", "10MiB"}},
	{"message.timestamp.after.max.ms", "How far CreateTime may be ahead of the broker clock.", []string{"1m", "1h"}},
	{"message.timestamp.before.max.ms", "How far CreateTime may be behind the broker clock.", []string{"1d", "1w"}},
	{"message.timestamp.type", "Use the producer timestamp or the broker's append time.", []string{"CreateTime", "LogAppendTime"}},
	{"min.cleanable.dirty.ratio", "Fraction of dirty data that triggers compaction (0 to 1).", []string{"0.25", "0.5", "0.75"}},
	{"min.compaction.lag.ms", "Minimum time before a record can be compacted.", []string{"0", "10m", "1h"}},
	{"min.insync.replicas", "In-sync replicas required for acks=all writes. Check the replication factor.", []string{"1", "2", "3"}},
	{"preallocate", "Reserve disk space for new segments up front.", []string{"true", "false"}},
	{"remote.log.copy.disable", "Stop uploading new segments to tiered storage.", []string{"false", "true"}},
	{"remote.log.delete.on.disable", "Delete remote data when disabling tiered storage.", []string{"false", "true"}},
	{"remote.storage.enable", "Enable tiered storage when supported by the cluster.", []string{"true", "false"}},
	{"retention.bytes", "Size limit per partition under the delete policy. -1 removes the size limit.", []string{"1GiB", "10GiB", "-1"}},
	{"retention.ms", "Age limit under the delete policy. -1 removes the time limit.", []string{"1d", "1w", "1mo", "-1"}},
	{"segment.bytes", "Roll to a new log segment at this size.", []string{"128MiB", "1GiB"}},
	{"segment.index.bytes", "Maximum index size for a log segment.", []string{"10MiB", "20MiB"}},
	{"segment.jitter.ms", "Random time subtracted from segment.ms to stagger rolls.", []string{"0", "5m"}},
	{"segment.ms", "Roll to a new log segment after this interval.", []string{"1h", "1d", "1w"}},
	{"unclean.leader.election.enable", "Allow an out-of-sync leader in an emergency. This can lose records.", []string{"false", "true"}},
}

func Lookup(name string) Hint {
	i, ok := slices.BinarySearchFunc(Settings, name, func(h Hint, key string) int {
		return strings.Compare(h.Name, key)
	})
	if !ok {
		return Hint{}
	}
	return Settings[i]
}
