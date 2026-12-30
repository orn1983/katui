package webui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	Topic        string       `json:"topic"`
	ID           int32        `json:"id"`
	Low          string       `json:"low,omitempty"`
	End          string       `json:"end,omitempty"`
	Commit       string       `json:"commit,omitempty"`
	Lag          string       `json:"lag,omitempty"`
	InitialLag   string       `json:"initial_lag,omitempty"`
	Bytes        string       `json:"bytes,omitempty"`
	Leader       *int32       `json:"leader,omitempty"`
	Replicas     []int32      `json:"replicas,omitempty"`
	InSync       []int32      `json:"in_sync,omitempty"`
	Critical     bool         `json:"critical,omitempty"`
	Owner        string       `json:"owner,omitempty"`
	OwnerChanges int          `json:"owner_changes,omitempty"`
	Client       string       `json:"client,omitempty"`
	Host         string       `json:"host,omitempty"`
	Rate         *float64     `json:"rate,omitempty"`
	AverageRate  *float64     `json:"average_rate,omitempty"` // Records per second over the last minute.
	IncomingRate *float64     `json:"incoming_rate,omitempty"`
	Progress     *float64     `json:"progress,omitempty"`
	ETA          string       `json:"eta,omitempty"`
	ETACompact   string       `json:"eta_compact,omitempty"`
	History      []RateSample `json:"history,omitempty"`
	Resets       int          `json:"resets,omitempty"`
	Error        string       `json:"error,omitempty"`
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
	Groups       []string // Includes previously known names when the listing is partial.
	TopicsError  error
	GroupsError  error
	TopicMetrics map[string]TopicSummary
	TopicDetails map[string]Detail
	GroupDetails map[string]Detail
	// Build the first view of an unwatched topic from this immutable poll.
	// No Kafka I/O, and no per-partition charts for unselected topics.
	TopicPreview func(string) *Detail
}

type TopicSummary struct {
	Messages    string     `json:"messages,omitempty"`
	Bytes       string     `json:"bytes,omitempty"`
	Rate        *float64   `json:"rate,omitempty"`
	At          time.Time  `json:"sampled_at,omitzero"`
	LastAdvance *time.Time `json:"last_advance,omitempty"`
	Incomplete  bool       `json:"incomplete,omitempty"`
}

type catalog struct {
	Topics           []Topic                            `json:"topics"`
	Groups           []string                           `json:"groups"`
	TopicMetrics     map[string]TopicSummary            `json:"topic_metrics,omitempty"`
	Consumers        map[string]sampling.TopicConsumers `json:"consumers,omitempty"`
	ConsumersPartial bool                               `json:"consumers_partial,omitempty"`
	GroupsAt         time.Time                          `json:"groups_at,omitzero"`
	GroupMetrics     map[string]groupSummary            `json:"group_metrics,omitempty"`
	TopicState       string                             `json:"topic_state"`
	GroupState       string                             `json:"group_state"`
	RememberProfile  bool                               `json:"remember_profile,omitempty"`
}

type monitoring struct {
	catalog
	CanProduce       bool            `json:"can_produce"`
	CanAdmin         bool            `json:"can_admin"`
	Anonymous        bool            `json:"anonymous,omitempty"`
	SharedInspectors bool            `json:"shared_inspectors,omitempty"`
	Connection       string          `json:"connection"`
	Topic            *Detail         `json:"topic_detail,omitempty"`
	Group            *Detail         `json:"group_detail,omitempty"`
	TopicConsumers   *topicConsumers `json:"topic_consumers,omitempty"`
}

type topicConsumers struct {
	Topic  string   `json:"topic"`
	Groups []string `json:"groups"`
}

// MonitorRequest combines all tabs on one cluster into a single batch.
type MonitorRequest struct {
	TopicsVisible   bool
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
	Refresh   bool   `json:"refresh,omitempty"`
	Remember  bool   `json:"remember,omitempty"`
}

