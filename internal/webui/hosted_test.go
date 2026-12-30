package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

const hostedOrigin = "https://localhost:8443"

type browserLogin struct {
	cookie *http.Cookie
	token  string
}

func (b browserLogin) request(method, path, data string) *http.Request {
	r := httptest.NewRequest(method, hostedOrigin+path, strings.NewReader(data))
	if b.cookie != nil {
		r.AddCookie(b.cookie)
	}
	if method != "GET" {
		r.Header.Set("Origin", hostedOrigin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Katui-Session", b.token)
	}
	return r
}

func checkResponse(t *testing.T, h http.Handler, r *http.Request, status int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s %s: got %d, expected %d and no-store: %.160s", r.Method, r.URL.Path, w.Code, status, w.Body.String())
	}
	return w
}

func sessionLogin(t *testing.T, a *hostedApp, subject string, expires time.Time) browserLogin {
	t.Helper()
	w := httptest.NewRecorder()
	a.begin(w, httptest.NewRequest("GET", hostedOrigin+"/", nil), loginIdentity{User: subject, Name: subject, Expires: expires})
	b := browserLogin{cookie: w.Result().Cookies()[0]}
	b.token = a.lookup(b.request("GET", "/", "")).token
	return b
}

func TestHostedSignInAndRole(t *testing.T) {
	idp := localIssuer(t)
	login, err := newOIDC(t.Context(), idp.cfg)
	if err != nil {
		t.Fatal(err)
	}
	a := newHostedApp(t.Context(), login, idp.cfg.Origin, "test-key", Features{}, nil)
	h := a.routes()
	var visitor browserLogin
	checkResponse(t, h, visitor.request("GET", "/", ""), 302)
	checkResponse(t, h, visitor.request("GET", "/session", ""), 401)
	checkResponse(t, h, visitor.request("POST", "/connect", "{}"), 401)
	checkResponse(t, h, visitor.request("GET", "/events", ""), 404)
	checkResponse(t, h, visitor.request("GET", "/connections", ""), 404)
	checkResponse(t, h, visitor.request("GET", "/workspace/old/events", ""), 401)
	r := visitor.request("GET", "/", "")
	r.Host = "unrecognized.example"
	r.Header.Set("X-Forwarded-Host", "localhost:8443")
	checkResponse(t, h, r, 403)
	for _, probe := range []string{"/healthz", "/readyz"} {
		r = visitor.request("GET", probe, "")
		r.Host = "10.0.0.1"
		checkResponse(t, h, r, 200)
	}

	grant := func(overrides map[string]any, status int, previous browserLogin) browserLogin {
		t.Helper()
		cookie, path := idp.grant(t, login, overrides)
		r := previous.request("GET", path, "")
		r.AddCookie(cookie)
		w := checkResponse(t, h, r, status)
		for _, c := range w.Result().Cookies() {
			if c.Name == a.cookie.Name {
				if status != 303 || !c.Secure || !c.HttpOnly || c.Path != "/" || c.SameSite != http.SameSiteLaxMode || c.Domain != "" || !strings.HasPrefix(c.Name, "__Host-") || !c.Expires.IsZero() || c.MaxAge != 0 || w.Header().Get("Location") != "/" {
					t.Fatal("invalid session cookie or redirect")
				}
				return browserLogin{cookie: c}
			}
		}
		if status == 303 {
			t.Fatal("missing session cookie")
		}
		return browserLogin{}
	}
	grant(map[string]any{"roles": []string{"Another"}}, 403, visitor)
	describe := func(b browserLogin) string {
		t.Helper()
		w := checkResponse(t, h, b.request("GET", "/session", ""), 200)
		var result struct{ User, Session string }
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.User == "" || result.Session == "" || strings.Contains(w.Body.String(), b.cookie.Value) || strings.Contains(w.Body.String(), idp.cfg.ClientSecret) {
			t.Fatal("invalid or leaky login response")
		}
		return result.User
	}
	first := grant(nil, 303, visitor)
	firstScope := describe(first)
	checkResponse(t, h, first.request("GET", "/", ""), 200)
	second := grant(map[string]any{"name": "Renamed"}, 303, first)
	if firstScope != describe(second) || first.cookie.Value == second.cookie.Value {
		t.Fatal("unexpected device scope change or cookie reuse")
	}
	checkResponse(t, h, first.request("GET", "/session", ""), 401)
	other := grant(map[string]any{"sub": "another-user"}, 303, visitor)
	if firstScope == describe(other) {
		t.Fatal("shared device scope across identities")
	}
	r = other.request("GET", "/session", "")
	r.AddCookie(other.cookie)
	checkResponse(t, h, r, 401)
}

