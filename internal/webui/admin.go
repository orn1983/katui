package webui

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/orn1983/katui/internal/topicconfig"
)

type ACLDraft struct {
	Principal  string `json:"principal"`
	Kind       string `json:"kind"`
	Resource   string `json:"resource"`
	Pattern    string `json:"pattern"`
	Host       string `json:"host"`
	Operation  string `json:"operation"`
	Permission string `json:"permission"`
}

type PartitionRef struct {
	Topic string `json:"topic"`
	ID    int32  `json:"id"`
}

type AdminDraft struct {
	Action     string             `json:"action"`
	Target     string             `json:"target"`
	Partitions int32              `json:"partitions"`
	Replicas   int16              `json:"replicas"`
	Settings   map[string]*string `json:"settings"`
	Selected   []PartitionRef     `json:"selected"`
	Mode       string             `json:"mode"`
	Value      string             `json:"value"`
	Before     *ACLDraft          `json:"before"`
	After      *ACLDraft          `json:"after"`
	Mechanism  string             `json:"mechanism"`
	Iterations int32              `json:"iterations"`
}

type AdminFields struct {
	*TopicInfo
	Settings []ConfigRow `json:"settings,omitempty"`
	Offsets  []OffsetRow `json:"offsets,omitempty"`
}

type TopicInfo struct {
	TopicID       string           `json:"topic_id,omitempty"`
	Internal      bool             `json:"internal"`
	Partitions    []TopicPartition `json:"partitions"`
	SettingsError string           `json:"settings_error,omitempty"`
}

type TopicPartition struct {
	ID       int32   `json:"id"`
	Leader   int32   `json:"leader"`
	Replicas []int32 `json:"replicas"`
	InSync   []int32 `json:"in_sync"`
	Offline  []int32 `json:"offline"`
	Error    string  `json:"error,omitempty"`
}

type ConfigRow struct {
	Name     string   `json:"name"`
	Display  string   `json:"display"`
	Raw      string   `json:"raw"`
	Value    string   `json:"value"`
	Source   string   `json:"source"`
	Editable bool     `json:"editable"`
	Help     string   `json:"help,omitempty"`
	Examples []string `json:"examples,omitempty"`
}

type OffsetRow struct {
	PartitionRef
	Offset string `json:"offset"`
}

type AdminReview struct {
	Summary      string
	Confirm      string
	Password     bool
	SettingCount int
	Apply        func(context.Context, string) AdminResult
}

type AdminResult struct {
	Uncertain bool   `json:"-"`
	Accepted  bool   `json:"accepted"`
	Message   string `json:"message"`
}

type pendingAdmin struct {
	token   string
	expires time.Time
	review  AdminReview
	audit   []any
}

// Keep only the reviewed operation and its resource identifiers. Never log
// reviews, confirmation text, settings values or SCRAM passwords.
func (d AdminDraft) auditFields(settingCount int) []any {
	fields := []any{"operation", d.Action}
	switch d.Action {
	case "topic-create", "topic-configure", "topic-delete":
		fields = append(fields, "topic", auditText(d.Target))
		if d.Action == "topic-create" {
			fields = append(fields, "partitions", d.Partitions, "replicas", d.Replicas)
		}
		if d.Action != "topic-delete" {
			fields = append(fields, "setting_count", settingCount)
		}
	case "group-delete", "group-rebalance", "group-reset":
		fields = append(fields, "group", auditText(d.Target))
		if d.Action != "group-reset" {
			break
		}
		switch d.Mode {
		case "absolute", "relative":
			if offset, err := strconv.ParseInt(strings.TrimSpace(d.Value), 10, 64); err == nil {
				fields = append(fields, "reset_offset", offset)
			}
		case "timestamp":
			if at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(d.Value)); err == nil {
				fields = append(fields, "timestamp", at.UTC())
			}
		case "earliest", "latest":
		default:
			return fields
		}
		// Bound the log entry even when resetting thousands of partitions.
		var selected []string
		for _, p := range d.Selected[:min(len(d.Selected), 16)] {
			selected = append(selected, auditText(p.Topic)+":"+strconv.Itoa(int(p.ID)))
		}
		fields = append(fields, "reset_mode", d.Mode, "partition_count", len(d.Selected), "partition_sample", auditText(strings.Join(selected, ",")))
	case "scram-add", "scram-rotate", "scram-revoke":
		fields = append(fields, "username", auditText(d.Target))
		if d.Mechanism == "SCRAM-SHA-256" || d.Mechanism == "SCRAM-SHA-512" {
			fields = append(fields, "mechanism", d.Mechanism)
		}
	case "acl-create", "acl-edit", "acl-delete":
		if d.Before != nil && d.Action != "acl-create" {
			fields = append(fields, "acl_before", d.Before.auditTarget())
		}
		if d.After != nil && d.Action != "acl-delete" {
			fields = append(fields, "acl_after", d.After.auditTarget())
		}
	default:
		return nil
	}
	return fields
}

