package webui

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/orn1983/katui/internal/sampling"
)

// Browser requests select a configured cluster and cannot supply an address
// or config path. Connect optionally defers initialization until selection.
type Cluster struct {
	Name    string
	Brokers []string
	Backend Backend
	Connect func() error
}

type profileLink struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Active bool   `json:"active"`
}

func clusterRoutes(ctx context.Context, features Features, clusters []Cluster) http.Handler {
	mux := http.NewServeMux()
	streams := make(chan struct{}, 16)
	picker := features.OnDemand && len(clusters) > 1
	links := make([]profileLink, len(clusters))
	for i, cluster := range clusters {
		address := "/"
		if i > 0 || picker {
			address = "/clusters/" + strconv.Itoa(i) + "/"
		}
		links[i] = profileLink{Name: cluster.Name, URL: address}
	}
	if picker {
		mux.Handle("/", pickerRoutes(links))
	}
	for i, cluster := range clusters {
		scope := auditScope{auth: "profile", cluster: cluster.Name, clusterName: auditClusterName(cluster.Name),
			bootstrap: strings.Join(auditBootstrapBrokers(strings.Join(cluster.Brokers, ",")), ",")}
		// An unnamed profile can fall back to an operator-entered broker list.
		// Never repeat accidental URL userinfo in the audit trail.
		if strings.Contains(cluster.Name, "@") {
			scope.cluster = "profile-" + strconv.Itoa(i+1)
		}
		// Concurrent tabs share one Kafka client and one sampler per cluster.
		mount := sync.OnceValue(func() http.Handler {
			if cluster.Connect != nil {
				if err := cluster.Connect(); err != nil {
					log.Printf("katui-web: profile %q: %v", cluster.Name, err)
					return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						http.Error(w, "Cannot open this profile. Check the terminal and restart katui-web after correcting the settings.", http.StatusServiceUnavailable)
					})
				}
			}
			s := newWorkspaceServer(ctx, cluster.Backend, sampling.Interval, features, scope)
			s.streams = streams
			s.profiles = append([]profileLink(nil), links...)
			s.profiles[i].Active = true
			s.profileName = cluster.Name
			return s.routes()
		})
		if cluster.Connect == nil {
			mount() // Explicit connections provide readiness before the first visit.
		}
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			scope.bind(w)
			mount().ServeHTTP(w, r)
		})
		address := links[i].URL
		if address == "/" {
			mux.Handle("/", handler)
		} else {
			mux.Handle(address, http.StripPrefix(address[:len(address)-1], handler))
		}
	}
	return mux
}

func pickerRoutes(links []profileLink) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "assets/picker.html")
	})
	mux.HandleFunc("GET /connections", listProfiles(links))
	files := staticFiles()
	for _, file := range []string{"style.css", "themes.css", "keys.js", "inventory.js", "picker.js"} {
		mux.Handle("GET /"+file, files)
	}
	return withHeaders(mux)
}

func listProfiles(links []profileLink) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(links)
	}
}
