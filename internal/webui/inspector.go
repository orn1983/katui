package webui

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"os"
	"time"
)

// InspectorCommand intentionally contains no path, cluster selector or schema
// source. A browser can only remember its own tab's active, compiled schema.
type InspectorCommand struct {
	Session       string `json:"session"`
	Topic         string `json:"topic"`
	Action        string `json:"action"`
	SchemaID      string `json:"schema_id"`
	Key           string `json:"key"`
	Suggested     string `json:"suggested"`
	ID            string `json:"id"`
	Matching      bool   `json:"matching"`
	Migration     bool   `json:"migration"`
	JSONColorsOff bool   `json:"json_colors_off"`
	AutoloadLarge bool   `json:"autoload_large"`
	TreeWrap      *bool  `json:"tree_wrap,omitempty"`
	InspectOptions
}

type InspectorSettings struct {
	Mode             string            `json:"mode"`
	Columns          []string          `json:"columns"`
	Delimiter        string            `json:"delimiter"`
	Header           bool              `json:"header"`
	FieldFormats     map[string]string `json:"field_formats"`
	JSONColorsOff    bool              `json:"json_colors_off"`
	AutoloadLarge    bool              `json:"autoload_large"`
	TreeWrap         *bool             `json:"tree_wrap,omitempty"`
	HasPreferences   bool              `json:"has_preferences"`
	Remembered       bool              `json:"remembered"`
	SkipSchemaImport bool              `json:"skip_schema_import,omitempty"`
	Warning          string            `json:"warning,omitempty"`
	Schema           *RememberedSchema `json:"schema,omitempty"`
}

type RememberedSchema struct {
	Compiled Schema   `json:"-"`
	ID       string   `json:"id"`
	Root     string   `json:"root"`
	Types    []string `json:"types"`
	Fallback string   `json:"fallback"`
	Framing  string   `json:"framing"`
}

type inspectorStore interface {
	InspectorPreferences(context.Context, InspectorCommand, Schema) (InspectorSettings, error)
}

func (s *server) inspectorPreferences(w http.ResponseWriter, r *http.Request) {
	store, ok := s.backend.(inspectorStore)
	if !ok || !s.features.SharedInspectors {
		http.NotFound(w, r)
		return
	}
	if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media != "application/json" {
		http.Error(w, "expected JSON", http.StatusUnsupportedMediaType)
		return
	}
	var req InspectorCommand
	if !decodeCommand(w, r, &req, 128<<10) {
		return
	}
	if !validSession(req.Session) {
		http.Error(w, "invalid session", http.StatusBadRequest)
		return
	}
	switch req.Action {
	case "colors", "tree_wrap":
		auditFields(w, "operation", req.Action)
	case "get", "autoload_large", "header", "delimiter", "columns", "mode", "forget", "schema", "fallback", "framing", "field", "import":
		auditFields(w, "operation", req.Action, "topic", auditText(req.Topic))
	}
	s.mu.Lock()
	active := s.watches[req.Session]
	if active == nil {
		s.mu.Unlock()
		http.Error(w, "use a connected tab", http.StatusConflict)
		return
	}
	var schema Schema
	var id string
	switch req.Action {
	case "schema", "fallback", "framing":
		if req.SchemaID == "" || req.SchemaID != active.schemas.inspector.id {
			s.mu.Unlock()
			http.Error(w, "schema changed, apply it again", http.StatusConflict)
			return
		}
		schema = active.schemas.inspector.schema
	case "get":
		// Loading a local schema may compile several imports. A subsequent
		// topic change or manual upload must win even if it finishes first.
		id = rand.Text()
		active.schemas.latestUpload = id
	}
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	result, err := store.InspectorPreferences(ctx, req, schema)
	if err != nil {
		var pathError *os.PathError
		if errors.As(err, &pathError) {
			http.Error(w, "cannot save shared inspector settings, check local file permissions and free space", http.StatusInternalServerError)
			return
		}
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if result.Schema != nil {
		s.mu.Lock()
		if ctx.Err() != nil || active != s.watches[req.Session] || active.schemas.latestUpload != id {
			s.mu.Unlock()
			http.Error(w, "schema load superseded", http.StatusConflict)
			return
		}
		active.schemas.inspector = schemaSlot{id, result.Schema.Compiled}
		s.mu.Unlock()
		result.Schema.ID = id
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