type watch struct {
	topic, group string
	workspace    string
	opened       map[string]bool
	changed      chan struct{}
	reader       chan readerCommand
	readerTopic  string
	readerID     uint32
	done         <-chan struct{}
	produce      *pendingProduce
	admin        *pendingAdmin
	schemas      sessionSchemas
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
	auditFields(w, "workspace", req.Workspace, "refresh", req.Refresh)
	if req.Topic != "" {
		auditFields(w, "topic", auditText(req.Topic))
	}
	if req.Group != "" {
		auditFields(w, "group", auditText(req.Group))
	}
	s.mu.Lock()
	active := s.watches[req.Session]
	if active == nil {
		s.mu.Unlock()
		http.Error(w, "monitor stream unavailable", http.StatusConflict)
		return
	}
	if req.Group != "" && !active.opened[req.Group] && slices.Contains(s.catalog.Groups, req.Group) {
		active.opened[req.Group] = true
	}
	if active.topic != req.Topic || active.group != req.Group || active.workspace != req.Workspace {
		active.topic, active.group, active.workspace = req.Topic, req.Group, req.Workspace
		close(active.changed)
		active.changed = make(chan struct{})
	}
	// Keyboard repeats and other tabs share a single pending refresh. Keep
	// expensive disk reads on their own cadence.
	if req.Refresh && (req.Workspace == "topics" || req.Workspace == "groups") && time.Since(s.lastManualRefresh) >= time.Second {
		s.lastManualRefresh = time.Now()
		s.refresh = true
		s.wakeObserver()
	}
	remember := req.Remember && s.catalog.RememberProfile
	s.mu.Unlock()
	if remember && s.features.ProfileHistory != nil {
		s.features.ProfileHistory.Remember(s.profileName)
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
				s.topicPreview = nil
				s.groupsByTopic = nil
				s.catalog = catalog{Topics: s.catalog.Topics, TopicState: s.catalog.TopicState,
					Groups: []string{}, GroupState: "connecting"}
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
	topicsVisible           bool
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
	if req.Idle && s.features.OnDemand {
		// Clear history once and take fresh samples as soon as a tab returns.
		changed := !last.idle
		*last = schedule{idle: true}
		return req, changed
	}
	var groupsVisible bool
	for _, w := range watches {
		if w.produce != nil && now.After(w.produce.expires) {
			w.produce = nil
		}
		if w.admin != nil && now.After(w.admin.expires) {
			w.admin = nil
		}
		switch w.workspace {
		case "topics":
			req.TopicsVisible = true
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
	// A ticker timestamp can fall microseconds short of a multiple of its
	// interval. Don't delay those samples for another full five-second tick.
	due := func(previous time.Time, interval time.Duration) bool {
		return now.Sub(previous).Round(time.Millisecond) >= interval
	}
	req.RefreshMetadata = s.refresh || due(last.metadata, sampling.Metadata)
	req.RefreshGroups = groupsVisible || (req.TopicsVisible && (s.refresh || due(last.groups, sampling.BackgroundGroups)))
	req.RefreshSizes = req.TopicsVisible && due(last.sizes, sampling.Disk)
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
	} else if req.Idle {
		last.sizes = time.Time{}
	}
	run := req.RefreshMetadata || req.RefreshGroups || req.TopicsVisible || len(req.Groups) > 0 ||
		last.topicsVisible || last.idle != req.Idle
	last.topicsVisible, last.idle = req.TopicsVisible, req.Idle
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
			s.publish(s.backend.Monitor(ctx, req), req)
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

func (s *server) publish(next Observation, req MonitorRequest) {
	s.mu.Lock()
	if s.resetHistory {
		s.mu.Unlock()
		return // All viewers left while this sample was in flight.
	}
	current := catalog{Topics: next.Topics, Groups: next.Groups, TopicState: "ready", GroupState: "ready"}
	if next.TopicsError != nil {
		current.Topics, current.TopicState = s.catalog.Topics, "unavailable"
	}
	if next.GroupsError != nil {
		current.GroupState = "unavailable"
	} else if next.GroupDetails == nil && next.Groups == nil {
		current.GroupState = "connecting"
	}
	// Catalog rows can come from cached or idle readiness checks. Require a
	// successful live listing, then keep that result between catalog polls.
	if !req.Idle && s.features.ProfileHistory != nil {
		if req.RefreshMetadata || req.RefreshGroups {
			current.RememberProfile = req.RefreshMetadata && current.TopicState == "ready" ||
				req.RefreshGroups && current.GroupState == "ready"
		} else {
			current.RememberProfile = s.catalog.RememberProfile
		}
	}
	if !slices.Equal(current.Groups, s.catalog.Groups) {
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
	current.TopicMetrics = next.TopicMetrics
	if current.GroupState == "connecting" {
		s.groupsByTopic = nil
	} else {
		current.GroupsAt = s.catalog.GroupsAt
		if req.RefreshGroups && next.GroupsError == nil {
			current.GroupsAt = time.Now().UTC()
		}
		if req.RefreshGroups || len(req.Groups) > 0 || !slices.Equal(current.Groups, s.catalog.Groups) {
			current.GroupMetrics = make(map[string]groupSummary, len(current.Groups))
			for _, name := range current.Groups {
				current.GroupMetrics[name] = summarizeGroup(next.GroupDetails[name])
			}
			current.Consumers, s.groupsByTopic, current.ConsumersPartial = summarizeConsumers(current.Groups, next.GroupDetails)
		} else {
			current.GroupMetrics = s.catalog.GroupMetrics
			current.Consumers, current.ConsumersPartial = s.catalog.Consumers, s.catalog.ConsumersPartial
		}
	}
	s.topicPreview = next.TopicPreview
	previous := s.catalog
	if !reflect.DeepEqual(previous, current) ||
		!reflect.DeepEqual(s.topicDetails, next.TopicDetails) ||
		!reflect.DeepEqual(s.groupDetails, next.GroupDetails) {
		s.catalog = current
		s.topicDetails, s.groupDetails = next.TopicDetails, next.GroupDetails
		close(s.changed)
		s.changed = make(chan struct{})
	}
	s.mu.Unlock()
	if previous.TopicState != current.TopicState || previous.GroupState != current.GroupState {
		s.monitorChanges(previous, current)
	}
}

func (s *server) monitoring(active *watch) (monitoring, <-chan struct{}, <-chan struct{}) {
	s.mu.Lock()
	out := monitoring{catalog: s.catalog, CanProduce: s.features.Produce, CanAdmin: s.features.Admin,
		Anonymous: s.features.anonymous, SharedInspectors: s.features.SharedInspectors, Connection: s.profileName}
	if active.topic != "" && (active.workspace == "topics" || active.workspace == "groups") && s.catalog.GroupState != "connecting" {
		groups := s.groupsByTopic[active.topic]
		if groups == nil {
			groups = []string{}
		}
		out.TopicConsumers = &topicConsumers{Topic: active.topic, Groups: groups}
	}
	if topic, ok := s.topicDetails[active.topic]; ok {
		out.Topic = &topic
	}
	if group, ok := s.groupDetails[active.group]; ok {
		out.Group = &group
	}
	changed, selection := s.changed, active.changed
	preview, name, workspace := s.topicPreview, active.topic, active.workspace
	s.mu.Unlock()
	// A selection can change between polls. Only expand the requested topic,
	// outside the lock shared with other tabs and readers.
	if out.Topic == nil && workspace == "topics" && name != "" && preview != nil {
		out.Topic = preview(name)
	}
	return out, changed, selection
}
