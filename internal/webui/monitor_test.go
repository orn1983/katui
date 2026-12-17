package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/orn1983/katui/internal/sampling"
)

type samplingFixture struct {
	fixture
	mu     sync.Mutex
	groups []string
	calls  []MonitorRequest
}

func TestOverviewBeforeSelection(t *testing.T) {
	s := &server{watches: make(map[string]*watch), changed: make(chan struct{})}
	viewer, leave := s.register(t.Context(), "tab")
	now := time.Now()
	var last schedule
	req, run := s.watched(now, &last)
	if !run || !req.TopicsVisible || len(req.Topics) != 0 || !req.RefreshGroups || !req.RefreshSizes {
		t.Fatalf("first overview request: %+v", req)
	}
	sample := Observation{
		Topics:       []Topic{{Name: "orders", Partitions: []int32{0, 1}}},
		TopicMetrics: map[string]TopicSummary{"orders": {At: now, Messages: "9007199254740993", Bytes: "512"}},
		Groups:       []string{"workers"},
		GroupDetails: map[string]Detail{"workers": {At: now, Partitions: []Partition{
			{Topic: "orders", Owner: "a", Lag: "8"}, {Topic: "orders", ID: 1, Commit: "0", Lag: "15"},
		}}},
	}
	s.publish(sample, req)
	first, _, _ := s.monitoring(viewer)
	lag := first.GroupMetrics["workers"]
	if first.Topic != nil || first.Group != nil || lag.ActiveMin != "8" || lag.IdleMax != "15" ||
		first.TopicMetrics["orders"].Messages != "9007199254740993" || first.Consumers["orders"].Assigned != 1 ||
		first.GroupsAt.IsZero() || first.ConsumersPartial {
		t.Fatalf("unexpected unselected overview: %+v", first)
	}
	req, run = s.watched(now.Add(sampling.Interval), &last)
	if !run || !req.TopicsVisible || req.RefreshGroups || req.RefreshSizes {
		t.Fatalf("second overview request: %+v", req)
	}
	s.publish(sample, req)
	if got, _, _ := s.monitoring(viewer); got.GroupsAt != first.GroupsAt || got.GroupMetrics["workers"].Lag != "23" {
		t.Fatalf("topic poll lost or re-dated group metrics: %+v", got)
	}
	viewer.workspace = "messages"
	if req, run := s.watched(now.Add(2*sampling.Interval), &last); !run || req.TopicsVisible {
		t.Fatalf("did not stop sampling topics: %+v", req)
	}
	if _, run := s.watched(now.Add(3*sampling.Interval), &last); run {
		t.Fatal("sampling hidden topics")
	}
	viewer.workspace = "topics"
	if req, run := s.watched(now.Add(4*sampling.Interval), &last); !run || !req.TopicsVisible || req.RefreshSizes {
		t.Fatalf("switching back should respect the disk interval: %+v", req)
	}
	leave()
	if len(s.catalog.TopicMetrics) != 0 || len(s.catalog.Consumers) != 0 || len(s.groupsByTopic) != 0 || !s.catalog.GroupsAt.IsZero() {
		t.Fatal("sampler kept overview data after last disconnect")
	}
}

func TestSamplerToleratesTickerJitter(t *testing.T) {
	s := &server{watches: map[string]*watch{"tab": {workspace: "topics"}}}
	var last schedule
	now := time.Now()
	s.watched(now, &last)
	if req, _ := s.watched(now.Add(10*time.Second), &last); req.RefreshGroups || req.RefreshMetadata || req.RefreshSizes {
		t.Fatalf("premature refresh: %+v", req)
	}
	if req, _ := s.watched(now.Add(15*time.Second-time.Microsecond), &last); !req.RefreshGroups {
		t.Fatal("missed 15-second group refresh")
	}
	if req, _ := s.watched(now.Add(30*time.Second-2*time.Microsecond), &last); !req.RefreshGroups || !req.RefreshSizes || !req.RefreshMetadata {
		t.Fatalf("missed 30-second refresh: %+v", req)
	}
}