func connectBrowser(t *testing.T, h http.Handler, b browserLogin) string {
	t.Helper()
	w := checkResponse(t, h, b.request("POST", "/connect", `{"name":"Same profile","brokers":"broker:9093","password":"private-value"}`), 200)
	var active workspace
	if json.Unmarshal(w.Body.Bytes(), &active) != nil || !strings.HasPrefix(active.URL, "/workspace/") || strings.Contains(w.Body.String(), "private-value") {
		t.Fatal("bad or leaky connect response")
	}
	return active.URL
}

func TestHostedPlaintextPicker(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		a := newHostedApp(t.Context(), nil, hostedOrigin, "", Features{
			AllowPlaintext: enabled, Admin: true, Produce: true,
		}, func(_ context.Context, cfg Connection) (*KafkaSession, error) {
			if !enabled || !cfg.Plaintext {
				t.Fatal("unexpected connector call")
			}
			return &KafkaSession{Backend: &fixture{}, Cluster: "example", Close: func() {}}, nil
		})
		a.kafkaOnly = true
		h := a.routes()
		var visitor browserLogin
		w := checkResponse(t, h, visitor.request("GET", "/session", ""), 200)
		var picker struct {
			Session        string
			AllowPlaintext bool
		}
		if err := json.Unmarshal(w.Body.Bytes(), &picker); err != nil || picker.AllowPlaintext != enabled {
			t.Fatal("picker advertised the wrong transport policy")
		}
		visitor = browserLogin{cookie: w.Result().Cookies()[0], token: picker.Session}
		request := visitor.request("POST", "/connect", `{"name":"anonymous","brokers":"broker:9092","plaintext":true}`)
		if !enabled {
			checkResponse(t, h, request, 403)
			continue
		}
		w = checkResponse(t, h, request, 200)
		active := browserLogin{cookie: w.Result().Cookies()[0]}
		var ws workspace
		if err := json.Unmarshal(w.Body.Bytes(), &ws); err != nil || ws.URL == "" {
			t.Fatal("expected an anonymous workspace")
		}
		checkResponse(t, h, active.request("GET", ws.URL+"connections", ""), 200)
		for _, view := range []string{"acls", "scram"} {
			checkResponse(t, h, active.request("GET", ws.URL+"inventory/"+view, ""), 403)
		}
		for _, path := range []string{"admin/review", "admin/apply", "produce/review", "produce/send"} {
			checkResponse(t, h, active.request("POST", ws.URL+path, "{}"), 404)
		}
		if !a.features.Admin || !a.features.Produce {
			t.Fatal("anonymous session changed write settings for other users")
		}
	}
}

