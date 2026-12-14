package webui

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/orn1983/katui/internal/sampling"
)

func TestGroupLagRangesUseOwnershipAndExactOffsets(t *testing.T) {
	at := time.Now()
	zero, rate := 0.0, 2.5
	got := summarizeGroup(Detail{At: at, Partitions: []Partition{
		{Owner: "slow", Lag: "9007199254740993", Rate: &zero},
		{Owner: "fast", Lag: "9007199254740992", Rate: &rate},
		{Lag: "0", Rate: &zero},
		{Lag: "9223372036854775807", Rate: &rate},
	}})
	if got.ActiveMin != "9007199254740992" || got.ActiveMax != "9007199254740993" ||
		got.IdleMin != "0" || got.IdleMax != "9223372036854775807" ||
		got.Lag != "9241386435364257792" || got.Rate == nil || *got.Rate != 5 ||
		got.At != at || got.Incomplete || got.ActivePartial || got.IdlePartial {
		t.Fatalf("unexpected overview: %+v", got)
	}
}

func TestGroupLagRangesDistinguishEmptyMissingAndPartial(t *testing.T) {
	if !summarizeGroup(Detail{}).Incomplete || summarizeGroup(Detail{At: time.Now()}).Incomplete {
		t.Fatal("missing sample confused with an empty group")
	}
	// First observations have no rate, but a known lag is already meaningful.
	got := summarizeGroup(Detail{Partitions: []Partition{{Owner: "a", Lag: "0"}}})
	if got.IdleMin != "" || got.IdleMax != "" || got.IdlePartial ||
		got.ActiveMin != "0" || got.ActiveMax != "0" || got.Incomplete {
		t.Fatalf("empty bucket or measured zero misclassified: %+v", got)
	}
	got = summarizeGroup(Detail{Partitions: []Partition{{Owner: "a"}, {Lag: "8"}, {Lag: "14"}, {Error: "offset unavailable"}}})
	if got.ActiveMin != "" || got.ActiveMax != "" || !got.ActivePartial ||
		got.IdleMin != "8" || got.IdleMax != "14" || !got.IdlePartial ||
		got.Lag != "22" || !got.LagPartial || !got.Incomplete {
		t.Fatalf("missing observations must not distort bounds: %+v", got)
	}
	got = summarizeGroup(Detail{Error: "incomplete response", Partitions: []Partition{{Owner: "a", Lag: "2"}}})
	if !got.ActivePartial || !got.Incomplete || got.ActiveMin != "2" {
		t.Fatalf("failed observation was reported as complete: %+v", got)
	}
}

func TestConsumerCountsDeduplicateAcrossGroups(t *testing.T) {
	details := map[string]Detail{
		"first": {Partitions: []Partition{
			{Topic: "orders", ID: 0, Owner: "a"},
			{Topic: "other", ID: 1, Owner: "a"},
			{Topic: "orders", ID: 1, Owner: "b"},
			{Topic: "archive", Commit: "0"},
		}},
		"second":  {Partitions: []Partition{{Topic: "orders", ID: 1, Owner: "c", Commit: "10"}}},
		"empty":   {At: time.Now()},
		"removed": {Partitions: []Partition{{Topic: "orders", ID: 2, Owner: "d"}}},
		"failed":  {Error: "failed"},
		"unknown": {Partitions: []Partition{{Error: "unavailable"}}},
	}
	want := map[string]sampling.TopicConsumers{
		"orders":  {Groups: 2, Assigned: 2, Stored: true},
		"other":   {Groups: 1, Assigned: 1},
		"archive": {Stored: true},
	}
	names := []string{"first", "second", "empty"}
	wantNames := map[string][]string{"orders": {"first", "second"}, "other": {"first"}, "archive": {"first"}}
	if got, grouped, partial := summarizeConsumers(names, details); partial || !maps.Equal(got, want) ||
		!maps.EqualFunc(grouped, wantNames, slices.Equal[[]string]) {
		t.Fatalf("consumer relationships = %+v, names=%v, partial=%t", got, grouped, partial)
	}
	for _, problem := range []string{"missing", "failed", "unknown"} {
		if got, grouped, partial := summarizeConsumers(append(names, problem), details); !partial || !maps.Equal(got, want) ||
			!maps.EqualFunc(grouped, wantNames, slices.Equal[[]string]) {
			t.Fatalf("%s group data lost known counts: %+v, partial=%t", problem, got, partial)
		}
	}
}
