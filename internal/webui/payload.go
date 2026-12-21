package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/orn1983/katui/internal/fieldformat"
)

const retainedRecords = 200

type Payload struct {
	Open       func() (io.ReadCloser, error)
	Release    func()
	ProtoHints []string
}

type InspectOptions struct {
	Mode         string            `json:"mode"`
	Delimiter    string            `json:"delimiter"`
	Columns      []string          `json:"columns,omitempty"`
	Header       bool              `json:"header"`
	Type         string            `json:"type"`
	Fallback     string            `json:"fallback"`
	Framing      string            `json:"framing"`
	FieldFormats map[string]string `json:"field_formats,omitempty"`
}

type TreeNode struct {
	Label    string               `json:"label"`
	Kind     string               `json:"kind"`
	Children []TreeNode           `json:"children,omitempty"`
	Format   *fieldformat.Choices `json:"format,omitempty"`
}

type Inspection struct {
	Format  string     `json:"format,omitempty"`
	Tree    *TreeNode  `json:"tree,omitempty"`
	Columns []string   `json:"columns,omitempty"`
	Rows    [][]string `json:"rows,omitempty"`
	Notice  string     `json:"notice,omitempty"`
	Text    string     `json:"text,omitempty"`
}

type payloadKey struct {
	reader    uint32
	partition int32
	offset    string
}

type retainedPayload struct {
	key     payloadKey
	payload *Payload
	size    int
}

func (s *server) retain(active *watch, reader uint32, records []Record) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range records {
		active.payloads = append(active.payloads, retainedPayload{
			key: payloadKey{reader, row.Partition, row.Offset}, payload: row.Payload, size: row.ValueBytes,
		})
	}
	if extra := len(active.payloads) - retainedRecords; extra > 0 {
		releasePayloads(active.payloads[:extra])
		copy(active.payloads, active.payloads[extra:])
		clear(active.payloads[retainedRecords:])
		active.payloads = active.payloads[:retainedRecords]
	}
}

func (s *server) clearPayloads(active *watch) {
	s.mu.Lock()
	defer s.mu.Unlock()
	releasePayloads(active.payloads)
	active.payloads = nil
}

func releasePayloads(rows []retainedPayload) {
	for _, row := range rows {
		if row.payload != nil {
			row.payload.Release()
		}
	}
}

func (s *server) openPayload(w http.ResponseWriter, session string, key payloadKey) (io.ReadCloser, int, []string, error) {
	auditFields(w, "partition", key.partition)
	if offset, err := strconv.ParseInt(key.offset, 10, 64); err == nil && offset >= 0 {
		auditFields(w, "offset", offset)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if active := s.watches[session]; active != nil {
		for _, row := range active.payloads {
			if row.key == key && row.payload != nil {
				auditFields(w, "topic", auditText(active.readerTopic))
				reader, err := row.payload.Open()
				return reader, row.size, row.payload.ProtoHints, err
			}
		}
	}
	return nil, 0, nil, fmt.Errorf("full value unavailable")
}

func (s *server) downloadPayload(w http.ResponseWriter, r *http.Request) {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		http.Error(w, "use the same origin", http.StatusForbidden)
		return
	}
	query := r.URL.Query()
	partition, err := strconv.ParseInt(query.Get("partition"), 10, 32)
	offset, offsetErr := strconv.ParseInt(query.Get("offset"), 10, 64)
	id, idErr := strconv.ParseUint(query.Get("reader"), 10, 32)
	if err != nil || offsetErr != nil || idErr != nil || partition < 0 || offset < 0 || !validSession(query.Get("session")) {
		http.Error(w, "invalid record", http.StatusBadRequest)
		return
	}
	reader, size, _, err := s.openPayload(w, query.Get("session"), payloadKey{uint32(id), int32(partition), strconv.FormatInt(offset, 10)})
	if err != nil {
		http.Error(w, "full value unavailable", http.StatusNotFound)
		return
	}
	defer reader.Close()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(2 * time.Minute))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=partition-%d-offset-%d.bin", partition, offset))
	w.Header().Set("Content-Length", strconv.Itoa(size))
	if n, err := io.Copy(w, reader); err != nil || n != int64(size) {
		auditOutcome(w, "failed")
	}
}

func (s *server) inspectPayload(w http.ResponseWriter, r *http.Request) {
	const inputLimit = 1 << 20
	var req struct {
		Session   string `json:"session"`
		SchemaID  string `json:"schema_id"`
		Reader    uint32 `json:"reader"`
		Partition int32  `json:"partition"`
		Offset    string `json:"offset"`
		InspectOptions
	}
	// Comparisons carry the topic's field IDs and selected format names.
	if !decodeCommand(w, r, &req, 128<<10) {
		return
	}
	if !validSession(req.Session) || req.Partition < 0 || len(req.Delimiter) > 8 {
		http.Error(w, "invalid inspection options", http.StatusBadRequest)
		return
	}
	var useSchema bool
	switch req.Mode {
	case "proto", "proto-tree", "proto-compare":
		useSchema = true
	case "auto", "auto-compare":
		useSchema = req.SchemaID != ""
	case "json", "tree", "xml", "xml-tree", "csv", "pivot":
	default:
		http.Error(w, "invalid inspection options", http.StatusBadRequest)
		return
	}
	auditFields(w, "format", req.Mode)
	reader, size, hints, err := s.openPayload(w, req.Session, payloadKey{req.Reader, req.Partition, req.Offset})
	if err != nil {
		http.Error(w, "full value unavailable", http.StatusNotFound)
		return
	}
	defer reader.Close()
	if size > inputLimit {
		http.Error(w, "structured inspection supports up to 1 MiB", http.StatusRequestEntityTooLarge)
		return
	}
	data, err := io.ReadAll(io.LimitReader(reader, inputLimit))
	if err != nil || len(data) != size {
		http.Error(w, "could not read the full record", http.StatusGone)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var out Inspection
	if useSchema {
		s.mu.Lock()
		active := s.watches[req.Session]
		var schema Schema
		if active != nil {
			schema = active.schemas.lookup(req.SchemaID, false)
		}
		s.mu.Unlock()
		if schema == nil && req.SchemaID != "" {
			http.Error(w, "schema changed; load the schema again", http.StatusConflict)
			return
		}
		if schema == nil {
			http.Error(w, "load a Protobuf schema first", http.StatusBadRequest)
			return
		}
		out, err = schema.Decode(ctx, data, hints, req.InspectOptions)
	} else {
		out, err = s.backend.Inspect(ctx, data, req.InspectOptions)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
