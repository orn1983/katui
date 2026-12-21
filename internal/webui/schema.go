package webui

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

type Schema interface {
	MessageTypes() []string
	Decode(context.Context, []byte, []string, InspectOptions) (Inspection, error)
}

type schemaSlot struct {
	id     string
	schema Schema
}

// A tab can preview a replacement without changing its inspector or a draft
// in the producer. Each new upload supersedes the previous preview.
type sessionSchemas struct {
	inspector, producer, preview schemaSlot
	latestUpload                 string
}

func (s *sessionSchemas) lookup(id string, producer bool) Schema {
	if id == "" || id == s.inspector.id {
		return s.inspector.schema
	}
	if producer && id == s.producer.id {
		return s.producer.schema
	}
	return nil
}

func (s *sessionSchemas) apply(id string, producer bool) bool {
	slot := s.preview
	if slot.id == id {
		s.preview = schemaSlot{}
	} else {
		slot = schemaSlot{id, s.lookup(id, producer)}
	}
	if slot.schema == nil {
		return false
	}
	if producer {
		s.producer = slot
	} else {
		s.inspector = slot
	}
	return true
}

func (s *server) uploadSchema(w http.ResponseWriter, r *http.Request) {
	const maxFiles, maxBytes = 64, 8 << 20
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		http.Error(w, "use the same origin", http.StatusForbidden)
		return
	}
	session := r.URL.Query().Get("session")
	preview := r.URL.Query().Get("preview") == "1"
	auditFields(w, "preview", preview)
	id := rand.Text()
	s.mu.Lock()
	active := s.watches[session]
	if active == nil || !validSession(session) {
		s.mu.Unlock()
		http.Error(w, "use a connected tab", http.StatusConflict)
		return
	}
	active.schemas.latestUpload = id
	active.schemas.preview = schemaSlot{}
	s.mu.Unlock()
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+(128<<10))
	form, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "choose schema files", http.StatusBadRequest)
		return
	}
	files, remaining := map[string][]byte{}, int64(maxBytes)
	var root string
	for {
		part, err := form.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			http.Error(w, "invalid schema upload", http.StatusBadRequest)
			return
		}
		field := part.FormName()
		if field == "root" {
			value, err := io.ReadAll(io.LimitReader(part, 1025))
			if err != nil || len(value) > 1024 || root != "" {
				http.Error(w, "invalid root schema name", http.StatusBadRequest)
				return
			}
			root = string(value)
			continue
		}
		name, file := strings.CutPrefix(field, "file:")
		if !file || name == "" || len(name) > 1024 || len(files) >= maxFiles {
			http.Error(w, "upload up to 64 schema files", http.StatusBadRequest)
			return
		}
		if _, duplicate := files[name]; duplicate {
			http.Error(w, "duplicate schema filename", http.StatusBadRequest)
			return
		}
		value, err := io.ReadAll(io.LimitReader(part, remaining+1))
		if err != nil || len(value) > int(remaining) {
			http.Error(w, "schemas may total up to 8 MiB", http.StatusRequestEntityTooLarge)
			return
		}
		remaining -= int64(len(value))
		files[name] = value
	}
	auditFields(w, "files", len(files), "bytes", maxBytes-remaining)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	schema, err := s.backend.LoadSchema(ctx, root, files)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	if s.watches[session] != active || active.schemas.latestUpload != id || ctx.Err() != nil {
		s.mu.Unlock()
		http.Error(w, "schema upload superseded or disconnected; load the schema again", http.StatusConflict)
		return
	}
	slot := schemaSlot{id, schema}
	if preview {
		active.schemas.preview = slot
	} else {
		active.schemas.inspector = slot
	}
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		ID    string   `json:"id"`
		Types []string `json:"types"`
	}{id, schema.MessageTypes()})
}

func (s *server) applySchema(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Session  string `json:"session"`
		ID       string `json:"id"`
		Producer bool   `json:"producer"`
	}
	if !decodeCommand(w, r, &req, 1024) {
		return
	}
	auditFields(w, "producer", req.Producer)
	if !validSession(req.Session) || req.ID == "" || (req.Producer && !s.features.Produce) {
		http.Error(w, "invalid schema selection", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	active := s.watches[req.Session]
	applied := active != nil && active.schemas.apply(req.ID, req.Producer)
	s.mu.Unlock()
	if !applied {
		http.Error(w, "schema unavailable; load the schema again", http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
