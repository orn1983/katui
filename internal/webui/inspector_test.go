package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type inspectorFixture struct {
	fixture
	load func(InspectorCommand, Schema) InspectorSettings
}

func (f *inspectorFixture) InspectorPreferences(_ context.Context, cmd InspectorCommand, schema Schema) (InspectorSettings, error) {
	return f.load(cmd, schema), nil
}

func inspectorPost(h http.Handler, session, action, id, site string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(InspectorCommand{Session: session, Topic: "orders", Action: action, SchemaID: id})
	req := httptest.NewRequest(http.MethodPost, "/inspector", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", site)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestSharedInspectorsRequireLocalFeatureAndActiveTab(t *testing.T) {
	f := &inspectorFixture{}
	calls := 0
	f.load = func(cmd InspectorCommand, schema Schema) InspectorSettings {
		calls++
		if cmd.Action == "get" {
			return InspectorSettings{Schema: &RememberedSchema{Compiled: namedSchema("private"), Root: "orders.proto", Types: []string{"Order"}}}
		}
		if cmd.Action != "schema" || schema != namedSchema("private") {
			t.Fatalf("wrong active schema: %s %v", cmd.Action, schema)
		}
		return InspectorSettings{}
	}
	if res := inspectorPost(newServer(t.Context(), f, time.Minute, Features{}).routes(), schemaTab, "get", "", "same-origin"); res.Code != http.StatusNotFound {
		t.Fatalf("preferences available by default: %d", res.Code)
	}
	features := Features{SharedInspectors: true, ProfileHistory: &testProfileHistory{"local"}}
	hosted := newHostedApp(t.Context(), nil, "https://example.com", "key", features, nil).features
	if hosted.SharedInspectors || hosted.ProfileHistory != nil {
		t.Fatal("hosted mode enabled server preferences")
	}
	s := newServer(t.Context(), f, time.Minute, features)
	h := s.routes()
	if res := inspectorPost(h, schemaTab, "get", "", "same-origin"); res.Code != http.StatusConflict {
		t.Fatalf("accepted unconnected tab: %d", res.Code)
	}
	one, leave := s.register(t.Context(), schemaTab)
	defer leave()
	const second = "11111111111111111111111111111111"
	_, leaveOther := s.register(t.Context(), second)
	defer leaveOther()
	if res := inspectorPost(h, schemaTab, "get", "", "cross-site"); res.Code != http.StatusForbidden || calls != 0 {
		t.Fatalf("accepted cross-site request: %d, calls=%d", res.Code, calls)
	}
	res := inspectorPost(h, schemaTab, "get", "", "same-origin")
	var settings InspectorSettings
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &settings) != nil || settings.Schema == nil ||
		settings.Schema.ID == "" || strings.Contains(res.Body.String(), "private") {
		t.Fatalf("get response: %d %s", res.Code, res.Body.String())
	}
	id := settings.Schema.ID
	if one.schemas.lookup(id, false) != namedSchema("private") {
		t.Fatal("restored schema was not activated")
	}
	if res := inspectorPost(h, second, "schema", id, "same-origin"); res.Code != http.StatusConflict {
		t.Fatal("accepted another tab's schema")
	}
	if res := inspectorPost(h, schemaTab, "schema", id, "same-origin"); res.Code != http.StatusOK || calls != 2 {
		t.Fatalf("save failed: %d, calls=%d", res.Code, calls)
	}
}

func TestSupersededInspectorLoadCannotReplaceNewSchema(t *testing.T) {
	started, done := make(chan struct{}), make(chan struct{})
	f := &inspectorFixture{load: func(InspectorCommand, Schema) InspectorSettings {
		close(started)
		<-done
		return InspectorSettings{Schema: &RememberedSchema{Compiled: namedSchema("old")}}
	}}
	s := newServer(t.Context(), f, time.Minute, Features{SharedInspectors: true})
	tab, leave := s.register(t.Context(), schemaTab)
	defer leave()
	h := s.routes()
	status := make(chan int, 1)
	go func() { status <- inspectorPost(h, schemaTab, "get", "", "same-origin").Code }()
	<-started
	s.mu.Lock()
	tab.schemas.latestUpload = "newer"
	tab.schemas.inspector = schemaSlot{"newer", namedSchema("new")}
	s.mu.Unlock()
	close(done)
	if <-status != http.StatusConflict || tab.schemas.lookup("newer", false) != namedSchema("new") {
		t.Fatal("delayed restore replaced a manually loaded schema")
	}
}
