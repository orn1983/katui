package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestHostedAudit(t *testing.T) {
	idp := localIssuer(t)
	login, err := newOIDC(t.Context(), idp.cfg)
	if err != nil {
		t.Fatal(err)
	}
	app := newHostedApp(t.Context(), login, hostedOrigin, "private-key", Features{AllowPlaintext: true},
		func(_ context.Context, c Connection) (*KafkaSession, error) {
			if !c.Plaintext {
				return nil, errors.New("private-broker-error")
			}
			return &KafkaSession{Backend: &fixture{}, Cluster: "cluster-1", ClusterID: "cluster-1", Principal: "anonymous", Close: func() {}}, nil
		})
	var logs bytes.Buffer
	h := auditRequests(slog.New(slog.NewJSONHandler(&logs, nil)), app.routes())
	var b browserLogin
	forbidden := []string{"private-", "X-Katui-Session", "state=", "code=", "/workspace/"}
	request := func(r *http.Request, status int, want map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		logs.Reset()
		r.Header.Set("Authorization", "private-bearer")
		r.Header.Set("X-Forwarded-User", "private-forged")
		w := checkResponse(t, h, r, status)
		events := decodeAudit(t, logs.String())
		event := events[len(events)-1]
		if event["msg"] != "katui-web action" || event["status"] != float64(status) || event["duration_ms"] == nil || event["request_id"] == "" {
			t.Fatalf("missing HTTP audit record for %d: %q", status, logs.String())
		}
		if r.URL.Path == "/connect" && (status == 200 || status == 502) {
			if len(events) != 2 || events[0]["msg"] != "katui-web kafka operation" ||
				events[0]["operation"] != "connect" || events[0]["request_id"] != event["request_id"] ||
				events[0]["cluster_name"] != event["cluster_name"] || events[0]["cluster_id"] != event["cluster_id"] ||
				!reflect.DeepEqual(events[0]["bootstrap_brokers"], event["bootstrap_brokers"]) {
				t.Fatalf("wrong Kafka connect audit: %q", logs.String())
			}
		}
		for key, value := range want {
			if !reflect.DeepEqual(event[key], value) {
				t.Fatalf("expected %s=%v, got %s", key, value, logs.String())
			}
		}
		for _, secret := range forbidden {
			if secret != "" && strings.Contains(logs.String(), secret) {
				t.Fatalf("sensitive input in audit log: %s", logs.String())
			}
		}
		return w
	}

	request(b.request("GET", "/oidc/callback?code=private-code&state=private-state", ""), 401,
		map[string]any{"actor": nil, "outcome": "denied"})
	for _, allowed := range []bool{false, true} {
		roles := []string{}
		if allowed {
			roles = append(roles, "Katui.User")
		}
		flow, path := idp.grant(t, login, map[string]any{"preferred_username": "alice@example.org", "roles": roles})
		r := b.request("GET", path, "")
		r.AddCookie(flow)
		forbidden = append(forbidden, flow.Value, r.URL.Query().Get("code"), r.URL.Query().Get("state"))
		want := map[string]any{"auth": "oidc", "actor": "alice@example.org", "subject": "subject1", "route": "/oidc/callback"}
		if !allowed {
			want["reason"] = "missing_role"
			request(r, 403, want)
			continue
		}
		want["outcome"] = "signed_in"
		w := request(r, 303, want)
		for _, c := range w.Result().Cookies() {
			if c.Name == app.cookie.Name {
				b.cookie = c
			}
		}
	}
	s := app.lookup(b.request("GET", "/", ""))
	if s == nil {
		t.Fatal("missing login")
	}
	b.token = s.token
	forbidden = append(forbidden, s.token, b.cookie.Value, s.identity.User)
	w := request(b.request("POST", "/connect", `{"name":"dev","brokers":"DEV-01.example.org:9092","plaintext":true}`), 200,
		map[string]any{"auth": "oidc", "actor": "alice@example.org", "cluster": "cluster-1", "cluster_id": "cluster-1", "cluster_name": "dev", "bootstrap_brokers": []any{"dev-01.example.org:9092"}, "kafka_principal": "anonymous", "admin": false})
	var ws workspace
	if err := json.Unmarshal(w.Body.Bytes(), &ws); err != nil || ws.URL == "" {
		t.Fatal("missing workspace")
	}
	forbidden = append(forbidden, ws.SchemaScope, ws.URL)
	request(b.request("GET", ws.URL+"admin/fields/topic-info?target=orders&ignored=private-value", ""), 200,
		map[string]any{"subject": "subject1", "actor": "alice@example.org", "cluster": "cluster-1", "cluster_name": "dev", "topic": "orders", "route": "/admin/fields/topic-info"})
	request(b.request("POST", ws.URL+"admin/apply", `{"password":"private-scram"}`), 404,
		map[string]any{"actor": "alice@example.org", "outcome": "denied", "cluster": "cluster-1"})
	request(b.request("GET", "/workspace/private-stale/events", ""), 401,
		map[string]any{"actor": "alice@example.org", "cluster": nil, "kafka_principal": nil})
	request(b.request("POST", "/connect", fmt.Sprintf(`{"name":"other-dev","brokers":"DEV-02.example.org, kafka://private-user:private-password@broker:9092","username":"private-user","password":"private-password","cert":"private-pem","key":"private-key","replace":%q}`, ws.URL)), 502,
		map[string]any{"actor": "alice@example.org", "cluster": nil, "previous_cluster": "cluster-1", "cluster_name": "other-dev", "bootstrap_brokers": []any{"dev-02.example.org:9092"}, "outcome": "failed"})
	request(b.request("POST", "/logout", "{}"), 204, map[string]any{"actor": "alice@example.org", "cluster": "cluster-1"})
	request(b.request("GET", ws.URL+"inventory/acls", ""), 401, map[string]any{"actor": nil, "subject": nil})
}

