package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type schemaFixture struct {
	fixture
	load func(string) Schema
}

func (f *schemaFixture) LoadSchema(_ context.Context, root string, files map[string][]byte) (Schema, error) {
	return f.load(string(files[root])), nil
}

func (f *schemaFixture) PrepareProduce(_ context.Context, _ Draft, schema Schema) (ProduceReview, error) {
	return ProduceReview{Summary: schema.MessageTypes()[0]}, nil
}

type namedSchema string

func (name namedSchema) MessageTypes() []string { return []string{string(name)} }
func (name namedSchema) Decode(context.Context, []byte, []string, InspectOptions) (Inspection, error) {
	return Inspection{Text: string(name)}, nil
}

const schemaTab = "01234567890123456789012345678901"

func schemaUpload(t *testing.T, name string, preview bool) *http.Request {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("root", "sample.proto"); err != nil {
		t.Fatal(err)
	}
	if err := form.WriteField("file:sample.proto", name); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	path := "/schema?session=" + schemaTab
	if preview {
		path += "&preview=1"
	}
	r := httptest.NewRequest(http.MethodPost, path, &body)
	r.Header.Set("Content-Type", form.FormDataContentType())
	return r
}

func TestSchemaPreviewAndApply(t *testing.T) {
	f := &schemaFixture{load: func(name string) Schema { return namedSchema(name) }}
	s := newServer(t.Context(), f, time.Minute, Features{Produce: true})
	tab, leave := s.register(t.Context(), schemaTab)
	defer leave()
	const other = "11111111111111111111111111111111"
	_, leaveOther := s.register(t.Context(), other)
	defer leaveOther()
	s.retain(tab, 1, []Record{{Offset: "0", ValueBytes: 1, Payload: &Payload{
		Open:    func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("v")), nil },
		Release: func() {},
	}}})
	router := s.routes()
	load := func(name string, preview bool) string {
		t.Helper()
		res := httptest.NewRecorder()
		router.ServeHTTP(res, schemaUpload(t, name, preview))
		var reply struct {
			ID    string
			Types []string
		}
		if json.Unmarshal(res.Body.Bytes(), &reply) != nil || reply.ID == "" || len(reply.Types) != 1 || reply.Types[0] != name {
			t.Fatalf("load %q: %d %s", name, res.Code, res.Body)
		}
		return reply.ID
	}
	post := func(path, body string, code int, want string) {
		t.Helper()
		res := httptest.NewRecorder()
		router.ServeHTTP(res, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		if res.Code != code || !strings.Contains(res.Body.String(), want) {
			t.Fatalf("POST %s %s: got %d %s, want %d %q", path, body, res.Code, res.Body, code, want)
		}
	}
	apply := func(tab, id string, producer bool, code int) {
		t.Helper()
		post("/schema/apply", fmt.Sprintf(`{"session":%q,"id":%q,"producer":%t}`, tab, id, producer), code, "")
	}
	inspect := func(id string, code int, want string) {
		t.Helper()
		for _, mode := range []string{"proto", "auto", "auto-compare"} {
			expected := want
			if id == "" && mode != "proto" {
				// Without an explicit schema ID, Auto must not silently pick
				// the previous topic's schema, even if it is still in this tab.
				expected = "{}"
			}
			post("/payload/inspect", fmt.Sprintf(`{"session":%q,"reader":1,"offset":"0","mode":%q,"schema_id":%q}`, schemaTab, mode, id), code, expected)
		}
	}
	review := func(id string, code int, want string) {
		t.Helper()
		post("/produce/review", fmt.Sprintf(`{"session":%q,"schema_id":%q,"draft":{"proto_type":"Event"}}`, schemaTab, id), code, want)
	}
	old := load("Original", false)
	canceled := load("Canceled", true)
	inspect(old, http.StatusOK, "Original")
	inspect(canceled, http.StatusConflict, "")
	apply(other, canceled, false, http.StatusConflict)

	writer := load("Writer", true)
	apply(schemaTab, canceled, false, http.StatusConflict)
	apply(schemaTab, writer, true, http.StatusNoContent)
	review(writer, http.StatusOK, "Writer")
	inspect(writer, http.StatusConflict, "")
	inspect(old, http.StatusOK, "Original")

	reader := load("Reader", true)
	apply(schemaTab, reader, false, http.StatusNoContent)
	inspect(reader, http.StatusOK, "Reader")
	inspect("", http.StatusOK, "Reader")
	inspect(old, http.StatusConflict, "")
	review(old, http.StatusConflict, "")
	review(writer, http.StatusOK, "Writer")
	apply(schemaTab, reader, true, http.StatusNoContent)
	review(writer, http.StatusConflict, "")
	load("NewReader", false)
	review(reader, http.StatusOK, "Reader")
}

func TestSchemaEarlierUploadCannotReplaceNewerSelection(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	f := &schemaFixture{load: func(name string) Schema {
		if name == "Slow" {
			close(started)
			<-release
		}
		return namedSchema(name)
	}}
	s := newServer(t.Context(), f, time.Minute, Features{})
	active, leave := s.register(t.Context(), schemaTab)
	defer leave()
	router := s.routes()
	first := schemaUpload(t, "Slow", false)
	got := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		router.ServeHTTP(got, first)
	}()
	select {
	case <-started:
	case <-done:
		t.Fatalf("upload failed before reaching the loader: %s", got.Body)
	}
	second := httptest.NewRecorder()
	router.ServeHTTP(second, schemaUpload(t, "Latest", false))
	close(release)
	<-done
	if got.Code != http.StatusConflict || second.Code != http.StatusOK || active.schemas.inspector.schema != namedSchema("Latest") {
		t.Fatalf("old %d, new %d, active %v", got.Code, second.Code, active.schemas.inspector)
	}
}
