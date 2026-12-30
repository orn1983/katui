// Package webui implements the HTTP interface independently of Kafka and TUI types.
package webui

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"reflect"
	"strconv"
	"sync"
	"time"
)

//go:embed assets/*
var assets embed.FS

type Preview struct {
	Text      string `json:"text"`
	Encoding  string `json:"encoding"`
	Truncated bool   `json:"truncated,omitempty"`
}
type Record struct {
	Partition    int32    `json:"partition"`
	Offset       string   `json:"offset"` // Kafka int64 offsets are not JS numbers.
	Timestamp    string   `json:"timestamp,omitempty"`
	Key          Preview  `json:"key"`
	KeyMissing   bool     `json:"key_missing,omitempty"`
	Value        Preview  `json:"value"`
	Raw          *Preview `json:"raw,omitempty"`
	ValueMissing bool     `json:"value_missing,omitempty"`
	ValueBytes   int      `json:"value_bytes"`
	HeaderCount  int      `json:"header_count"`
	Headers      []Header `json:"headers,omitempty"`
	CanDownload  bool     `json:"can_download,omitempty"`
	Payload      *Payload `json:"-"`
}
type Header struct {
	Key     string  `json:"key"`
	Value   Preview `json:"value"`
	Missing bool    `json:"missing,omitempty"`
}
type Update struct {
	ID      uint32   `json:"id"`
	State   string   `json:"state"`
	Info    string   `json:"info,omitempty"`
	Scanned int64    `json:"scanned"`
	Matched int64    `json:"matched"`
	Records []Record `json:"records,omitempty"`
}

type Backend interface {
	Monitor(context.Context, MonitorRequest) Observation
	Read(context.Context, ReadOptions, <-chan bool, func(Update) bool) error
	Inventory(context.Context, string) (Inventory, error)
	PrepareProduce(context.Context, Draft, Schema) (ProduceReview, error)
	Inspect(context.Context, []byte, InspectOptions) (Inspection, error)
	AdminFields(context.Context, string, string) (AdminFields, error)
	PrepareAdmin(context.Context, AdminDraft) (AdminReview, error)
	LoadSchema(context.Context, string, map[string][]byte) (Schema, error)
}

type Features struct {
	Produce              bool
	Admin                bool
	AllowPlaintext       bool // Hosted picker only. The connector enforces the exact broker list.
	AllowPlaintextWrites bool // Opt in to using the enabled write features on anonymous listeners.
	anonymous            bool // This workspace uses a hosted, unauthenticated Kafka listener.
	OnDemand             bool // Connect on selection and suspend polling without viewers.
	SharedInspectors     bool // Personal loopback servers only.
	ProfileHistory       ProfileHistory
}

type server struct {
	audit                      auditScope
	backend                    Backend
	features                   Features
	profiles                   []profileLink
	profileName                string
	mu                         sync.Mutex
	catalog                    catalog
	topicDetails, groupDetails map[string]Detail
	topicPreview               func(string) *Detail
	groupsByTopic              map[string][]string // Index shared by all tabs, never serialized in full.
	watches                    map[string]*watch
	wake                       chan struct{}
	resetHistory               bool
	refresh                    bool
	lastManualRefresh          time.Time
	changed                    chan struct{}
	streams                    chan struct{}
}

func newWorkspaceServer(ctx context.Context, backend Backend, interval time.Duration, features Features, scope auditScope) *server {
	s := &server{audit: scope,
		backend: backend, features: features, catalog: catalog{Topics: []Topic{}, Groups: []string{}, TopicState: "connecting", GroupState: "connecting"},
		watches: make(map[string]*watch), changed: make(chan struct{}), streams: make(chan struct{}, 16),
		wake: make(chan struct{}, 1),
	}
	go s.observe(ctx, interval)
	return s
}

func staticFiles() http.Handler {
	static, _ := fs.Sub(assets, "assets")
	return http.FileServerFS(static)
}

