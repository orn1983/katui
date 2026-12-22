package webui

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"time"
)

type Draft struct {
	Topic     string        `json:"topic"`
	Partition *int32        `json:"partition"`
	Key       string        `json:"key"`
	Value     string        `json:"value"`
	Headers   []DraftHeader `json:"headers"`
	ProtoType string        `json:"proto_type"`
}

type DraftHeader struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type ProduceReview struct {
	Summary string
	Send    func(context.Context) ProduceResult
}

type ProduceResult struct {
	Uncertain    bool          `json:"-"`
	Acknowledged bool          `json:"acknowledged"`
	Delivered    *PartitionRef `json:"-"`
	Offset       int64         `json:"-"`
	Message      string        `json:"message"`
}

type pendingProduce struct {
	token   string
	expires time.Time
	send    func(context.Context) ProduceResult
	audit   []any
}

func (s *server) reviewProduce(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Session  string `json:"session"`
		SchemaID string `json:"schema_id"`
		Draft    Draft  `json:"draft"`
	}
	if !decodeCommand(w, r, &req, 1<<20) {
		return
	}
	if !validSession(req.Session) || len(req.Draft.Headers) > 64 {
		http.Error(w, "use a connected tab and at most 64 headers", http.StatusBadRequest)
		return
	}
	fields := []any{"operation", "produce", "topic", auditText(req.Draft.Topic)}
	if req.Draft.Partition != nil {
		fields = append(fields, "requested_partition", *req.Draft.Partition)
	}
	auditFields(w, fields...)
	s.mu.Lock()
	active := s.watches[req.Session]
	var schema Schema
	if active != nil {
		schema = active.schemas.lookup(req.SchemaID, true)
	}
	s.mu.Unlock()
	if active == nil {
		http.Error(w, "event stream unavailable", http.StatusConflict)
		return
	}
	if req.SchemaID != "" && schema == nil {
		http.Error(w, "schema changed; load the schema again", http.StatusConflict)
		return
	}
	review, err := s.backend.PrepareProduce(r.Context(), req.Draft, schema)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	pending := &pendingProduce{token: rand.Text(), expires: time.Now().Add(2 * time.Minute), send: review.Send, audit: fields}
	s.mu.Lock()
	current := s.watches[req.Session]
	if current == active {
		active.produce = pending
	}
	s.mu.Unlock()
	if current != active {
		http.Error(w, "event stream changed; review the record again", http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Token   string `json:"token"`
		Summary string `json:"summary"`
	}{pending.token, review.Summary})
}

func (s *server) sendProduce(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Session string `json:"session"`
		Token   string `json:"token"`
	}
	if !decodeCommand(w, r, &req, 1024) {
		return
	}
	pending := s.claimProduce(req.Session, req.Token)
	if pending == nil || pending.send == nil {
		http.Error(w, "review has expired or was already used; review the record again", http.StatusConflict)
		return
	}
	auditFields(w, pending.audit...)
	started := time.Now()
	result := pending.send(r.Context())
	outcome := "not_acknowledged"
	fields := kafkaTargetFields(pending.audit)
	if result.Acknowledged {
		outcome = "acknowledged"
		if result.Delivered != nil {
			auditFields(w, "partition", result.Delivered.ID, "offset", result.Offset)
			fields = append(fields, "partition", result.Delivered.ID, "offset", result.Offset)
		}
	} else if result.Uncertain {
		outcome = "uncertain"
	}
	auditOutcome(w, outcome)
	kafkaAuditFor(w).record(r.Context(), started, "produce", outcome, fields...)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func (s *server) claimProduce(session, token string) *pendingProduce {
	s.mu.Lock()
	defer s.mu.Unlock()
	active := s.watches[session]
	if active == nil || active.produce == nil || active.produce.token != token {
		return nil
	}
	pending := active.produce
	active.produce = nil
	if time.Now().After(pending.expires) {
		return nil
	}
	return pending
}
