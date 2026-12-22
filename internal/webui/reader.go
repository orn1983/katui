package webui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"
)

type ReadOptions struct {
	Topic      string  `json:"topic"`
	Partitions []int32 `json:"partitions"`
	Start      string  `json:"start"`
	Recent     int64   `json:"recent,string"`
	Offset     int64   `json:"offset,string"`
	Timestamp  string  `json:"timestamp"`
	Limit      int64   `json:"limit,string"`
	Follow     bool    `json:"follow"`
	Key        string  `json:"key"`
	Value      string  `json:"value"`
	KeyOp      int     `json:"key_op"`
	ValueOp    int     `json:"value_op"`
}

func (o *ReadOptions) validate() error {
	switch {
	case len(o.Topic) == 0 || len(o.Topic) > 249:
		return errors.New("choose a topic")
	case len(o.Partitions) == 0 || len(o.Partitions) > 512:
		return errors.New("choose between 1 and 512 partitions")
	case o.KeyOp < 0 || o.KeyOp > 2 || o.ValueOp < 0 || o.ValueOp > 2:
		return errors.New("invalid filter operator")
	case o.Limit < 0 || len(o.Key) > 2048 || len(o.Value) > 2048:
		return errors.New("invalid record limit or filter length")
	}
	slices.Sort(o.Partitions)
	o.Partitions = slices.Compact(o.Partitions)
	if o.Partitions[0] < 0 {
		return errors.New("partition IDs must be nonnegative")
	}
	switch o.Start {
	case "end":
		// At the captured end there is nothing to read until new records arrive.
		o.Follow = true
	case "beginning":
	case "recent":
		if o.Recent <= 0 {
			return errors.New("recent offsets must be positive")
		}
	case "offset":
		if o.Offset < 0 {
			return errors.New("offset must be nonnegative")
		}
	case "timestamp":
		if o.Timestamp == "" || len(o.Timestamp) > 64 {
			return errors.New("enter an ISO 8601 timestamp")
		}
	default:
		return errors.New("choose a start position")
	}
	return nil
}

type readerCommand struct {
	audit   kafkaAudit
	Session string      `json:"session"`
	Action  string      `json:"action"`
	ID      uint32      `json:"id"`
	Options ReadOptions `json:"options"`
}

func (s *server) readCommand(w http.ResponseWriter, r *http.Request) {
	var command readerCommand
	if !decodeCommand(w, r, &command, 16<<10) {
		return
	}
	if !validSession(command.Session) || command.ID == 0 {
		http.Error(w, "invalid reader session", http.StatusBadRequest)
		return
	}
	switch command.Action {
	case "start":
		auditFields(w, "operation", command.Action)
		command.audit = kafkaAuditFor(w)
		opts := &command.Options
		if err := opts.validate(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		auditFields(w, "topic", auditText(opts.Topic), "partitions", slices.Clone(opts.Partitions), "start", opts.Start,
			"limit", opts.Limit, "follow", opts.Follow)
		switch opts.Start {
		case "recent":
			auditFields(w, "recent", opts.Recent)
		case "offset":
			auditFields(w, "offset", opts.Offset)
		case "timestamp":
			if at, err := time.Parse(time.RFC3339Nano, opts.Timestamp); err == nil {
				auditFields(w, "timestamp", at.UTC())
			}
		}
	case "pause", "resume", "stop":
		auditFields(w, "operation", command.Action)
	default:
		http.Error(w, "unknown reader command", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	active := s.watches[command.Session]
	if active != nil && command.Action != "start" && command.ID == active.readerID {
		auditFields(w, "topic", auditText(active.readerTopic))
	}
	s.mu.Unlock()
	if active == nil {
		http.Error(w, "event stream unavailable", http.StatusConflict)
		return
	}
	select {
	case active.reader <- command:
		auditOutcome(w, "submitted")
		w.WriteHeader(http.StatusNoContent)
	case <-active.done:
		http.Error(w, "event stream unavailable", http.StatusConflict)
	case <-r.Context().Done():
		auditOutcome(w, "cancelled")
	}
}

func decodeCommand(w http.ResponseWriter, r *http.Request, dest any, limit int64) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		http.Error(w, "use the same origin", http.StatusForbidden)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := json.NewDecoder(r.Body).Decode(dest); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return false
	}
	return true
}

type runningReader struct {
	id      uint32
	cancel  context.CancelFunc
	pause   chan bool
	updates <-chan Update
}

func (s *server) startReader(parent context.Context, id uint32, options ReadOptions, audit kafkaAudit) runningReader {
	ctx, cancel := context.WithCancel(parent)
	updates := make(chan Update)
	pause := make(chan bool, 1)
	go func() {
		defer cancel()
		defer close(updates)
		started := time.Now()
		fields := []any{"topic", auditText(options.Topic), "partitions", options.Partitions, "start", options.Start, "follow", options.Follow, "limit", options.Limit}
		audit.record(ctx, started, "read_records", "started", fields...)
		var last Update
		var reading, reconnecting bool
		emit := func(update Update) bool {
			last.State, last.Scanned, last.Matched = update.State, update.Scanned, update.Matched
			switch {
			case update.State == "READING" && !reading:
				reading = true
				audit.record(ctx, started, "read_records", "reading", fields...)
			case update.State == "RECONNECTING" && !reconnecting:
				reconnecting = true
				audit.record(ctx, started, "read_records", "reconnecting", fields...)
			}
			update.ID = id
			select {
			case updates <- update:
				return true
			case <-ctx.Done():
				return false
			}
		}
		err := s.backend.Read(ctx, options, pause, emit)
		outcome := kafkaReadOutcome(err)
		switch {
		case last.State == "ERROR":
			outcome = "failed"
		case last.State == "COMPLETE":
			outcome = "completed"
		case ctx.Err() != nil && err == nil:
			outcome = kafkaReadOutcome(ctx.Err())
		case err == nil:
			outcome = "completed"
		}
		audit.record(ctx, started, "read_records", outcome, append(fields, "scanned", last.Scanned, "matched", last.Matched)...)
		if err != nil && ctx.Err() == nil {
			emit(Update{State: "ERROR", Info: err.Error()})
		}
	}()
	return runningReader{id: id, cancel: cancel, pause: pause, updates: updates}
}

func (r *runningReader) stop() {
	if r.cancel != nil {
		r.cancel()
	}
	*r = runningReader{}
}

func (r runningReader) setPaused(paused bool) {
	if r.pause == nil {
		return
	}
	// Only the SSE handler sends; replace a command the reader has not taken yet.
	select {
	case <-r.pause:
	default:
	}
	r.pause <- paused
}
