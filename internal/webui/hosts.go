package webui

import (
	"errors"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// AllowedHosts lists additional exact hostnames accepted behind a proxy.
type AllowedHosts map[string]bool

var hostname = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)

func (h AllowedHosts) Add(name string) error {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if !hostname.MatchString(name) && net.ParseIP(name) == nil {
		return errors.New("expected an exact hostname or IP address without a scheme, port or wildcard")
	}
	h[name] = true
	return nil
}

func requestHost(authority string) string {
	host := authority
	if name, port, err := net.SplitHostPort(authority); err == nil {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return ""
		}
		host = name
	} else if strings.HasPrefix(authority, "[") && strings.HasSuffix(authority, "]") {
		host = authority[1 : len(authority)-1]
		if net.ParseIP(host) == nil {
			return ""
		}
	} else if strings.Contains(authority, ":") {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

func loopbackHost(host string) bool {
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}

// LocalAddress limits implicit access to a user's saved profiles to loopback.
func LocalAddress(address string) bool {
	host, _, err := net.SplitHostPort(address)
	return err == nil && loopbackHost(host)
}

func (h AllowedHosts) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Check the actual Host before dispatching any route, including SSE and
		// profile subpaths. Never resolve names or trust forwarding headers.
		host := requestHost(r.Host)
		if !loopbackHost(host) && !h[host] {
			// Kubernetes probes normally use the pod IP, even on wildcard binds.
			local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
			if !ok || !local.IP.Equal(net.ParseIP(host)) {
				http.Error(w, "unrecognized HTTP host", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
