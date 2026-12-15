package webui

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"time"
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
	Name     string `json:"name"`
	Display  string `json:"display"`
	Raw      string `json:"raw"`
	Value    string `json:"value"`
	Source   string `json:"source"`
	Editable bool   `json:"editable"`
}

type OffsetRow struct {
	PartitionRef
	Offset string `json:"offset"`
}

type AdminReview struct {
	Summary  string
	Confirm  string
	Password bool
	Apply    func(context.Context, string) AdminResult
}

type AdminResult struct {
	Accepted bool   `json:"accepted"`
	Message  string `json:"message"`
}

type pendingAdmin struct {
	token   string
	expires time.Time
	review  AdminReview
}

func (s *server) adminFields(view string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
			http.Error(w, "use the same origin", http.StatusForbidden)
			return
		}
		target := r.URL.Query().Get("target")
		if target == "" || len(target) > 1024 {
			http.Error(w, "invalid target", http.StatusBadRequest)
			return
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
	pending := &pendingAdmin{token: rand.Text(), expires: time.Now().Add(2 * time.Minute), review: review}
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
		// Pick up catalog changes on the next tick instead of waiting up to 30s.
		s.mu.Lock()
		s.refresh = true
		s.mu.Unlock()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
