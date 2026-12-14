package webui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"math/big"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/orn1983/katui/internal/sampling"
)

type Topic struct {
	Name       string  `json:"name"`
	Partitions []int32 `json:"partitions"`
	Internal   bool    `json:"internal,omitempty"`
	InSync     int     `json:"in_sync"`
	Replicas   int     `json:"replicas"`
	Affected   int     `json:"affected"`
	Complete   bool    `json:"complete"`
	Critical   bool    `json:"critical,omitempty"`
}

type Partition struct {
	Topic    string       `json:"topic"`
	ID       int32        `json:"id"`
	Low      string       `json:"low,omitempty"`
	End      string       `json:"end,omitempty"`
	Commit   string       `json:"commit,omitempty"`
	Lag      string       `json:"lag,omitempty"`
	Bytes    string       `json:"bytes,omitempty"`
	Leader   *int32       `json:"leader,omitempty"`
	Replicas []int32      `json:"replicas,omitempty"`
	InSync   []int32      `json:"in_sync,omitempty"`
	Owner    string       `json:"owner,omitempty"`
	Client   string       `json:"client,omitempty"`
	Rate     *float64     `json:"rate,omitempty"`
	ETA      string       `json:"eta,omitempty"`
	History  []RateSample `json:"history,omitempty"`
	Resets   int          `json:"resets,omitempty"`
	Error    string       `json:"error,omitempty"`
}

type RateSample struct {
	At    time.Time `json:"at"`
	Value *float64  `json:"value"`
}

type Detail struct {
	Name       string      `json:"name"`
	State      string      `json:"state,omitempty"`
	Partitions []Partition `json:"partitions"`
	At         time.Time   `json:"sampled_at"`
	Error      string      `json:"error,omitempty"`
}

// Observation holds the catalog and cached details. Streams receive only their selections.
type Observation struct {
	Topics       []Topic
	Groups       []string
	TopicsError  error
	GroupsError  error
	TopicDetails map[string]Detail
	GroupDetails map[string]Detail
}

type groupSummary struct {
	Lag         string   `json:"lag,omitempty"`
	LagPartial  bool     `json:"lag_partial,omitempty"`
	Rate        *float64 `json:"rate,omitempty"`
	RatePartial bool     `json:"rate_partial,omitempty"`
}

type catalog struct {
	Topics       []Topic                 `json:"topics"`
	Groups       []string                `json:"groups"`
	GroupMetrics map[string]groupSummary `json:"group_metrics,omitempty"`
	TopicState   string                  `json:"topic_state"`
	GroupState   string                  `json:"group_state"`
}

type monitoring struct {
	catalog
	CanProduce bool    `json:"can_produce"`
	CanAdmin   bool    `json:"can_admin"`
	Connection string  `json:"connection"`
	NativeTUI  bool    `json:"native_tui"`
	Topic      *Detail `json:"topic_detail,omitempty"`
	Group      *Detail `json:"group_detail,omitempty"`
}

// MonitorRequest combines all tabs on one cluster into a single batch.
type MonitorRequest struct {
	Topics          []string
	Groups          map[string]bool
	RefreshMetadata bool
	RefreshGroups   bool
	RefreshSizes    bool
	Idle            bool
}

type watchRequest struct {
	Session   string `json:"session"`
	Workspace string `json:"workspace"`
	Topic     string `json:"topic"`
	Group     string `json:"group"`
}

type watch struct {
	topic, group string
	workspace    string
	opened       map[string]bool
	changed      chan struct{}
	reader       chan readerCommand
	done         <-chan struct{}
	produce      *pendingProduce
	admin        *pendingAdmin
	schema       Schema
	payloads     []retainedPayload
}

