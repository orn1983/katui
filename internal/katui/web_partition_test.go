package katui

import (
	"testing"
	"time"

	"github.com/orn1983/katui/internal/webui"
)

func TestWebTopicPartitionRates(t *testing.T) {
	var m measurement
	sample := func(second int64, end *int64) webui.Partition {
		m.observeTopic(time.Unix(second, 0), end)
		return monitoredPartition(partition{End: end}, &m, false)
	}
	first := sample(0, ptr(int64(1000)))
	if first.Rate != nil || first.AverageRate != nil {
		t.Fatalf("first sample should have unknown rates: %+v", first)
	}
	sample(30, ptr(int64(1060)))
	row := sample(75, ptr(int64(1240)))
	// The last minute contains 15s at 2/s and 45s at 4/s.
	if row.Rate == nil || *row.Rate != 4 || row.AverageRate == nil || *row.AverageRate != 3.5 {
		t.Fatalf("wrong topic rates: %+v", row)
	}
	if row.IncomingRate != nil || row.Progress != nil || row.ETA != "" || row.InitialLag != "" {
		t.Fatalf("topic has consumer metrics: %+v", row)
	}
	sample(80, nil)
	if row := sample(85, ptr(int64(1250))); row.Rate != nil || row.AverageRate != nil {
		t.Fatalf("rates crossed a missing sample: %+v", row)
	}
}

func TestWebGroupPartitionCatchup(t *testing.T) {
	var m measurement
	sample := func(second, end, commit int64, owner string) webui.Partition {
		p := partition{End: &end, Commit: &commit, Owner: owner, Client: "reader", Host: "/localhost"}
		m.observe(time.Unix(second, 0), p)
		return monitoredPartition(p, &m, true)
	}
	first := sample(0, 1000, 700, "one")
	if first.Rate != nil || first.AverageRate != nil || first.IncomingRate != nil ||
		first.InitialLag != "300" || first.Progress == nil || *first.Progress != 0 {
		t.Fatalf("wrong initial baseline: %+v", first)
	}
	behind := sample(30, 1090, 760, "one")
	if behind.Progress == nil || *behind.Progress != -10 || behind.ETACompact != "30s/60s" ||
		behind.ETA != "warming up (30 / 60 seconds)" || behind.AverageRate == nil || *behind.AverageRate != 2 {
		t.Fatalf("wrong warmup metrics: %+v", behind)
	}
	row := sample(60, 1120, 940, "two")
	if row.OwnerChanges != 1 || row.Owner != "two" || row.Client != "reader" || row.Host != "/localhost" {
		t.Fatalf("wrong owner details: %+v", row)
	}
	if row.Rate == nil || *row.Rate != 6 || row.AverageRate == nil || *row.AverageRate != 4 ||
		row.IncomingRate == nil || *row.IncomingRate != 1 {
		t.Fatalf("wrong group rates: %+v", row)
	}
	// Net lag fell by 120 in 60s, so 180 remaining takes another 90s.
	if row.Lag != "180" || row.Progress == nil || *row.Progress != 40 || row.ETA != "1m30s" || row.ETACompact != row.ETA {
		t.Fatalf("wrong catch-up metrics: %+v", row)
	}
	reset := sample(65, 1120, 100, "two")
	if reset.Resets != 1 || reset.Rate != nil || reset.AverageRate != nil || reset.IncomingRate == nil || *reset.IncomingRate != 0 ||
		reset.InitialLag != "1020" || reset.Progress == nil || *reset.Progress != 0 || reset.ETACompact != "0s/60s" {
		t.Fatalf("commit reset did not restart catch-up: %+v", reset)
	}
	caught := sample(70, 1120, 1120, "two")
	if caught.Progress == nil || *caught.Progress != 100 || caught.ETA != "caught up" || caught.ETACompact != caught.ETA {
		t.Fatalf("wrong caught-up metrics: %+v", caught)
	}
	m.observe(time.Unix(75, 0), partition{})
	missing := monitoredPartition(partition{}, &m, true)
	if missing.Rate != nil || missing.AverageRate != nil || missing.IncomingRate != nil || missing.Progress != nil || missing.ETA != "?" {
		t.Fatalf("unavailable metrics leaked stale values: %+v", missing)
	}
}
