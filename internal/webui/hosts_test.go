package webui

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHTTPHostPolicy(t *testing.T) {
	hosts := make(AllowedHosts)
	for _, name := range []string{"", "*.example.net", "https://katui.example.net", "katui.example.net:443", "katui.example.net/path"} {
		if err := hosts.Add(name); err == nil {
			t.Errorf("accepted invalid allowed host %q", name)
		}
	}
	for _, name := range []string{"Katui.Example.net", "other.example.net"} {
		if err := hosts.Add(name); err != nil {
			t.Fatal(err)
		}
	}
	h := hosts.protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	local := &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 8080}
	ctx := context.WithValue(t.Context(), http.LocalAddrContextKey, local)
	for _, tc := range []struct {
		host  string
		allow bool
	}{
		{"127.0.0.1:8080", true}, {"localhost", true}, {"LOCALHOST:8080", true},
		{"[::1]:8080", true}, {"[::1]", true}, {"192.0.2.10:8080", true},
		{"katui.example.net:443", true}, {"other.example.net.", true},
		{"192.0.2.11", false}, {"localhost.example.net", false}, {"example.net", false},
		{"untrusted.katui.example.net", false}, {"katui.example.net.invalid", false},
		{"localhost:bad", false}, {"", false},
	} {
		r := httptest.NewRequestWithContext(ctx, "GET", "/clusters/1/events", nil)
		r.Host = tc.host
		r.Header.Set("X-Forwarded-Host", "localhost")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		want := http.StatusForbidden
		if tc.allow {
			want = http.StatusNoContent
		}
		if w.Code != want {
			t.Errorf("Host %q returned %d, want %d", tc.host, w.Code, want)
		}
	}
}

func TestTrustedProxyHostCannotOpenNativeSession(t *testing.T) {
	h := AllowedHosts{"katui.example.net": true}.protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if localTerminal(w, r) {
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	r := httptest.NewRequest("GET", "http://katui.example.net/native/events", nil)
	r.RemoteAddr = "127.0.0.1:54321"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("native terminal accepted proxy host, got %d", w.Code)
	}
}