func validSession(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (s *server) watch(w http.ResponseWriter, r *http.Request) {
	var req watchRequest
	if !decodeCommand(w, r, &req, 4096) {
		return
	}
	if !validSession(req.Session) || len(req.Topic) > 249 || len(req.Group) > 1024 {
		http.Error(w, "invalid monitor selection", http.StatusBadRequest)
		return
	}
	switch req.Workspace {
	case "":
		req.Workspace = "topics"
	case "topics", "groups", "messages", "clusters", "acls", "scram":
	default:
		http.Error(w, "invalid workspace", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	active := s.watches[req.Session]
	if active == nil {
		http.Error(w, "monitor stream unavailable", http.StatusConflict)
		return
	}
	active.workspace = req.Workspace
	if req.Group != "" && !active.opened[req.Group] && slices.Contains(s.catalog.Groups, req.Group) {
		active.opened[req.Group] = true
	}
	if active.topic != req.Topic || active.group != req.Group {
		active.topic, active.group = req.Topic, req.Group
		close(active.changed)
		active.changed = make(chan struct{})
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) register(ctx context.Context, id string) (*watch, func()) {
	active := &watch{changed: make(chan struct{}), reader: make(chan readerCommand), done: ctx.Done(),
		workspace: "topics", opened: make(map[string]bool)}
	if id == "" {
		// Anonymous event streams also count as viewers.
		id = rand.Text()
	}
	s.mu.Lock()
	if previous := s.watches[id]; previous != nil {
		active.topic, active.group = previous.topic, previous.group
		active.workspace, active.opened = previous.workspace, previous.opened
	}
	if len(s.watches) == 0 {
		s.wakeObserver()
	}
	s.watches[id] = active
	s.mu.Unlock()
	return active, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.watches[id] == active {
			delete(s.watches, id)
			if len(s.watches) == 0 {
				s.resetHistory = true
				s.topicDetails, s.groupDetails = nil, nil
				s.catalog.Groups, s.catalog.GroupMetrics, s.catalog.GroupState = []string{}, nil, "connecting"
				s.wakeObserver()
			}
		}
	}
}

func (s *server) wakeObserver() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

type schedule struct {
	metadata, groups, sizes time.Time
	topics                  []string
	idle                    bool
}

func (s *server) watched(now time.Time, last *schedule) (MonitorRequest, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The snapshot below includes any registration that raced this tick.
	select {
	case <-s.wake:
	default:
	}
	watches := s.watches
	if s.resetHistory {
		// Even a reconnect during a slow Kafka request must start a fresh series.
		s.resetHistory = false
		if len(watches) > 0 {
			s.wakeObserver()
		}
		watches = nil
	}
	req := MonitorRequest{Idle: len(watches) == 0, Groups: make(map[string]bool)}
	var topicsVisible, groupsVisible bool
	for _, w := range watches {
		if w.produce != nil && now.After(w.produce.expires) {
			w.produce = nil
		}
		if w.admin != nil && now.After(w.admin.expires) {
			w.admin = nil
		}
		switch w.workspace {
		case "topics":
			topicsVisible = true
			if w.topic != "" {
				req.Topics = append(req.Topics, w.topic)
			}
		case "groups":
			groupsVisible = true
		}
		for name := range w.opened {
			req.Groups[name] = true
		}
	}
	slices.Sort(req.Topics)
	req.Topics = slices.Compact(req.Topics)
	req.RefreshMetadata = s.refresh || now.Sub(last.metadata) >= sampling.Metadata
	req.RefreshGroups = groupsVisible || (topicsVisible && (s.refresh || now.Sub(last.groups) >= sampling.BackgroundGroups))
	req.RefreshSizes = len(req.Topics) != 0 && (!slices.Equal(req.Topics, last.topics) || now.Sub(last.sizes) >= sampling.Disk)
	s.refresh = false
	if req.RefreshMetadata {
		last.metadata = now
	}
	if req.RefreshGroups {
		last.groups = now
	} else if req.Idle {
		last.groups = time.Time{}
	}
	if req.RefreshSizes {
		last.sizes = now
	}
	run := req.RefreshMetadata || req.RefreshGroups || len(req.Topics) > 0 || len(req.Groups) > 0 ||
		len(last.topics) > 0 || last.idle != req.Idle
	last.topics, last.idle = req.Topics, req.Idle
	return req, run
}

// All streams share the same sampler and its cached observations.
func (s *server) observe(ctx context.Context, interval time.Duration) {
	var last schedule
	now := time.Now()
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for ctx.Err() == nil {
		req, run := s.watched(now, &last)
		if run {
			s.publish(s.backend.Monitor(ctx, req))
		}
		select {
		case <-ctx.Done():
			return
		case now = <-tick.C:
		case <-s.wake:
			now = time.Now()
			tick.Reset(interval)
		}
	}
}

func (s *server) publish(next Observation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resetHistory {
		return // All viewers left while this sample was in flight.
	}
	current := catalog{Topics: next.Topics, Groups: next.Groups, TopicState: "ready", GroupState: "ready"}
	if next.TopicsError != nil {
		current.Topics, current.TopicState = s.catalog.Topics, "unavailable"
	}
	if next.GroupsError != nil {
		current.Groups, current.GroupState = s.catalog.Groups, "unavailable"
	} else if next.GroupDetails == nil && next.Groups == nil {
		current.GroupState = "connecting"
	} else if !slices.Equal(current.Groups, s.catalog.Groups) {
		// Keep the watch set bounded by groups that still exist.
		listed := make(map[string]bool, len(current.Groups))
		for _, name := range current.Groups {
			listed[name] = true
		}
		for _, w := range s.watches {
			for name := range w.opened {
				if !listed[name] {
					delete(w.opened, name)
				}
			}
			if listed[w.group] {
				w.opened[w.group] = true
			}
		}
	}
	if current.Topics == nil {
		current.Topics = []Topic{}
	}
	if current.Groups == nil {
		current.Groups = []string{}
	}
	for _, name := range current.Groups {
		summary := summarizeGroup(next.GroupDetails[name])
		if summary.Lag != "" || summary.Rate != nil {
			if current.GroupMetrics == nil {
				current.GroupMetrics = make(map[string]groupSummary)
			}
			current.GroupMetrics[name] = summary
		}
	}
	if !reflect.DeepEqual(s.catalog, current) ||
		!reflect.DeepEqual(s.topicDetails, next.TopicDetails) ||
		!reflect.DeepEqual(s.groupDetails, next.GroupDetails) {
		s.catalog = current
		s.topicDetails, s.groupDetails = next.TopicDetails, next.GroupDetails
		close(s.changed)
		s.changed = make(chan struct{})
	}
}

func summarizeGroup(detail Detail) groupSummary {
	var result groupSummary
	var lag, value big.Int
	var rate float64
	knownLag, knownRate := 0, 0
	for _, partition := range detail.Partitions {
		if _, ok := value.SetString(partition.Lag, 10); ok {
			lag.Add(&lag, &value)
			knownLag++
		}
		if partition.Rate != nil {
			rate += *partition.Rate
			knownRate++
		}
	}
	if knownLag != 0 {
		result.Lag = lag.String()
		result.LagPartial = detail.Error != "" || knownLag != len(detail.Partitions)
	}
	if knownRate != 0 {
		result.Rate = &rate
		result.RatePartial = detail.Error != "" || knownRate != len(detail.Partitions)
	}
	return result
}

func (s *server) monitoring(active *watch) (monitoring, <-chan struct{}, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := monitoring{catalog: s.catalog, CanProduce: s.features.Produce, CanAdmin: s.features.Admin, Connection: s.profileName, NativeTUI: s.features.NativeTUI}
	if topic, ok := s.topicDetails[active.topic]; ok {
		out.Topic = &topic
	}
	if group, ok := s.groupDetails[active.group]; ok {
		out.Group = &group
	}
	return out, s.changed, active.changed
}
