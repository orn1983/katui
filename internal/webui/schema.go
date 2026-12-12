package webui

import (
	"context"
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

func (s *server) uploadSchema(w http.ResponseWriter, r *http.Request) {
	const maxFiles, maxBytes = 64, 8 << 20
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		http.Error(w, "use the same origin", http.StatusForbidden)
		return
	}
	session := r.URL.Query().Get("session")
	s.mu.Lock()
	active := s.watches[session]
	s.mu.Unlock()
	if active == nil || !validSession(session) {
		http.Error(w, "use a connected tab", http.StatusConflict)
		return
	}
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
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	schema, err := s.backend.LoadSchema(ctx, root, files)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	current := s.watches[session]
	if current == active {
		active.schema = schema
	}
	s.mu.Unlock()
	if active != current {
		http.Error(w, "event stream changed; load the schema again", http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Types []string `json:"types"`
	}{schema.MessageTypes()})
}