func TestHostedWriteAccess(t *testing.T) {
	idp := localIssuer(t)
	const admin = "Katui.Admin"
	user := []string{"Katui.User"}
	both := []string{"Katui.User", admin}
	enabled := Features{AllowPlaintext: true, AllowPlaintextWrites: true, Produce: true, Admin: true}
	for _, tc := range []struct {
		name                   string
		features               Features
		adminRole              string
		roles                  []string
		wantProduce, wantAdmin bool
	}{
		{"unrestricted", enabled, "", user, true, true},
		{"user", enabled, admin, user, true, false},
		{"admin", enabled, admin, both, true, true},
		{"disabled", Features{AllowPlaintext: true}, admin, both, false, false},
		{"admin only", Features{AllowPlaintext: true, AllowPlaintextWrites: true, Admin: true}, admin, both, false, true},
		{"produce only", Features{AllowPlaintext: true, AllowPlaintextWrites: true, Produce: true}, admin, both, true, false},
		{"TLS only writes", Features{AllowPlaintext: true, Produce: true, Admin: true}, admin, both, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := idp.cfg
			cfg.AdminRole = tc.adminRole
			login, err := newOIDC(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			app := newHostedApp(t.Context(), login, hostedOrigin, "test-key", tc.features,
				func(context.Context, Connection) (*KafkaSession, error) {
					return &KafkaSession{Backend: &fixture{}, Close: func() {}}, nil
				})
			h := app.routes()
			cookie, callback := idp.grant(t, login, map[string]any{"roles": tc.roles})
			var b browserLogin
			r := b.request("GET", callback, "")
			r.AddCookie(cookie)
			w := checkResponse(t, h, r, 303)
			for _, c := range w.Result().Cookies() {
				if c.Name == app.cookie.Name {
					b.cookie = c
				}
			}
			if b.cookie == nil {
				t.Fatal("missing session")
			}
			b.token = app.lookup(b.request("GET", "/", "")).token
			checkResponse(t, h, b.request("POST", "/connect", `{"name":"bad","adminAllowed":true}`), 400)
			checkResponse(t, h, b.request("POST", "/connect", `{"name":"bad","plaintext":true,"allowPlaintextWrites":true}`), 400)
			var ws workspace
			for _, plain := range []bool{false, true} {
				body := fmt.Sprintf(`{"name":"broker","plaintext":%t,"replace":%q}`, plain, ws.URL)
				w := checkResponse(t, h, b.request("POST", "/connect", body), 200)
				if json.Unmarshal(w.Body.Bytes(), &ws) != nil || ws.URL == "" {
					t.Fatal("expected workspace")
				}
				writes := !plain || tc.features.AllowPlaintextWrites
				canAdmin, canProduce := writes && tc.wantAdmin, writes && tc.wantProduce
				checkResponse(t, h, b.request("GET", ws.URL+"admin/fields/topic-info?target=orders", ""), 200)
				fields, inventory := 404, 200
				if canAdmin {
					fields = 200
				} else if plain {
					inventory = 403
				}
				checkResponse(t, h, b.request("GET", ws.URL+"admin/fields/catalog", ""), fields)
				checkResponse(t, h, b.request("POST", ws.URL+"admin/fields/preview", `{"name":"retention.ms","value":"1d"}`), fields)
				for _, view := range []string{"settings", "offsets"} {
					checkResponse(t, h, b.request("GET", ws.URL+"admin/fields/"+view+"?target=orders", ""), fields)
				}
				for _, view := range []string{"acls", "scram"} {
					checkResponse(t, h, b.request("GET", ws.URL+"inventory/"+view, ""), inventory)
				}
				checkHostedCommands(t, h, b, ws.URL, canAdmin, canProduce)
			}
		})
	}
}

// Open an event stream so both review and confirmation run against a live
// browser tab. An authorized request should succeed, even for a producer
// who cannot administer the cluster.
func checkHostedCommands(t *testing.T, h http.Handler, b browserLogin, path string, admin, produce bool) {
	t.Helper()
	const tab = "012345678901234567890123456789ab"
	srv := httptest.NewServer(h)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+path+"events?session="+tab, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = strings.TrimPrefix(hostedOrigin, "https://")
	req.AddCookie(b.cookie)
	stream, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	if stream.StatusCode != 200 {
		t.Fatalf("open tab: %s", stream.Status)
	}
	for _, op := range []struct {
		name, confirm, draft string
		enabled              bool
	}{
		{"produce", "send", `{"topic":"orders","value":"demo"}`, produce},
		{"admin", "apply", `{"action":"topic-delete","target":"orders"}`, admin},
	} {
		status := 404
		if op.enabled {
			status = 200
		}
		post := func(action, body string) *httptest.ResponseRecorder {
			return checkResponse(t, h, b.request("POST", path+op.name+"/"+action, body), status)
		}
		res := post("review", fmt.Sprintf(`{"session":%q,"draft":%s}`, tab, op.draft))
		var review struct{ Token string }
		if op.enabled && (json.Unmarshal(res.Body.Bytes(), &review) != nil || review.Token == "") {
			t.Fatalf("missing %s review token", op.name)
		}
		body := fmt.Sprintf(`{"session":%q,"token":%q}`, tab, review.Token)
		if op.name == "admin" {
			body = fmt.Sprintf(`{"session":%q,"token":%q,"confirm":"orders"}`, tab, review.Token)
		}
		post(op.confirm, body)
	}
}

