package webui

import (
	"encoding/json"
	"net/http"
	"time"
)

type Inventory struct {
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
}

func (s *server) inventory(w http.ResponseWriter, r *http.Request) {
	view := r.PathValue("view")
	switch view {
	case "clusters", "acls", "scram":
		auditFields(w, "view", view)
	default:
		http.NotFound(w, r)
		return
	}
	if view != "clusters" && s.features.anonymous && !s.features.Admin {
		http.Error(w, "ACL and SCRAM listings require administrative access on anonymous Kafka connections.", http.StatusForbidden)
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		http.Error(w, "use the same origin", http.StatusForbidden)
		return
	}
	started := time.Now()
	out, err := s.backend.Inventory(r.Context(), view)
	kafkaAuditFor(w).record(r.Context(), started, "inventory", kafkaReadOutcome(err), "view", view, "result_count", len(out.Rows))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
