package webui

import (
	"bytes"
	"context"
	"encoding/json"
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

func TestLastTabReconnectDuringSample(t *testing.T) {
	// Drive the observer one batch at a time so both lifecycle events happen
	// between taking the snapshot and publishing the Kafka response.
	s := &server{watches: make(map[string]*watch), wake: make(chan struct{}, 1), changed: make(chan struct{})}
	var last schedule
	now := time.Now()
	_, closeFirst := s.register(t.Context(), "first")
	s.watched(now, &last)
	s.publish(Observation{Groups: []string{"orders"}})
	s.watched(now.Add(sampling.Interval), &last)
	closeFirst()
	active, closeSecond := s.register(t.Context(), "second")
	defer closeSecond()
	s.publish(Observation{Groups: []string{"stale"}})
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
		check(0, MonitorRequest{RefreshGroups: true})
		leave()
		check(0, MonitorRequest{Idle: true})

		const first, second = "11111111111111111111111111111111", "22222222222222222222222222222222"
		_, closeFirst := s.register(ctx, first)
		_, closeSecond := s.register(ctx, second)
		check(0, MonitorRequest{RefreshGroups: true})
		watch(first, "topics", "")
		watch(second, "topics", "")
		// Two tabs on one topic share offsets every 5s, the catalog every 15s,
		// and metadata and sizes every 30s from their respective first samples.
		for elapsed := 5; elapsed <= 35; elapsed += 5 {
			check(5, MonitorRequest{Topics: []string{"orders"}, RefreshGroups: elapsed%15 == 0,
				RefreshMetadata: elapsed == 30, RefreshSizes: elapsed == 5 || elapsed == 35})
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