func TestKafkaOnlyPicker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		opened := 0
		var closed atomic.Int32
		a := newHostedApp(t.Context(), nil, hostedOrigin, "", Features{}, func(_ context.Context, cfg Connection) (*KafkaSession, error) {
			opened++
			if cfg.Password != "correct" {
				return nil, errors.New("Kafka authentication failed")
			}
			return &KafkaSession{Backend: &fixture{}, Cluster: "example", Close: func() { closed.Add(1) }}, nil
		})
		a.kafkaOnly = true
		h := a.routes()
		var visitor browserLogin
		checkResponse(t, h, visitor.request("GET", "/", ""), 200)
		checkResponse(t, h, visitor.request("GET", "/import-profile.js", ""), 200)
		checkResponse(t, h, visitor.request("GET", "/oidc/callback", ""), 404)
		checkResponse(t, h, visitor.request("POST", "/connect", "{}"), 401)
		checkResponse(t, h, visitor.request("GET", "/workspace/unknown/", ""), 401)
		picker := func() browserLogin {
			w := checkResponse(t, h, visitor.request("GET", "/session", ""), 200)
			var data struct {
				Session, User string
				KafkaOnly     bool
				Connection    *workspace
			}
			if json.Unmarshal(w.Body.Bytes(), &data) != nil || !data.KafkaOnly || data.Session == "" || data.User != "" || data.Connection != nil {
				t.Fatal("expected empty Kafka-only picker")
			}
			cookies := w.Result().Cookies()
			if len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].Name == a.cookie.Name {
				t.Fatal("expected a separate protected picker cookie")
			}
			return browserLogin{cookie: cookies[0], token: data.Session}
		}
		first, second := picker(), picker()
		if first.token == second.token || len(a.sessions) != 0 || opened != 0 {
			t.Fatal("public picker reused a token or consumed a session")
		}
		const config = `{"name":"example","username":"reader","password":"correct"}`
		mixed := browserLogin{cookie: first.cookie, token: second.token}
		checkResponse(t, h, mixed.request("POST", "/connect", config), 401)
		r := first.request("POST", "/connect", config)
		r.Header.Set("Origin", "https://untrusted.example")
		checkResponse(t, h, r, 403)
		r = first.request("POST", "/connect", config)
		r.Header.Set("Content-Type", "text/plain")
		checkResponse(t, h, r, 415)
		bad := checkResponse(t, h, first.request("POST", "/connect", `{"name":"bad"}`), 502)
		synctest.Wait()
		if len(bad.Result().Cookies()) != 0 || len(a.sessions) != 0 || opened != 1 {
			t.Fatal("failed login retained a session or invalid request reached Kafka")
		}
		open := func(b browserLogin) (browserLogin, string) {
			w := checkResponse(t, h, b.request("POST", "/connect", config), 200)
			cookies := w.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Name != a.cookie.Name || cookies[0].Value == b.token {
				t.Fatal("expected a fresh workspace cookie")
			}
			active := browserLogin{cookie: cookies[0]}
			response := checkResponse(t, h, active.request("GET", "/session", ""), 200)
			var data struct {
				Session    string
				Connection workspace
			}
			if json.Unmarshal(response.Body.Bytes(), &data) != nil || data.Session == "" || data.Session == b.token ||
				data.Connection.URL == "" || strings.Contains(response.Body.String(), "correct") {
				t.Fatal("invalid workspace session")
			}
			active.token = data.Session
			return active, data.Connection.URL
		}
		alice, path := open(first)
		bob, other := open(second)
		// A second tab may have submitted before receiving the first response.
		checkResponse(t, h, first.request("POST", "/connect", config), 409)
		if opened != 3 {
			t.Fatal("stale picker submission created an orphaned Kafka connection")
		}
		checkResponse(t, h, first.request("GET", path+"connections", ""), 401)
		checkResponse(t, h, bob.request("GET", path+"connections", ""), 401)
		checkResponse(t, h, alice.request("GET", path+"connections", ""), 200)
		checkResponse(t, h, alice.request("POST", path+"produce/send", "{}"), 404)
		checkResponse(t, h, alice.request("POST", path+"admin/apply", "{}"), 404)
		checkResponse(t, h, alice.request("POST", "/disconnect", fmt.Sprintf(`{"url":%q}`, path)), 204)
		synctest.Wait()
		if len(a.sessions) != 1 || closed.Load() != 1 {
			t.Fatal("disconnect did not end exactly one session")
		}
		_, fresh := open(first)
		if fresh == path {
			t.Fatal("reconnected picker reused the old workspace")
		}
		checkResponse(t, h, alice.request("GET", path+"connections", ""), 401)
		checkResponse(t, h, bob.request("GET", other+"connections", ""), 200)
		time.Sleep(time.Hour)
		synctest.Wait()
		if len(a.sessions) != 0 || closed.Load() != 3 {
			t.Fatal("expired Kafka session was not closed")
		}
	})
}

