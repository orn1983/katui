package webui

import (
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"
)

var auditLog = slog.New(slog.NewJSONHandler(os.Stderr, nil))

// Audit identities are independent of cookies, device keys and workspace URLs.
type auditScope struct {
	auth, actor, subject, cluster, principal string
}

func (scope auditScope) bind(w http.ResponseWriter) {
	if a, ok := w.(*auditResponse); ok && scope.auth != "" {
		a.scope = scope
	}
}

func (scope auditScope) logger(log *slog.Logger) *slog.Logger {
	log = log.With("auth", scope.auth)
	if scope.actor != "" {
		log = log.With("actor", auditText(scope.actor))
	}
	if scope.subject != "" {
		log = log.With("subject", auditText(scope.subject))
	}
	if scope.cluster != "" {
		log = log.With("cluster", auditText(scope.cluster))
	}
	if scope.principal != "" {
		log = log.With("kafka_principal", auditText(scope.principal))
	}
	return log
}

// Bound user-selected resource names. JSON encoding escapes control characters.
func auditText(s string) string {
	if len(s) > 1024 {
		return s[:1024] + "…"
	}
	return s
}

// Only allow known endpoints into the log. Requests may contain credentials
// in the query, a private workspace prefix or an entirely user-supplied path.
func auditRoute(path string) string {
	if strings.HasPrefix(path, "/workspace/") || strings.HasPrefix(path, "/clusters/") {
		_, tail, _ := strings.Cut(path[1:], "/")
		_, tail, ok := strings.Cut(tail, "/")
		if !ok {
			return "unknown"
		}
		path = "/" + tail
	}
	switch path {
	case "/", "/healthz", "/readyz", "/oidc/callback", "/signed-out", "/session", "/connect", "/disconnect", "/logout",
		"/connections", "/events", "/watch", "/reader", "/payload", "/payload/inspect", "/inspector",
		"/schema", "/schema/apply", "/inventory/clusters", "/inventory/acls", "/inventory/scram",
		"/admin/fields/topic-info", "/admin/fields/settings", "/admin/fields/offsets",
		"/admin/fields/catalog", "/admin/fields/preview",
		"/admin/review", "/admin/apply", "/produce/review", "/produce/send":
		return path
	}
	return "unknown"
}

type auditResponse struct {
	http.ResponseWriter
	logger  *slog.Logger
	scope   auditScope
	status  int
	outcome string
	fields  []any
}

// ResponseController must still reach the real stream's Flush and deadlines.
func (a *auditResponse) Unwrap() http.ResponseWriter { return a.ResponseWriter }

func (a *auditResponse) WriteHeader(code int) {
	if a.status == 0 && code >= 200 {
		a.status = code
	}
	a.ResponseWriter.WriteHeader(code)
}

func (a *auditResponse) Write(b []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	return a.ResponseWriter.Write(b)
}

func auditFields(w http.ResponseWriter, args ...any) {
	if a, ok := w.(*auditResponse); ok {
		a.fields = append(a.fields, args...)
	}
}

func auditOutcome(w http.ResponseWriter, outcome string) {
	if a, ok := w.(*auditResponse); ok {
		a.outcome = outcome
	}
}

func auditRequests(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		a := &auditResponse{ResponseWriter: w, logger: logger, scope: auditScope{auth: "unauthenticated"}}
		finished := false
		defer func() {
			route := auditRoute(r.URL.Path)
			if finished && r.Method == http.MethodGet && (route == "/healthz" || route == "/readyz") &&
				(a.status == http.StatusOK || a.status == http.StatusServiceUnavailable) {
				return // Monitoring outages and recoveries are logged on transition.
			}
			if route == "unknown" && finished && a.status < 400 && (r.Method == "GET" || r.Method == "HEAD") &&
				(strings.HasSuffix(r.URL.Path, ".js") || strings.HasSuffix(r.URL.Path, ".css") || a.status >= 300) {
				return // Static assets and canonical redirects.
			}
			method := r.Method
			switch method {
			case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS":
			default:
				method = "other"
			}
			switch {
			case !finished:
				a.outcome = "interrupted"
			case a.outcome != "":
				// Kafka can reject a write even when the HTTP response was 200.
			case a.status == 401 || a.status == 403:
				a.outcome = "denied"
			case a.status == http.StatusNotFound && (strings.HasPrefix(route, "/produce/") ||
				strings.HasPrefix(route, "/admin/") && route != "/admin/fields/topic-info"):
				// Disabled write routes deliberately return 404.
				a.outcome = "denied"
			case a.status >= 400:
				a.outcome = "failed"
			case a.status >= 300:
				a.outcome = "redirect"
			default:
				a.outcome = "ok"
			}
			log := a.scope.logger(logger).With("route", route, "method", method, "status", a.status,
				"outcome", a.outcome, "duration_ms", time.Since(start).Milliseconds())
			level := slog.LevelInfo
			switch a.outcome {
			case "interrupted", "uncertain":
				level = slog.LevelError
			case "denied", "failed", "not_accepted", "not_acknowledged":
				level = slog.LevelWarn
			}
			log.Log(r.Context(), level, "katui-web action", a.fields...)
		}()
		next.ServeHTTP(a, r)
		if a.status == 0 {
			a.status = http.StatusOK
		}
		finished = true
	})
}

func (s *server) monitorChanges(previous, current catalog) {
	report := func(resource, before, after string) {
		if before == after || after == "connecting" {
			return
		}
		log := s.audit.logger(auditLog)
		if after == "unavailable" {
			log.Warn("katui-web monitoring unavailable", "resource", resource)
		} else if before == "unavailable" {
			log.Info("katui-web monitoring recovered", "resource", resource)
		}
	}
	report("topics", previous.TopicState, current.TopicState)
	report("groups", previous.GroupState, current.GroupState)
}