func TestAuditRouting(t *testing.T) {
	var log bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&log, nil))
	h := auditRequests(logger, clusterRoutes(t.Context(), Features{OnDemand: true}, []Cluster{
		{Name: "local", Backend: &fixture{}}, {Name: "user:secret@host", Backend: &fixture{}},
	}))
	for _, path := range []string{"/clusters/0/healthz", "/clusters/0/readyz", "/clusters/0/app.js", "/style.css"} {
		log.Reset()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
		if log.Len() != 0 {
			t.Fatalf("unexpected probe/asset event for %s: %s", path, log.String())
		}
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/clusters/1/inventory/clusters", nil))
	if !strings.Contains(log.String(), `"cluster":"profile-2"`) || strings.Contains(log.String(), "secret") {
		t.Fatalf("invalid local attribution: %s", log.String())
	}
	log.Reset()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("SECRET", "/secret?token=secret", nil))
	if !strings.Contains(log.String(), `"route":"unknown"`) || strings.Contains(strings.ToLower(log.String()), "secret") {
		t.Fatalf("logged untrusted method or path: %s", log.String())
	}
}

func TestKafkaOnlyAuditUsesVerifiedPrincipal(t *testing.T) {
	app := newHostedApp(t.Context(), nil, hostedOrigin, "", Features{},
		func(_ context.Context, c Connection) (*KafkaSession, error) {
			if c.Password != "private-password" {
				return nil, errors.New("private-connection-error")
			}
			return &KafkaSession{Backend: &fixture{}, Cluster: "test-cluster", Principal: "verified-user", Close: func() {}}, nil
		})
	app.kafkaOnly = true
	var logs bytes.Buffer
	h := auditRequests(slog.New(slog.NewJSONHandler(&logs, nil)), app.routes())
	var b browserLogin
	form := checkResponse(t, h, b.request("GET", "/session", ""), 200)
	b.cookie = form.Result().Cookies()[0]
	b.token = b.cookie.Value
	logs.Reset()
	checkResponse(t, h, b.request("POST", "/connect", `{"name":"https://private-user:private-pw@host","username":"unverified"}`), 502)
	if strings.Contains(logs.String(), "actor") || strings.Contains(logs.String(), "unverified") || strings.Contains(logs.String(), "private-") {
		t.Fatalf("attributed an unverified identity: %s", logs.String())
	}
	logs.Reset()
	w := checkResponse(t, h, b.request("POST", "/connect", `{"name":"dev","password":"private-password"}`), 200)
	b.cookie = w.Result().Cookies()[0]
	ws := app.lookup(b.request("GET", "/", "")).active
	checkResponse(t, h, b.request("GET", ws.URL+"inventory/clusters", ""), 200)
	if strings.Count(logs.String(), `"actor":"verified-user"`) != 4 ||
		strings.Contains(logs.String(), "private-") || strings.Contains(logs.String(), b.cookie.Value) {
		t.Fatalf("missing or unsafe Kafka identity: %s", logs.String())
	}
}

func decodeAudit(t *testing.T, log string) []map[string]any {
	t.Helper()
	var events []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(log), "\n") {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("invalid audit JSON: %v: %s", err, line)
		}
		events = append(events, event)
	}
	return events
}

func TestAuditBootstrapBrokers(t *testing.T) {
	got := auditBootstrapBrokers("Dev.Example:9094, dev-2, [2001:db8::1]:9093, 2001:db8::2, invalid:0, user:secret@dev:9092, https://dev:9092, bad:0092")
	want := []string{"dev.example:9094", "dev-2:9092", "[2001:db8::1]:9093", "[2001:db8::2]:9092"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