func TestTopicSelectionBeforeNextPoll(t *testing.T) {
	s := &server{watches: make(map[string]*watch), changed: make(chan struct{}), wake: make(chan struct{}, 1)}
	const id = "11111111111111111111111111111111"
	viewer, leave := s.register(t.Context(), id)
	other, leaveOther := s.register(t.Context(), "other")
	s.watched(time.Now(), &schedule{}) // Drain the initial registration wakeup.
	previewed := 0
	sample := Observation{
		Topics: []Topic{{Name: "orders", Partitions: []int32{0, 3}}},
		TopicPreview: func(name string) *Detail {
			previewed++
			return &Detail{Name: name, Partitions: []Partition{{ID: 0}, {ID: 3, End: "45"}}}
		},
	}
	s.publish(sample, MonitorRequest{TopicsVisible: true})
	_, _, selection := s.monitoring(viewer)
	body, err := json.Marshal(watchRequest{Session: id, Workspace: "topics", Topic: "orders"})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.watch(w, httptest.NewRequest(http.MethodPut, "/watch", bytes.NewReader(body)))
	select {
	case <-selection:
	default:
		t.Fatal("topic selection did not notify the event stream")
	}
	got, _, _ := s.monitoring(viewer)
	unselected, _, _ := s.monitoring(other)
	if got.Topic == nil || got.Topic.Name != "orders" || len(got.Topic.Partitions) != 2 || got.Topic.Partitions[1].End != "45" ||
		unselected.Topic != nil || previewed != 1 || len(s.wake) != 0 {
		t.Fatalf("selection should use the last poll for only the requesting tab: %+v", got.Topic)
	}
	sample.TopicDetails = map[string]Detail{"orders": {Name: "orders", Partitions: []Partition{{ID: 3, End: "90"}}}}
	s.publish(sample, MonitorRequest{TopicsVisible: true, Topics: []string{"orders"}})
	if next, _, _ := s.monitoring(viewer); next.Topic == nil || next.Topic.Partitions[0].End != "90" || previewed != 1 {
		t.Fatal("preview took precedence over a live sample")
	}
	leave()
	leaveOther()
	if s.topicPreview != nil {
		t.Fatal("last tab retained the overview snapshot")
	}
}

func TestSelectedTopicConsumersUseCachedGroups(t *testing.T) {
	s := &server{watches: make(map[string]*watch), changed: make(chan struct{})}
	viewer, leave := s.register(t.Context(), "tab")
	defer leave()
	viewer.topic = "orders"
	next := Observation{
		Groups: []string{"live", "idle", "other"},
		GroupDetails: map[string]Detail{
			"live":  {Partitions: []Partition{{Topic: "orders", Owner: "client"}}},
			"idle":  {Partitions: []Partition{{Topic: "orders", Commit: "0"}}},
			"other": {Partitions: []Partition{{Topic: "other", Commit: "1"}}},
		},
	}
	s.publish(next, MonitorRequest{RefreshGroups: true})
	check := func(want *topicConsumers) {
		t.Helper()
		update, _, _ := s.monitoring(viewer)
		if !reflect.DeepEqual(update.TopicConsumers, want) {
			t.Fatalf("topic consumers: %+v, want %+v", update.TopicConsumers, want)
		}
	}
	want := &topicConsumers{Topic: "orders", Groups: []string{"live", "idle"}}
	check(want)
	viewer.workspace = "groups"
	s.publish(next, MonitorRequest{TopicsVisible: true})
	check(want)
	viewer.topic = "empty"
	check(&topicConsumers{Topic: "empty", Groups: []string{}})
	viewer.topic = ""
	check(nil)
	viewer.topic, viewer.workspace = "orders", "messages"
	check(nil)
	viewer.workspace = "groups"
	next.Groups = []string{"live", "other"}
	s.publish(next, MonitorRequest{RefreshGroups: true})
	check(&topicConsumers{Topic: "orders", Groups: []string{"live"}})
}

