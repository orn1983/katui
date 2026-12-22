package webui

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/orn1983/katui/internal/sampling"
)

// Connection is deliberately separate from a local profile. No filenames,
// environment variables, TLS bypasses or server-side credentials are accepted.
type Connection struct {
	Name      string `json:"name"`
	Brokers   string `json:"brokers"`
	Plaintext bool   `json:"plaintext"`
	Mechanism string `json:"mechanism"`
	Username  string `json:"username"`
	Password  string `json:"password"`
	CA        string `json:"ca"`
	Cert      string `json:"cert"`
	Key       string `json:"key"`
}

// Connector checks the credentials using the request context. Errors must be
// safe for the user. The authenticated client lives until Close is called.
type Connector func(context.Context, Connection) (*KafkaSession, error)

type KafkaSession struct {
	Backend
	Principal string // Authenticated SASL user, client certificate fingerprint or anonymous.
	Cluster   string // Broker-reported cluster ID or normalized bootstrap addresses.
	ClusterID string // Set only when the broker returns an ID.
	Close     func()
}

type hostedApp struct {
	ctx       context.Context
	login     *oidcLogin
	kafkaOnly bool
	origin    string
	deviceKey []byte
	cookie    http.Cookie
	features  Features
	connect   Connector
	mu        sync.Mutex
	sessions  map[string]*browserSession
}

// The cookie identifies a login. Each tab still has its own watch within that
// login's workspace. Neither a tab ID nor a workspace URL grants access.
type browserSession struct {
	ctx         context.Context
	cancel      context.CancelFunc
	cookie      http.Cookie
	token       string
	pickerToken string
	identity    loginIdentity
	mu          sync.Mutex
	pending     context.CancelFunc
	active      *workspace
}

type workspace struct {
	audit       auditScope
	Name        string `json:"name"`
	URL         string `json:"url"`
	SchemaScope string `json:"schemaScope"`
	ctx         context.Context
	cancel      context.CancelFunc
	handler     http.Handler
}