func TestHostedSwitchCluster(t *testing.T) {
	for _, kafkaOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("kafkaOnly=%t", kafkaOnly), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var closed atomic.Int32
				app := newHostedApp(t.Context(), nil, hostedOrigin, "key", Features{Admin: true, Produce: true, AllowPlaintext: true}, func(_ context.Context, cfg Connection) (*KafkaSession, error) {
					if cfg.Name == "unavailable" {
						return nil, errors.New("unavailable")
					}
					return &KafkaSession{Backend: &fixture{}, Cluster: cfg.Name, Close: func() { closed.Add(1) }}, nil
				})
				app.kafkaOnly = kafkaOnly
				h := app.routes()
				b := sessionLogin(t, app, "alice", time.Now().Add(time.Hour))
				old := connectBrowser(t, h, b)
				switchTo := func(name string, want int) *httptest.ResponseRecorder {
					body := fmt.Sprintf(`{"replace":%q,"name":%q,"plaintext":true}`, old, name)
					return checkResponse(t, h, b.request("POST", "/connect", body), want)
				}
				switchTo("unavailable", 502)
				checkResponse(t, h, b.request("GET", old+"connections", ""), 200)
				synctest.Wait()
				if closed.Load() != 0 {
					t.Fatal("failed switch closed the current client")
				}
				w := switchTo("second", 200)
				var next workspace
				if json.Unmarshal(w.Body.Bytes(), &next) != nil || next.Name != "second" || next.URL == old || len(w.Result().Cookies()) != 0 {
					t.Fatal("switch did not replace just the workspace")
				}
				synctest.Wait()
				if closed.Load() != 1 {
					t.Fatal("old client was not closed exactly once")
				}
				checkResponse(t, h, b.request("GET", old+"connections", ""), 401)
				switchTo("stale", 409)
				checkResponse(t, h, b.request("POST", "/disconnect", fmt.Sprintf(`{"url":%q}`, old)), 409)
				checkResponse(t, h, b.request("GET", next.URL+"connections", ""), 200)
				checkResponse(t, h, b.request("POST", next.URL+"admin/apply", "{}"), 404)
				checkResponse(t, h, b.request("POST", next.URL+"produce/send", "{}"), 404)
			})
		})
	}
}

func TestDisconnectDuringClusterSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		var closed atomic.Int32
		app := newHostedApp(t.Context(), nil, hostedOrigin, "key", Features{}, func(ctx context.Context, cfg Connection) (*KafkaSession, error) {
			if cfg.Name == "slow" {
				close(started)
				<-ctx.Done()
			}
			return &KafkaSession{Backend: &fixture{}, Close: func() { closed.Add(1) }}, nil
		})
		h := app.routes()
		b := sessionLogin(t, app, "alice", time.Now().Add(time.Hour))
		old := connectBrowser(t, h, b)
		body := fmt.Sprintf(`{"replace":%q,"name":"slow"}`, old)
		w := httptest.NewRecorder()
		go h.ServeHTTP(w, b.request("POST", "/connect", body))
		<-started
		pending := checkResponse(t, h, b.request("GET", "/session", ""), 200)
		var state struct {
			Connecting bool
			Connection *workspace
		}
		if err := json.Unmarshal(pending.Body.Bytes(), &state); err != nil || !state.Connecting || state.Connection == nil || state.Connection.URL != old {
			t.Fatal("session must distinguish a pending switch from a failed switch")
		}
		checkResponse(t, h, b.request("GET", old+"connections", ""), 200)
		checkResponse(t, h, b.request("POST", "/connect", body), 409)
		checkResponse(t, h, b.request("POST", "/disconnect", fmt.Sprintf(`{"url":%q}`, old)), 204)
		synctest.Wait()
		if w.Code != 401 || closed.Load() != 2 {
			t.Fatalf("late handshake after disconnect: status %d, closed %d", w.Code, closed.Load())
		}
		after := checkResponse(t, h, b.request("GET", "/session", ""), 200)
		if strings.Contains(after.Body.String(), `"connecting":true`) {
			t.Fatal("session still reports a pending switch after cancellation")
		}
		checkResponse(t, h, b.request("POST", "/connect", body), 409)
	})
}