func (a *ACLDraft) auditTarget() map[string]string {
	return map[string]string{
		"principal": auditText(a.Principal), "kind": auditText(a.Kind), "resource": auditText(a.Resource),
		"pattern": auditText(a.Pattern), "host": auditText(a.Host),
		"permission": auditText(a.Permission), "operation": auditText(a.Operation),
	}
}

// The preview and catalog never contact Kafka. Review still validates every
// submitted setting against the selected cluster.
func previewSetting(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	if !decodeCommand(w, r, &input, 2048) {
		return
	}
	if !strings.HasSuffix(input.Name, ".ms") && !strings.HasSuffix(input.Name, ".bytes") {
		http.Error(w, "select a duration or size setting", http.StatusBadRequest)
		return
	}
	raw, err := topicconfig.Parse(input.Name, input.Value)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"display": topicconfig.Describe(input.Name, raw)})
}

func (s *server) adminFields(view string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
			http.Error(w, "use the same origin", http.StatusForbidden)
			return
		}
		if view == "catalog" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string][]topicconfig.Hint{"settings": topicconfig.Settings})
			return
		}
		target := r.URL.Query().Get("target")
		if target == "" || len(target) > 1024 {
			http.Error(w, "invalid target", http.StatusBadRequest)
			return
		}
		if view == "offsets" {
			auditFields(w, "group", auditText(target))
		} else {
			auditFields(w, "topic", auditText(target))
		}
		fields, err := s.backend.AdminFields(r.Context(), view, target)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(fields)
	}
}

func (s *server) reviewAdmin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Session string     `json:"session"`
		Draft   AdminDraft `json:"draft"`
	}
	if !decodeCommand(w, r, &req, 128<<10) {
		return
	}
	if !validSession(req.Session) || len(req.Draft.Target) > 1024 ||
		len(req.Draft.Settings) > 128 || len(req.Draft.Selected) > 2048 {
		http.Error(w, "invalid administration request", http.StatusBadRequest)
		return
	}
	auditFields(w, req.Draft.auditFields(len(req.Draft.Settings))...)
	s.mu.Lock()
	active := s.watches[req.Session]
	s.mu.Unlock()
	if active == nil {
		http.Error(w, "event stream unavailable", http.StatusConflict)
		return
	}
	review, err := s.backend.PrepareAdmin(r.Context(), req.Draft)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Apply only logs the settings left in the reviewed plan after normalization.
	pending := &pendingAdmin{token: rand.Text(), expires: time.Now().Add(2 * time.Minute), review: review, audit: req.Draft.auditFields(review.SettingCount)}
	s.mu.Lock()
	current := s.watches[req.Session]
	if current == active {
		active.admin = pending
	}
	s.mu.Unlock()
	if current != active {
		http.Error(w, "event stream changed; review the change again", http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Token    string `json:"token"`
		Summary  string `json:"summary"`
		Confirm  string `json:"confirm"`
		Password bool   `json:"password"`
	}{pending.token, review.Summary, review.Confirm, review.Password})
}

func (s *server) applyAdmin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Session  string `json:"session"`
		Token    string `json:"token"`
		Confirm  string `json:"confirm"`
		Password string `json:"password"`
	}
	if !decodeCommand(w, r, &req, 16<<10) {
		return
	}
	s.mu.Lock()
	active := s.watches[req.Session]
	if active == nil || active.admin == nil || active.admin.token != req.Token ||
		time.Now().After(active.admin.expires) {
		s.mu.Unlock()
		http.Error(w, "review has expired or was already used; review the change again", http.StatusConflict)
		return
	}
	auditFields(w, active.admin.audit...)
	review := active.admin.review
	if req.Confirm != review.Confirm || (review.Password && req.Password == "") {
		s.mu.Unlock()
		http.Error(w, "confirmation does not match the review", http.StatusBadRequest)
		return
	}
	active.admin = nil
	s.mu.Unlock()
	result := review.Apply(r.Context(), req.Password)
	if result.Accepted {
		auditOutcome(w, "accepted")
		// Pick up catalog changes on the next tick instead of waiting up to 30s.
		s.mu.Lock()
		s.refresh = true
		s.mu.Unlock()
	} else if result.Uncertain {
		auditOutcome(w, "uncertain")
	} else {
		auditOutcome(w, "not_accepted")
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