// ServeKafkaOnly exposes the connection picker without an identity provider.
// This is an explicit mode and never a fallback for a failed OIDC login.
func ServeKafkaOnly(ctx context.Context, address, origin string, features Features, connect Connector) error {
	u, err := publicOrigin(origin)
	if err != nil {
		return err
	}
	if !LocalAddress(address) && u.Scheme != "https" {
		return errors.New("public URL must use HTTPS for a non-loopback listener")
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	app := newHostedApp(ctx, nil, origin, "", features, connect)
	app.kafkaOnly = true
	return serveHTTP(ctx, address, app.routes())
}

func ServeHosted(ctx context.Context, address string, cfg OIDCConfig, deviceKey string, features Features, connect Connector) error {
	if !LocalAddress(address) && !strings.HasPrefix(cfg.Origin, "https://") {
		return errors.New("public URL must use HTTPS for a non-loopback listener")
	}
	if deviceKey != "" && len(deviceKey) < 32 {
		return errors.New("KATUI_DEVICE_KEY must contain at least 32 bytes")
	}
	if deviceKey == "" {
		deviceKey = cfg.ClientSecret
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	login, err := newOIDC(ctx, cfg)
	if err != nil {
		return err
	}
	app := newHostedApp(ctx, login, cfg.Origin, deviceKey, features, connect)
	return serveHTTP(ctx, address, app.routes())
}

func newHostedApp(ctx context.Context, login *oidcLogin, origin, deviceKey string, features Features, connect Connector) *hostedApp {
	cookie := http.Cookie{Name: "__Host-katui", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
	if strings.HasPrefix(origin, "http://") {
		cookie.Name, cookie.Secure = "katui-local", false
	}
	// As with local profiles, suspend polling when the last tab goes away.
	features.OnDemand = true
	features.SharedInspectors = false
	return &hostedApp{
		ctx: ctx, login: login, origin: origin, deviceKey: []byte(deviceKey), cookie: cookie,
		features: features, connect: connect, sessions: make(map[string]*browserSession),
	}
}

func (a *hostedApp) routes() http.Handler {
	mux := http.NewServeMux()
	if a.login != nil {
		mux.HandleFunc("GET /oidc/callback", a.callback)
	}
	mux.HandleFunc("GET /signed-out", func(w http.ResponseWriter, r *http.Request) {
		if a.kafkaOnly || a.lookup(r) != nil {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		loginPage(w, http.StatusOK, "Signed out of Katui")
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if s := a.lookup(r); s != nil {
			s.bindAudit(w, r.URL.Path)
		} else if !a.kafkaOnly {
			a.login.start(w, r)
			return
		}
		http.ServeFileFS(w, r, assets, "assets/hosted.html")
	})
	files := staticFiles()
	for _, file := range []string{"style.css", "themes.css", "keys.js", "hosted.js", "import-profile.js"} {
		mux.Handle("GET /"+file, files)
	}
	mux.HandleFunc("GET /session", a.authenticated(a.describe))
	mux.HandleFunc("POST /connect", a.authenticated(a.open))
	mux.HandleFunc("POST /disconnect", a.authenticated(a.disconnect))
	mux.HandleFunc("POST /logout", a.authenticated(a.logout))
	mux.HandleFunc("/workspace/", a.authenticated(a.workspace))

	origin, _ := url.Parse(a.origin) // Validated by publicOrigin.
	return withHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only probes may use the pod IP. Do not infer the public origin from
		// proxy headers or redirect callbacks based on incoming Host values.
		if r.Method == http.MethodGet && (r.URL.Path == "/healthz" || r.URL.Path == "/readyz") {
			fmt.Fprintln(w, "ok")
			return
		}
		if !strings.EqualFold(r.Host, origin.Host) {
			http.Error(w, "unrecognized HTTP host", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("Origin") != a.origin {
			http.Error(w, "use the configured origin", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	}))
}

func (a *hostedApp) lookup(r *http.Request) *browserSession {
	cookies := r.CookiesNamed(a.cookie.Name)
	if len(cookies) != 1 {
		return nil
	}
	a.mu.Lock()
	s := a.sessions[cookies[0].Value]
	a.mu.Unlock()
	if s == nil || s.ctx.Err() != nil || !time.Now().Before(s.identity.Expires) {
		return nil
	}
	return s
}

func (a *hostedApp) callback(w http.ResponseWriter, r *http.Request) {
	id, err := a.login.callback(w, r)
	if errors.Is(err, errOIDCRole) {
		auditFields(w, "reason", "missing_role")
		loginPage(w, http.StatusForbidden, "Your account lacks the required Katui application role.")
		return
	}
	if err != nil {
		loginPage(w, http.StatusUnauthorized, "Sign-in failed or expired.")
		return
	}
	a.begin(w, r, id)
}

func loginPage(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><html lang="en"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Katui · Sign in</title><link rel="stylesheet" href="/style.css">
<body class="picker-page hosted-page"><main class="pane"><header class="pane-head"><span class="brand">katui</span></header>
<section class="topic-header"><h1>%s</h1><form action="/"><button class="primary-action">Sign in again</button></form></section></main></body></html>`, html.EscapeString(message))
}

func (a *hostedApp) begin(w http.ResponseWriter, r *http.Request, id loginIdentity) {
	if previous := a.lookup(r); previous != nil {
		previous.cancel()
	}
	// Keep a stable, account-specific secret out of browser storage. This
	// binds the device's non-exportable key to the authenticated account.
	mac := hmac.New(sha256.New, a.deviceKey)
	fmt.Fprint(mac, "katui/device/v1/", id.User)
	id.User = base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if limit := time.Now().Add(8 * time.Hour); id.Expires.After(limit) {
		id.Expires = limit
	}
	if s := a.register(w, id, ""); s != nil {
		auditOutcome(w, "signed_in")
		http.SetCookie(w, &s.cookie)
		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
}

func (a *hostedApp) register(w http.ResponseWriter, id loginIdentity, pickerToken string) *browserSession {
	a.mu.Lock()
	// Two tabs can submit the same browser's form before either has the
	// workspace cookie. Reserve one slot per picker through disconnect.
	if pickerToken != "" {
		for _, active := range a.sessions {
			if active.pickerToken == pickerToken && active.ctx.Err() == nil {
				a.mu.Unlock()
				http.Error(w, "Another tab is connecting or already connected. Reload Katui.", http.StatusConflict)
				return nil
			}
		}
	}
	if len(a.sessions) >= 128 {
		a.mu.Unlock()
		http.Error(w, "Too many active sessions. Try again later.", http.StatusServiceUnavailable)
		return nil
	}
	cookie := a.cookie
	cookie.Value = rand.Text()
	ctx, cancel := context.WithDeadline(a.ctx, id.Expires)
	s := &browserSession{ctx: ctx, cancel: cancel, cookie: cookie, token: rand.Text(), pickerToken: pickerToken, identity: id}
	a.sessions[cookie.Value] = s
	a.mu.Unlock()
	context.AfterFunc(ctx, func() {
		a.mu.Lock()
		delete(a.sessions, cookie.Value)
		a.mu.Unlock()
	})
	return s
}

// Opening the public picker must not consume a session slot. The form token
// matches a separate cookie, never the credential that opens a workspace.
func (a *hostedApp) picker(w http.ResponseWriter, r *http.Request) {
	form := a.cookie
	form.Name += "-form"
	cookies := r.CookiesNamed(form.Name)
	if len(cookies) == 1 {
		form.Value = cookies[0].Value
	}
	if r.Method == http.MethodGet {
		if form.Value == "" {
			form.Value = rand.Text()
			http.SetCookie(w, &form)
		}
		a.describe(w, r, &browserSession{token: form.Value})
		return
	}
	if !validCommand(w, r, form.Value) {
		return
	}
	s := a.register(w, loginIdentity{Name: "Kafka only", Expires: time.Now().Add(time.Hour)}, form.Value)
	if s == nil {
		return
	}
	a.open(w, r, s)
	s.mu.Lock()
	if s.active == nil {
		s.cancel()
	}
	s.mu.Unlock()
}

func validCommand(w http.ResponseWriter, r *http.Request, token string) bool {
	if token == "" || r.Header.Get("X-Katui-Session") != token {
		http.Error(w, "Session changed. Reload Katui.", http.StatusUnauthorized)
		return false
	}
	if kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind != "application/json" {
		http.Error(w, "Expected JSON.", http.StatusUnsupportedMediaType)
		return false
	}
	return true
}

// Stale workspace URLs and unsuccessful switches must not be attributed
// to the current cluster. Bind the destination only after it is verified.
func (s *browserSession) bindAudit(w http.ResponseWriter, path string) {
	scope := s.identity.audit
	s.mu.Lock()
	if active := s.active; active != nil {
		scope = active.audit
		if path == "/connect" || path == "/disconnect" || strings.HasPrefix(path, "/workspace/") {
			scope = s.identity.audit
		}
	}
	s.mu.Unlock()
	scope.bind(w)
}

func (a *hostedApp) authenticated(next func(http.ResponseWriter, *http.Request, *browserSession)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s := a.lookup(r)
		if s == nil {
			if a.kafkaOnly && (r.Method == http.MethodGet && r.URL.Path == "/session" || r.Method == http.MethodPost && r.URL.Path == "/connect") {
				a.picker(w, r)
				return
			}
			if r.Method == http.MethodGet && r.Header.Get("Sec-Fetch-Dest") == "document" {
				http.Redirect(w, r, "/signed-out", http.StatusSeeOther)
				return
			}
			http.Error(w, "Session expired. Sign in again.", http.StatusUnauthorized)
			return
		}
		s.bindAudit(w, r.URL.Path)
		// A stale connection form must never submit one user's credentials
		// into another user's login after a cookie change in a different tab.
		if r.Method == http.MethodPost && !strings.HasPrefix(r.URL.Path, "/workspace/") && !validCommand(w, r, s.token) {
			return
		}
		next(w, r, s)
	}
}

func (a *hostedApp) describe(w http.ResponseWriter, _ *http.Request, s *browserSession) {
	s.mu.Lock()
	active, connecting := s.active, s.pending != nil
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		User           string     `json:"user"`
		Name           string     `json:"name"`
		Session        string     `json:"session"`
		ExpiresInMS    int64      `json:"expiresInMS"`
		Connection     *workspace `json:"connection,omitempty"`
		Connecting     bool       `json:"connecting,omitempty"`
		KafkaOnly      bool       `json:"kafkaOnly,omitempty"`
		AllowPlaintext bool       `json:"allowPlaintext,omitempty"`
	}{s.identity.User, s.identity.Name, s.token, max(0, time.Until(s.identity.Expires).Milliseconds()), active, connecting, a.kafkaOnly, a.features.AllowPlaintext})
}

func (a *hostedApp) logout(w http.ResponseWriter, _ *http.Request, s *browserSession) {
	s.cancel()
	clear := a.cookie
	clear.MaxAge = -1
	http.SetCookie(w, &clear)
	w.WriteHeader(http.StatusNoContent)
}

// Caller holds s.mu.
func (s *browserSession) activeURL() string {
	if s.active == nil {
		return ""
	}
	return s.active.URL
}

func (a *hostedApp) disconnect(w http.ResponseWriter, r *http.Request, s *browserSession) {
	var target struct {
		URL string `json:"url"`
	}
	if !decodeCommand(w, r, &target, 512) {
		return
	}
	s.mu.Lock()
	if target.URL != s.activeURL() {
		s.mu.Unlock()
		http.Error(w, "The connection changed in another tab. Reload Katui.", http.StatusConflict)
		return
	}
	if s.active != nil {
		s.active.audit.bind(w)
		s.active.cancel()
		s.active = nil
	}
	if s.pending != nil {
		s.pending()
	}
	s.mu.Unlock()
	if a.kafkaOnly {
		a.logout(w, r, s)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Bind a request (including a long-lived event stream) to both the browser
// connection and the authenticated workspace's lifetime.
func until(r *http.Request, lifetime context.Context) (*http.Request, func()) {
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(lifetime, cancel)
	if lifetime.Err() != nil {
		cancel()
	}
	return r.WithContext(ctx), func() { stop(); cancel() }
}

func (a *hostedApp) open(w http.ResponseWriter, r *http.Request, s *browserSession) {
	var cfg struct {
		Connection
		Replace string `json:"replace"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&cfg) != nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "Invalid connection. Use at most 1 MiB including PEM files.", http.StatusBadRequest)
		return
	}
	cfg.Name = strings.TrimSpace(cfg.Name)
	scope := s.identity.audit
	if scope.auth == "" {
		scope.auth = "unauthenticated"
	}
	scope.clusterName = auditClusterName(cfg.Name)
	scope.bootstrap = strings.Join(auditBootstrapBrokers(cfg.Brokers), ",")
	scope.bind(w)
	auditFields(w, "plaintext", cfg.Plaintext, "switch", cfg.Replace != "")
	if cfg.Plaintext && !a.features.AllowPlaintext {
		http.Error(w, "Plaintext connections are disabled.", http.StatusForbidden)
		return
	}
	if cfg.Name == "" || len(cfg.Name) > 128 || strings.IndexFunc(cfg.Name, unicode.IsControl) >= 0 {
		http.Error(w, "Choose a connection name of 1–128 bytes.", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	// A switch must name the exact workspace displayed by the picker. A
	// stale tab cannot replace a newer connection or undo a disconnect.
	if s.pending != nil || cfg.Replace != s.activeURL() {
		s.mu.Unlock()
		http.Error(w, "Another tab is connecting or changed the connection. Reload Katui.", http.StatusConflict)
		return
	}
	if s.active != nil {
		auditFields(w, "previous_cluster", auditText(s.active.audit.cluster))
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.pending = cancel
	s.mu.Unlock()

	r, done := until(r, ctx)
	defer done()
	var client *KafkaSession
	var err error
	started := time.Now()
	if r.Context().Err() == nil {
		client, err = a.connect(r.Context(), cfg.Connection)
		if client != nil && err == nil {
			scope.cluster, scope.clusterID, scope.principal = client.Cluster, client.ClusterID, client.Principal
			if a.kafkaOnly {
				scope.auth, scope.actor = "kafka", client.Principal
			}
			scope.bind(w)
		}
		if r.Context().Err() != nil {
			err = r.Context().Err()
		}
		kafkaAuditFor(w).record(r.Context(), started, "connect", kafkaReadOutcome(err))
	}
	s.mu.Lock()
	s.pending = nil
	if ctx.Err() != nil || r.Context().Err() != nil {
		s.mu.Unlock()
		cancel()
		if client != nil {
			client.Close()
		}
		auditOutcome(w, "cancelled")
		http.Error(w, "Connection cancelled.", http.StatusUnauthorized)
		return
	}
	if err != nil {
		s.mu.Unlock()
		cancel()
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	context.AfterFunc(ctx, client.Close)
	path := "/workspace/" + rand.Text() + "/"
	features := a.features
	if a.login != nil && !s.identity.AdminAllowed {
		features.Admin = false
	}
	features.anonymous = cfg.Plaintext
	// A server that already allows writes over TLS must opt in separately
	// before signed-in users can use the same features anonymously.
	if cfg.Plaintext && (a.login == nil || !features.AllowPlaintextWrites) {
		features.Admin, features.Produce = false, false
	}
	auditFields(w, "admin", features.Admin, "produce", features.Produce)
	server := newWorkspaceServer(ctx, client.Backend, sampling.Interval, features, scope)
	server.profileName = cfg.Name
	server.profiles = []profileLink{{Name: cfg.Name, URL: path, Active: true}}
	// Display names are user-supplied. Scope saved schema lookups to the
	// actual cluster without persisting its ID or broker list in IndexedDB.
	subject := s.identity.User
	if a.kafkaOnly {
		// Scope remembered schemas to the Kafka identity across reconnects.
		subject = cfg.Mechanism + "\x00" + cfg.Username + "\x00" + cfg.Cert
	}
	schemaScope := sha256.Sum256([]byte(subject + "/" + client.Cluster))
	active := &workspace{
		audit: scope,
		Name:  cfg.Name, URL: path, SchemaScope: base64.RawURLEncoding.EncodeToString(schemaScope[:]),
		ctx: ctx, cancel: cancel, handler: http.StripPrefix(strings.TrimSuffix(path, "/"), server.routes()),
	}
	// Only retire the previous workspace after the new handshake succeeds.
	if s.active != nil {
		s.active.cancel()
	}
	s.active = active
	s.mu.Unlock()
	if a.kafkaOnly && cfg.Replace == "" {
		http.SetCookie(w, &s.cookie)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(active)
}

func (a *hostedApp) workspace(w http.ResponseWriter, r *http.Request, s *browserSession) {
	s.mu.Lock()
	active := s.active
	s.mu.Unlock()
	if active == nil || !strings.HasPrefix(r.URL.Path, active.URL) {
		if r.Method == http.MethodGet && r.Header.Get("Sec-Fetch-Dest") == "document" {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		http.Error(w, "Connection closed. Return to Katui to connect.", http.StatusUnauthorized)
		return
	}
	active.audit.bind(w)
	r, done := until(r, active.ctx)
	defer done()
	active.handler.ServeHTTP(w, r)
}