func TestManualRefreshIsSharedAndKeepsTheReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f := &samplingFixture{}
		s := newServer(ctx, f, sampling.Interval, Features{})
		const first, second = "11111111111111111111111111111111", "22222222222222222222222222222222"
		viewer, leave := s.register(ctx, first)
		defer leave()
		reader := viewer.reader
		_, leaveOther := s.register(ctx, second)
		defer leaveOther()
		synctest.Wait()
		f.calls = nil
		refresh := func(id, workspace string) {
			t.Helper()
			body, err := json.Marshal(watchRequest{Session: id, Workspace: workspace, Refresh: true})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			s.watch(w, httptest.NewRequest(http.MethodPut, "/watch", bytes.NewReader(body)))
			if w.Code != http.StatusNoContent {
				t.Fatalf("refresh: %d %s", w.Code, w.Body)
			}
			synctest.Wait()
		}
		refresh(first, "messages")
		if len(f.calls) != 0 {
			t.Fatal("refreshed an invisible monitor")
		}
		refresh(first, "topics")
		refresh(first, "topics")
		refresh(second, "groups")
		if len(f.calls) != 1 || !f.calls[0].RefreshGroups || !f.calls[0].RefreshMetadata || f.calls[0].RefreshSizes {
			t.Fatalf("unexpected requests during refresh burst: %+v", f.calls)
		}
		time.Sleep(time.Second)
		refresh(second, "groups")
		if len(f.calls) != 2 || !f.calls[1].RefreshGroups {
			t.Fatalf("group refresh did not wake the observer: %+v", f.calls)
		}
		if s.watches[first] != viewer || viewer.reader != reader {
			t.Fatal("refresh replaced the reader session")
		}
	})
}

func TestLocalProfileStopsPollingBetweenVisits(t *testing.T) {
	s := &server{features: Features{OnDemand: true}, watches: make(map[string]*watch), changed: make(chan struct{})}
	var last schedule
	now := time.Now()
	for range 2 {
		_, leave := s.register(t.Context(), "tab")
		if req, run := s.watched(now, &last); !run || !req.RefreshGroups || !req.RefreshMetadata || !req.RefreshSizes {
			t.Fatalf("expected a fresh sample on arrival: %+v", req)
		}
		leave()
		if req, run := s.watched(now, &last); !run || !req.Idle || req.RefreshMetadata {
			t.Fatalf("expected only a local history reset: %+v", req)
		}
		now = now.Add(time.Minute)
		if req, run := s.watched(now, &last); run {
			t.Fatalf("background poll after disconnect: %+v", req)
		}
	}
}

func TestPartialGroupCatalogRetainsWatchesUntilRecovery(t *testing.T) {
	s := &server{watches: make(map[string]*watch), changed: make(chan struct{})}
	viewer, leave := s.register(t.Context(), "tab")
	defer leave()
	req := MonitorRequest{RefreshGroups: true}
	s.publish(Observation{Groups: []string{"old"}}, req)
	last := s.catalog.GroupsAt
	viewer.opened["old"] = true
	s.publish(Observation{Groups: []string{"new", "old"}, GroupsError: errors.New("one broker unavailable"),
		GroupDetails: map[string]Detail{"new": {Partitions: []Partition{{Lag: "9"}}}}}, req)
	if s.catalog.GroupState != "unavailable" || s.catalog.GroupsAt != last || !viewer.opened["old"] ||
		s.catalog.GroupMetrics["new"].Lag != "9" {
		t.Fatalf("partial listing lost a watch, hid the new group, or claimed success: %+v", s.catalog)
	}
	s.publish(Observation{Groups: []string{"new"}}, req)
	if s.catalog.GroupState != "ready" || viewer.opened["old"] || len(s.catalog.GroupMetrics) != 1 {
		t.Fatalf("complete listing failed to prune the old group: %+v", s.catalog)
	}
}