func (s *server) routes() http.Handler {
	files := staticFiles()
	mux := http.NewServeMux()
	mux.Handle("GET /{$}", files)
	mux.Handle("GET /app.js", files)
	mux.Handle("GET /charts.js", files)
	mux.Handle("GET /monitor.js", files)
	mux.Handle("GET /overview.js", files)
	mux.Handle("GET /records.js", files)
	mux.Handle("GET /inventory.js", files)
	mux.Handle("GET /produce.js", files)
	mux.Handle("GET /highlights.js", files)
	mux.Handle("GET /payload.js", files)
	mux.Handle("GET /admin.js", files)
	mux.Handle("GET /schema.js", files)
	mux.Handle("GET /style.css", files)
	mux.Handle("GET /themes.css", files)
	mux.Handle("GET /keys.js", files)
	mux.HandleFunc("GET /events", s.events)
	mux.HandleFunc("PUT /watch", s.watch)
	mux.HandleFunc("PUT /reader", s.readCommand)
	mux.HandleFunc("GET /inventory/{view}", s.inventory)
	mux.HandleFunc("GET /admin/fields/topic-info", s.adminFields("topic-info"))
	mux.HandleFunc("GET /connections", listProfiles(s.profiles, nil))
	mux.HandleFunc("GET /payload", s.downloadPayload)
	mux.HandleFunc("POST /payload/inspect", s.inspectPayload)
	mux.HandleFunc("POST /schema", s.uploadSchema)
	mux.HandleFunc("POST /schema/apply", s.applySchema)
	if s.features.SharedInspectors {
		mux.HandleFunc("POST /inspector", s.inspectorPreferences)
	}
	if s.features.Produce {
		mux.HandleFunc("POST /produce/review", s.reviewProduce)
		mux.HandleFunc("POST /produce/send", s.sendProduce)
	}
	if s.features.Admin {
		mux.HandleFunc("GET /admin/fields/catalog", s.adminFields("catalog"))
		mux.HandleFunc("POST /admin/fields/preview", previewSetting)
		mux.HandleFunc("GET /admin/fields/settings", s.adminFields("settings"))
		mux.HandleFunc("GET /admin/fields/offsets", s.adminFields("offsets"))
		mux.HandleFunc("POST /admin/review", s.reviewAdmin)
		mux.HandleFunc("POST /admin/apply", s.applyAdmin)
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		ready := s.catalog.TopicState == "ready"
		s.mu.Unlock()
		if !ready {
			http.Error(w, "Kafka unavailable", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	return withHeaders(mux)
}

func withHeaders(mux http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func (s *server) events(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		http.Error(w, "cross-site requests are not supported", http.StatusForbidden)
		return
	}
	topic := r.URL.Query().Get("topic")
	sessionID := r.URL.Query().Get("session")
	if sessionID != "" && !validSession(sessionID) {
		http.Error(w, "invalid monitor session", http.StatusBadRequest)
		return
	}
	var partition int64
	if topic != "" {
		var err error
		partition, err = strconv.ParseInt(r.URL.Query().Get("partition"), 10, 32)
		if err != nil || partition < 0 || len(topic) > 249 {
			http.Error(w, "choose a topic and nonnegative partition", http.StatusBadRequest)
			return
		}
	}
	select {
	case s.streams <- struct{}{}:
		defer func() { <-s.streams }()
	default:
		http.Error(w, "too many open streams", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	active, unregister := s.register(ctx, sessionID)
	defer unregister()
	defer s.clearPayloads(active)

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	write := func(frame string) bool {
		if err := controller.SetWriteDeadline(time.Now().Add(8 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return false
		}
		defer controller.SetWriteDeadline(time.Time{})
		_, err := fmt.Fprint(w, frame)
		return err == nil && controller.Flush() == nil
	}
	send := func(event string, data any) bool {
		body, err := json.Marshal(data)
		return err == nil && write("event: "+event+"\ndata: "+string(body)+"\n\n")
	}

	var reader runningReader
	defer reader.stop()
	start := func(id uint32, options ReadOptions) {
		s.mu.Lock()
		active.readerTopic, active.readerID = options.Topic, id
		s.mu.Unlock()
		reader = s.startReader(ctx, id, options)
	}
	if topic != "" {
		auditFields(w, "topic", auditText(topic), "partition", partition)
		start(0, ReadOptions{Topic: topic, Partitions: []int32{int32(partition)}, Start: "recent", Recent: 20, Follow: true})
	}

	var changed, selection <-chan struct{}
	var last monitoring
	pushMonitoring := func() bool {
		var current monitoring
		current, changed, selection = s.monitoring(active)
		if reflect.DeepEqual(last, current) {
			return true
		}
		last = current
		return send("monitor", current)
	}
	if !pushMonitoring() {
		return
	}
	if a, ok := w.(*auditResponse); ok {
		s.audit.logger(a.logger).Info("katui-web stream opened", a.fields...)
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-changed:
			if !pushMonitoring() {
				return
			}
		case <-selection:
			if !pushMonitoring() {
				return
			}
		case command := <-active.reader:
			switch {
			case command.Action == "start":
				reader.stop()
				s.clearPayloads(active)
				start(command.ID, command.Options)
			case command.ID != reader.id:
				continue
			case command.Action == "stop":
				reader.stop()
				if !send("records", Update{ID: command.ID, State: "STOPPED"}) {
					return
				}
			default:
				reader.setPaused(command.Action == "pause")
			}
		case update, ok := <-reader.updates:
			if !ok {
				reader.stop()
				continue
			}
			if update.State == "ERROR" {
				s.audit.logger(auditLog).Warn("katui-web reader failed", "topic", auditText(active.readerTopic))
			}
			s.retain(active, update.ID, update.Records)
			if !send("records", update) {
				return
			}
		case <-heartbeat.C:
			if !write(": heartbeat\n\n") {
				return
			}
		}
	}
}

func Serve(ctx context.Context, address string, hosts AllowedHosts, features Features, clusters []Cluster) error {
	if (features.SharedInspectors || features.ProfileHistory != nil) && (!LocalAddress(address) || len(hosts) != 0) {
		return fmt.Errorf("local Katui preferences require a private loopback listener")
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	return serveHTTP(ctx, address, hosts.protect(clusterRoutes(ctx, features, clusters)))
}

func serveHTTP(ctx context.Context, address string, handler http.Handler) error {
	s := &http.Server{
		Addr: address, Handler: auditRequests(auditLog, handler),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	log.Printf("katui-web listening at http://%s", listener.Addr())
	serving := make(chan error, 1)
	go func() { serving <- s.Serve(listener) }()
	select {
	case err := <-serving:
		return err
	case <-ctx.Done():
		wait, clear := context.WithTimeout(context.Background(), 5*time.Second)
		defer clear()
		return s.Shutdown(wait)
	}
}
