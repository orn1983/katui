package webui

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestReadAudit(t *testing.T) {
	f := &inspectorFixture{load: func(InspectorCommand, Schema) InspectorSettings { return InspectorSettings{} }}
	s := newServer(t.Context(), f, time.Minute, Features{SharedInspectors: true, anonymous: true})
	tab, leave := s.register(t.Context(), schemaTab)
	defer leave()
	// Stand in for the event stream. The retained payloads must keep the
	// reader's topic even after the user selects another catalog entry.
	tab.reader = make(chan readerCommand, 3)
	tab.readerTopic, tab.readerID = "orders", 7
	const data = "private-record"
	s.retain(tab, 7, []Record{{Partition: 1, Offset: "9007199254740993", ValueBytes: len(data), Payload: &Payload{
		Open:    func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(data)), nil },
		Release: func() {},
	}}})
	var logs bytes.Buffer
	handler := auditRequests(slog.New(slog.NewJSONHandler(&logs, nil)), s.routes())
	check := func(method, path, body string, status int, fields ...string) {
		t.Helper()
		logs.Reset()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "private-token")
		checkResponse(t, handler, r, status)
		line := logs.String()
		if !json.Valid(logs.Bytes()) || strings.Contains(line, "private-") || strings.Contains(line, schemaTab) {
			t.Fatalf("expected one redacted audit event, got %s", line)
		}
		for _, field := range fields {
			if !strings.Contains(line, field) {
				t.Errorf("missing %s in %s", field, line)
			}
		}
	}
	const session = `{"session":"` + schemaTab + `",`
	check("PUT", "/watch", session+`"workspace":"groups","topic":"events","group":"billing","refresh":true}`,
		204, `"workspace":"groups"`, `"group":"billing"`, `"topic":"events"`, `"refresh":true`)
	check("PUT", "/reader", session+`"id":7,"action":"start","options":{"topic":"orders","partitions":[1,0,1],"start":"recent","recent":"25","key":"private-key","value":"private-filter"}}`,
		204, `"outcome":"submitted"`, `"operation":"start"`, `"topic":"orders"`, `"partitions":[0,1]`, `"recent":25`)
	check("PUT", "/reader", session+`"id":7,"action":"pause","options":{"topic":"private-spoof"}}`,
		204, `"operation":"pause"`, `"topic":"orders"`)
	check("PUT", "/reader", session+`"id":6,"action":"stop"}`, 204, `"operation":"stop"`)
	if strings.Contains(logs.String(), `"topic":`) {
		t.Fatal("stale reader command attributed to current topic")
	}
	check("GET", "/payload?reader=7&partition=1&offset=9007199254740993&session="+schemaTab, "",
		200, `"topic":"orders"`, `"partition":1`, `"offset":9007199254740993`)
	check("POST", "/payload/inspect", session+`"reader":7,"partition":1,"offset":"9007199254740993","mode":"json","columns":["private-column"]}`,
		200, `"topic":"orders"`, `"format":"json"`, `"offset":9007199254740993`)
	check("POST", "/payload/inspect", session+`"reader":7,"partition":1,"offset":"private-offset","mode":"tree"}`, 404)
	check("POST", "/inspector", session+`"action":"columns","topic":"orders","columns":["private-column"]}`,
		200, `"operation":"columns"`, `"topic":"orders"`)
	check("GET", "/inventory/acls", "", 403, `"view":"acls"`, `"outcome":"denied"`)

	// HTTP 200 has already been committed if the retained value is truncated during transfer.
	s.retain(tab, 7, []Record{{Offset: "0", ValueBytes: 10, Payload: &Payload{
		Open:    func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("short")), nil },
		Release: func() {},
	}}})
	check("GET", "/payload?reader=7&partition=0&offset=0&session="+schemaTab, "", 200, `"outcome":"failed"`)
}

func TestSchemaAuditOmitsFilenamesAndContents(t *testing.T) {
	s := newServer(t.Context(), &schemaFixture{load: func(name string) Schema { return namedSchema(name) }}, time.Minute, Features{})
	_, leave := s.register(t.Context(), schemaTab)
	defer leave()
	var logs bytes.Buffer
	handler := auditRequests(slog.New(slog.NewJSONHandler(&logs, nil)), s.routes())
	checkResponse(t, handler, schemaUpload(t, "private-schema", true), http.StatusOK)
	line := logs.String()
	if !strings.Contains(line, `"preview":true`) || !strings.Contains(line, `"files":1`) ||
		strings.Contains(line, schemaTab) || strings.Contains(line, "private-schema") || strings.Contains(line, "sample.proto") {
		t.Fatalf("unexpected schema audit: %s", line)
	}
}