func TestLastTabReconnectDuringSample(t *testing.T) {
	// Drive the observer one batch at a time so both lifecycle events happen
	// between taking the snapshot and publishing the Kafka response.
	s := &server{watches: make(map[string]*watch), wake: make(chan struct{}, 1), changed: make(chan struct{})}
	var last schedule
	now := time.Now()
	_, closeFirst := s.register(t.Context(), "first")
	s.watched(now, &last)
	s.publish(Observation{Groups: []string{"orders"}}, MonitorRequest{RefreshGroups: true})
	s.watched(now.Add(sampling.Interval), &last)
	closeFirst()
	active, closeSecond := s.register(t.Context(), "second")
	defer closeSecond()
	s.publish(Observation{Groups: []string{"stale"}}, MonitorRequest{RefreshGroups: true})
	if got, _, _ := s.monitoring(active); len(got.Groups) != 0 || got.GroupState != "connecting" {
		t.Fatalf("new viewer received stale snapshot: %+v", got)
	}
	if req, run := s.watched(now.Add(sampling.Interval), &last); !run || !req.Idle || len(s.wake) == 0 {
		t.Fatalf("expected history reset followed by immediate resampling: %+v", req)
	}
	if req, run := s.watched(now.Add(sampling.Interval), &last); !run || req.Idle || !req.RefreshGroups {
		t.Fatalf("expected new group sample on reconnect: %+v", req)
	}
}

func (f *samplingFixture) Monitor(_ context.Context, req MonitorRequest) Observation {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(req.Groups) == 0 {
		req.Groups = nil
	}
	f.calls = append(f.calls, req)
	if req.Idle {
		return Observation{}
	}
	return Observation{Groups: f.groups}
}

func TestSharedMonitorSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f := &samplingFixture{groups: []string{"a", "b", "c"}}
		s := newServer(ctx, f, sampling.Interval, Features{})
		check := func(seconds int, want ...MonitorRequest) {
			t.Helper()
			time.Sleep(time.Duration(seconds) * time.Second)
			synctest.Wait()
			f.mu.Lock()
			defer f.mu.Unlock()
			if !reflect.DeepEqual(f.calls, want) {
				t.Fatalf("after %ds, sampled %+v, want %+v", seconds, f.calls, want)
			}
			f.calls = nil
		}
		watch := func(id, workspace, group string) {
			t.Helper()
			body, err := json.Marshal(watchRequest{Session: id, Workspace: workspace, Topic: "orders", Group: group})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			s.watch(w, httptest.NewRequest(http.MethodPut, "/watch", bytes.NewReader(body)))
			if w.Code != http.StatusNoContent {
				t.Fatalf("watch: %d %s", w.Code, w.Body)
			}
		}

		ready := MonitorRequest{Idle: true, RefreshMetadata: true}
		check(0, ready)
		check(29)
		check(1, ready)
		_, leave := s.register(ctx, "")
		check(0, MonitorRequest{TopicsVisible: true, RefreshSizes: true, RefreshGroups: true})
		leave()
		check(0, MonitorRequest{Idle: true})

		const first, second = "11111111111111111111111111111111", "22222222222222222222222222222222"
		_, closeFirst := s.register(ctx, first)
		_, closeSecond := s.register(ctx, second)
		check(0, MonitorRequest{TopicsVisible: true, RefreshSizes: true, RefreshGroups: true})
		watch(first, "topics", "")
		watch(second, "topics", "")
		// Two tabs on one topic share offsets every 5s, the catalog every 15s,
		// and metadata and sizes every 30s from their respective first samples.
		for elapsed := 5; elapsed <= 35; elapsed += 5 {
			check(5, MonitorRequest{TopicsVisible: true, Topics: []string{"orders"}, RefreshGroups: elapsed%15 == 0,
				RefreshMetadata: elapsed == 30, RefreshSizes: elapsed == 30})
		}

		watch(first, "groups", "a")
		watch(first, "groups", "b")
		watch(second, "messages", "c")
		all := MonitorRequest{Groups: map[string]bool{"a": true, "b": true, "c": true}, RefreshGroups: true}
		check(5, all)
		f.mu.Lock()
		f.groups = []string{"b", "c"}
		f.mu.Unlock()
		check(5, all)
		watch(first, "messages", "b")
		check(5, MonitorRequest{Groups: map[string]bool{"b": true, "c": true}})
		closeSecond()
		check(5, MonitorRequest{Groups: map[string]bool{"b": true}})
		closeFirst()
		check(0, MonitorRequest{Idle: true})
		check(5, ready)
	})
}
