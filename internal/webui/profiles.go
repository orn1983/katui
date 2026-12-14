package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/orn1983/katui/internal/sampling"
)

// Cluster is a connection opened by the operator. Browser requests select a
// mounted connection and cannot supply a broker address or config path.
type Cluster struct {
	Name    string
	Backend Backend
}

type profileLink struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Active bool   `json:"active"`
}

func clusterRoutes(ctx context.Context, features Features, clusters []Cluster) http.Handler {
	mux := http.NewServeMux()
	streams := make(chan struct{}, 16)
	links := make([]profileLink, len(clusters))
	for i, cluster := range clusters {
		address := "/"
		if i > 0 {
			address = "/clusters/" + strconv.Itoa(i) + "/"
		}
		links[i] = profileLink{Name: cluster.Name, URL: address}
	}
	for i, cluster := range clusters {
		server := newServer(ctx, cluster.Backend, sampling.Interval, features)
		server.streams = streams
		server.profiles = append([]profileLink(nil), links...)
		server.profiles[i].Active = true
		server.profileName = cluster.Name
		address := links[i].URL
		if i == 0 {
			mux.Handle("/", server.routes())
		} else {
			mux.Handle(address, http.StripPrefix(address[:len(address)-1], server.routes()))
		}
	}
	return mux
}

func (s *server) listProfiles(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.profiles)
}