func TestHostedWorkspaceIsolation(t *testing.T) {
	var opened atomic.Int32
	a := newHostedApp(t.Context(), nil, hostedOrigin, "key", Features{}, func(ctx context.Context, c Connection) (*KafkaSession, error) {
		return &KafkaSession{Backend: &fixture{}, Cluster: fmt.Sprint(opened.Add(1) % 2), Close: func() {}}, nil
	})
	h := a.routes()
	login := func() browserLogin { return sessionLogin(t, a, "same-subject", time.Now().Add(time.Hour)) }
	first, second := login(), login()
	for _, body := range []string{`{"name":"a","ca_file":"/server/secrets"}`, `{"name":"b","insecure_skip_verify":true}`, `{"name":"c"}{}`, `{"name":" "}`, `{"name":"x","key":"` + strings.Repeat("k", 1<<20) + `"}`} {
		checkResponse(t, h, first.request("POST", "/connect", body), 400)
	}
	for _, origin := range []string{"https://other.example", "null", ""} {
		r := first.request("POST", "/connect", `{"name":"a"}`)
		r.Header.Set("Origin", origin)
		checkResponse(t, h, r, 403)
	}
	stale := browserLogin{cookie: second.cookie, token: first.token}
	for _, path := range []string{"/logout", "/connect", "/disconnect"} {
		checkResponse(t, h, stale.request("POST", path, "{}"), 401)
	}
	r := first.request("POST", "/connect", "{}")
	r.Header.Set("Content-Type", "text/plain")
	checkResponse(t, h, r, 415)
	if opened.Load() != 0 {
		t.Fatal("invalid request reached connector")
	}
	path, other := connectBrowser(t, h, first), connectBrowser(t, h, second)
	scope := func(b browserLogin) string {
		w := checkResponse(t, h, b.request("GET", "/session", ""), 200)
		var session struct{ Connection workspace }
		if err := json.Unmarshal(w.Body.Bytes(), &session); err != nil || session.Connection.SchemaScope == "" {
			t.Fatal("missing schema scope")
		}
		return session.Connection.SchemaScope
	}
	originalScope := scope(first)
	if scope(second) == originalScope {
		t.Fatal("profile name collision shared schemas across clusters")
	}
	if path == other {
		t.Fatal("shared workspace URL")
	}
	checkResponse(t, h, first.request("POST", "/connect", `{"name":"attempt"}`), 409)
	for _, endpoint := range []string{"", "events", "connections", "admin/fields/topic-info?target=test", "inventory/clusters", "payload"} {
		checkResponse(t, h, second.request("GET", path+endpoint, ""), 401)
	}
	for _, endpoint := range []string{"admin/apply", "produce/send", "schema", "payload/inspect"} {
		checkResponse(t, h, second.request("POST", path+endpoint, "{}"), 401)
	}
	checkResponse(t, h, first.request("GET", path+"connections", ""), 200)
	checkResponse(t, h, first.request("POST", path+"admin/apply", "{}"), 404)
	checkResponse(t, h, first.request("POST", path+"produce/send", "{}"), 404)
	r = first.request("PUT", path+"watch", "{}")
	r.Header.Set("Origin", "https://other.example")
	checkResponse(t, h, r, 403)
	disconnect := fmt.Sprintf(`{"url":%q}`, path)
	checkResponse(t, h, first.request("POST", "/disconnect", disconnect), 204)
	newPath := connectBrowser(t, h, first)
	if scope(first) != originalScope {
		t.Fatal("schema scope changed after reconnect")
	}
	checkResponse(t, h, first.request("POST", "/disconnect", disconnect), 409)
	checkResponse(t, h, first.request("GET", path+"connections", ""), 401)
	checkResponse(t, h, first.request("GET", newPath+"connections", ""), 200)
	w := checkResponse(t, h, first.request("POST", "/logout", "{}"), 204)
	if cookies := w.Result().Cookies(); len(cookies) != 1 || cookies[0].MaxAge >= 0 {
		t.Fatal("session cookie not cleared")
	}
	checkResponse(t, h, first.request("GET", newPath+"connections", ""), 401)
	checkResponse(t, h, second.request("GET", other+"connections", ""), 200)
	if opened.Load() != 3 {
		t.Fatal("unexpected extra connections")
	}
}

func TestHostedReviewTokensStayWithTheirLogin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app := newHostedApp(t.Context(), nil, hostedOrigin, "key", Features{Admin: true, Produce: true},
			func(context.Context, Connection) (*KafkaSession, error) {
				return &KafkaSession{Backend: &fixture{}, Close: func() {}}, nil
			})
		h := app.routes()
		// Force both clients to use an identical browser-generated tab ID.
		const tab = "0123456789abcdef0123456789abcdef"
		open := func(user string) (browserLogin, string) {
			b := sessionLogin(t, app, user, time.Now().Add(time.Hour))
			path := connectBrowser(t, h, b)
			go h.ServeHTTP(httptest.NewRecorder(), b.request("GET", path+"events?session="+tab, ""))
			synctest.Wait()
			return b, path
		}
		alice, path := open("alice")
		bob, other := open("bob")
		for _, op := range []struct{ review, apply string }{{"admin/review", "admin/apply"}, {"produce/review", "produce/send"}} {
			body := fmt.Sprintf(`{"session":"%s","draft":{"topic":"orders","target":"orders"}}`, tab)
			w := checkResponse(t, h, alice.request("POST", path+op.review, body), 200)
			var review struct{ Token string }
			if err := json.Unmarshal(w.Body.Bytes(), &review); err != nil || review.Token == "" {
				t.Fatal("missing token")
			}
			submit := fmt.Sprintf(`{"session":"%s","token":"%s","confirm":"orders"}`, tab, review.Token)
			checkResponse(t, h, bob.request("POST", path+op.apply, submit), 401)
			checkResponse(t, h, bob.request("POST", other+op.apply, submit), 409)
			checkResponse(t, h, alice.request("POST", path+op.apply, submit), 200)
			checkResponse(t, h, alice.request("POST", path+op.apply, submit), 409)
		}
		for _, b := range []browserLogin{alice, bob} {
			checkResponse(t, h, b.request("POST", "/logout", "{}"), 204)
		}
		synctest.Wait()
	})
}

func TestHostedShutdownDuringHandshake(t *testing.T) {
	for _, op := range []string{"disconnect", "logout"} {
		t.Run(op, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				started, closed := make(chan struct{}), make(chan struct{})
				app := newHostedApp(t.Context(), nil, hostedOrigin, "key", Features{}, func(ctx context.Context, _ Connection) (*KafkaSession, error) {
					close(started)
					<-ctx.Done()
					return &KafkaSession{Backend: &fixture{}, Close: func() { close(closed) }}, nil
				})
				b := sessionLogin(t, app, "alice", time.Now().Add(time.Hour))
				h := app.routes()
				w := httptest.NewRecorder()
				go h.ServeHTTP(w, b.request("POST", "/connect", `{"name":"connecting"}`))
				<-started
				checkResponse(t, h, b.request("POST", "/connect", `{"name":"again"}`), 409)
				checkResponse(t, h, b.request("POST", "/"+op, "{}"), 204)
				<-closed
				synctest.Wait()
				if w.Code != 401 {
					t.Fatalf("late handshake succeeded: %d", w.Code)
				}
				if op == "disconnect" {
					connectState := checkResponse(t, h, b.request("GET", "/session", ""), 200)
					if strings.Contains(connectState.Body.String(), "connection") {
						t.Fatal("late workspace published")
					}
				}
			})
		})
	}
}

func TestHostedExpiryStopsStreams(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stopped, closed := make(chan struct{}), make(chan struct{})
		app := newHostedApp(t.Context(), nil, hostedOrigin, "key", Features{}, func(ctx context.Context, c Connection) (*KafkaSession, error) {
			return &KafkaSession{Backend: &fixture{stopped: stopped}, Close: func() { close(closed) }}, nil
		})
		h := app.routes()
		b := sessionLogin(t, app, "alice", time.Now().Add(time.Minute))
		path := connectBrowser(t, h, b)
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.ServeHTTP(httptest.NewRecorder(), b.request("GET", path+"events?topic=orders&partition=1", ""))
		}()
		synctest.Wait()
		time.Sleep(time.Minute)
		<-stopped
		<-closed
		<-done
		synctest.Wait()
		if len(app.sessions) != 0 {
			t.Error("expired session retained")
		}
		checkResponse(t, h, b.request("GET", path+"connections", ""), 401)
	})
}
