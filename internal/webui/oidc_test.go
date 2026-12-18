package webui

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Issue real signed ID tokens and enforce PKCE and single-use codes at the
// token endpoint. Neither discovery nor verification is stubbed.
type testIssuer struct {
	cfg       OIDCConfig
	key       *rsa.PrivateKey
	codes     sync.Map
	exchanges atomic.Int32
}

type authGrant struct {
	challenge string
	raw       string
}

func localIssuer(t *testing.T) *testIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	s := &testIssuer{key: key}
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	s.cfg = OIDCConfig{
		Origin: "https://localhost:8443", Issuer: server.URL + "/tenant/v2.0",
		ClientID: "katui", ClientSecret: "fixture-secret", RequiredRole: "Katui.User",
	}
	mux.HandleFunc("GET /{tenant}/v2.0/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		base := server.URL + "/" + r.PathValue("tenant") + "/v2.0"
		config := map[string]any{
			"issuer": base, "authorization_endpoint": server.URL + "/authorize",
			"token_endpoint": server.URL + "/token", "jwks_uri": server.URL + "/keys",
			"id_token_signing_alg_values_supported": []string{"RS256"},
			"token_endpoint_auth_methods_supported": []string{"client_secret_post"},
		}
		switch r.PathValue("tenant") {
		case "wrong":
			config["issuer"] = s.cfg.Issuer
		case "unsafe":
			config["token_endpoint"] = "http://identity.invalid/token"
		case "missing":
			delete(config, "jwks_uri")
		case "unsupported":
			config["token_endpoint_auth_methods_supported"] = []string{"private_key_jwt"}
		case "default":
			delete(config, "token_endpoint_auth_methods_supported")
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(config)
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]string{
			"kid": "1", "kty": "RSA", "alg": "RS256", "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": "AQAB",
		}}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		s.exchanges.Add(1)
		code := r.PostFormValue("code")
		item, ok := s.codes.LoadAndDelete(code)
		if !ok {
			http.Error(w, "invalid_grant: secret response", http.StatusBadRequest)
			return
		}
		grant := item.(authGrant)
		verifier := r.PostFormValue("code_verifier")
		hash := sha256.Sum256([]byte(verifier))
		client, secret, ok := r.BasicAuth()
		if !ok {
			client, secret = r.PostFormValue("client_id"), r.PostFormValue("client_secret")
		}
		if client != s.cfg.ClientID || secret != s.cfg.ClientSecret || r.PostFormValue("grant_type") != "authorization_code" ||
			r.PostFormValue("redirect_uri") != s.cfg.Origin+"/oidc/callback" ||
			len(verifier) < 43 || grant.challenge != base64.RawURLEncoding.EncodeToString(hash[:]) {
			http.Error(w, "invalid exchange", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"access_token": "opaque", "token_type": "Bearer", "id_token": grant.raw})
	})
	return s
}

func (s *testIssuer) grant(t *testing.T, l *oidcLogin, overrides map[string]any) (*http.Cookie, string) {
	t.Helper()
	w := httptest.NewRecorder()
	l.start(w, httptest.NewRequest(http.MethodGet, "/", nil))
	location, err := w.Result().Location()
	if err != nil {
		t.Fatal(err)
	}
	q := location.Query()
	if w.Code != http.StatusFound || location.Path != "/authorize" || q.Get("scope") != "openid profile" ||
		q.Get("response_type") != "code" || q.Get("redirect_uri") != s.cfg.Origin+"/oidc/callback" ||
		q.Get("client_id") != s.cfg.ClientID || q.Get("nonce") == "" || q.Get("state") == "" ||
		q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Has("client_secret") || q.Has("code_verifier") {
		t.Fatalf("invalid authorization redirect: %v", location)
	}
	cookie := w.Result().Cookies()[0]
	if !cookie.HttpOnly || !cookie.Secure || cookie.Path != "/" || !strings.HasPrefix(cookie.Name, "__Host-") || cookie.Domain != "" ||
		cookie.MaxAge != 300 || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("login cookie not protected: %v", cookie)
	}
	claims := map[string]any{
		"iss": l.issuer, "sub": "subject1", "aud": s.cfg.ClientID, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
		"name": "Alice", "roles": []string{"Other", "Katui.User"}, "nonce": q.Get("nonce"),
	}
	maps.Copy(claims, overrides)
	if _, present := overrides["Roles"]; present {
		delete(claims, "roles")
	}
	body, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	signed := encode([]byte(`{"alg":"RS256","kid":"1"}`)) + "." + encode(body)
	hash := sha256.Sum256([]byte(signed))
	signature, err := rsa.SignPKCS1v15(rand.Reader, s.key, crypto.SHA256, hash[:])
	if err != nil {
		t.Fatal(err)
	}
	code := rand.Text()
	s.codes.Store(code, authGrant{q.Get("code_challenge"), signed + "." + encode(signature)})
	return cookie, "/oidc/callback?state=" + url.QueryEscape(q.Get("state")) + "&code=" + code
}

func finishLogin(l *oidcLogin, path string, cookies ...*http.Cookie) (loginIdentity, error) {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	for _, cookie := range cookies {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	identity, err := l.callback(w, r)
	if err == nil {
		cleared := w.Result().Cookies()
		if len(cleared) != 1 || cleared[0].Name != l.flowCookie.Name || cleared[0].MaxAge >= 0 {
			return identity, errors.New("flow cookie left behind")
		}
	}
	return identity, err
}

func TestOIDCSignIn(t *testing.T) {
	s := localIssuer(t)
	l, err := newOIDC(t.Context(), s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(time.Hour).Truncate(time.Second)
	cookie, path := s.grant(t, l, map[string]any{"exp": exp.Unix()})
	user, err := finishLogin(l, path, cookie)
	if err != nil || user.Name != "Alice" || user.User == "" || user.User == "subject1" || !user.Expires.Equal(exp) {
		t.Fatalf("sign in: %+v %v", user, err)
	}
	if _, err = finishLogin(l, path, cookie); err != errOIDCLogin {
		t.Errorf("replayed code: %v", err)
	}
	cookie, path = s.grant(t, l, map[string]any{"name": "renamed"})
	rename, err := finishLogin(l, path, cookie)
	if err != nil || user.User != rename.User {
		t.Errorf("rename changed scope: %+v %v", rename, err)
	}
	cookie, path = s.grant(t, l, map[string]any{"sub": "another"})
	other, err := finishLogin(l, path, cookie)
	if err != nil || user.User == other.User {
		t.Errorf("duplicate subject scope: %+v %v", other, err)
	}
	cfg := s.cfg
	cfg.Issuer = strings.Replace(cfg.Issuer, "/tenant/", "/default/", 1)
	cfg.RequiredRole = ""
	l, err = newOIDC(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	cookie, path = s.grant(t, l, map[string]any{"roles": nil})
	other, err = finishLogin(l, path, cookie)
	if err != nil || user.User == other.User {
		t.Errorf("issuer scope: %+v %v", other, err)
	}
}

func TestOIDCAdminRole(t *testing.T) {
	idp := localIssuer(t)
	cfg := idp.cfg
	cfg.AdminRole = "Katui.Admin"
	login, err := newOIDC(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	cookie, path := idp.grant(t, login, map[string]any{"roles": []string{cfg.AdminRole}})
	if _, err := finishLogin(login, path, cookie); err != errOIDCRole {
		t.Fatalf("admin must still need the sign-in role, got %v", err)
	}

	// Without a sign-in role, anyone can sign in but the admin check still applies.
	cfg.RequiredRole = ""
	login, err = newOIDC(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, claims := range []map[string]any{
		{"roles": nil}, {"roles": cfg.AdminRole}, {"Roles": []string{cfg.AdminRole}},
		{"roles": []string{"katui.admin", "Katui.Admin.Extra"}},
	} {
		cookie, path := idp.grant(t, login, claims)
		id, err := finishLogin(login, path, cookie)
		if err != nil || id.AdminAllowed {
			t.Errorf("unexpected access for %v: %+v, %v", claims, id, err)
		}
	}
}

func TestOIDCRejectsInvalidCallbacksBeforeExchanging(t *testing.T) {
	s := localIssuer(t)
	l, err := newOIDC(t.Context(), s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	cookie, path := s.grant(t, l, nil)
	other, alternate := s.grant(t, l, nil)
	expired := *cookie
	expired.Value = "1." + strings.SplitN(cookie.Value, ".", 2)[1]
	expiredPath := strings.Replace(path, l.state(cookie.Value), l.state(expired.Value), 1)
	for _, tc := range []struct {
		path    string
		cookies []*http.Cookie
	}{
		{path, nil}, {alternate, []*http.Cookie{cookie}}, {path, []*http.Cookie{cookie, other}},
		{path + "&state=again", []*http.Cookie{cookie}}, {path + "&code=again", []*http.Cookie{cookie}},
		{path + "&error=access_denied", []*http.Cookie{cookie}}, {expiredPath, []*http.Cookie{&expired}},
		{path + "&iss=wrong", []*http.Cookie{cookie}},
	} {
		if _, err := finishLogin(l, tc.path, tc.cookies...); err != errOIDCLogin {
			t.Errorf("unexpected callback result: %v", err)
		}
	}
	if s.exchanges.Load() != 0 {
		t.Error("sent invalid authorization response to token endpoint")
	}
	// Even if a valid state is preserved, exchanging a different flow's
	// code must fail the provider's PKCE check.
	swapped := strings.Split(path, "&code=")[0] + "&code=" + strings.Split(alternate, "&code=")[1]
	if _, err := finishLogin(l, swapped, cookie); err != errOIDCLogin || s.exchanges.Load() != 1 {
		t.Errorf("expected exactly one rejected token exchange: %v", err)
	}
}

func TestOIDCRejectsUntrustedTokens(t *testing.T) {
	s := localIssuer(t)
	l, err := newOIDC(t.Context(), s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		claim string
		value any
		want  error
	}{
		{"nonce", nil, errOIDCLogin}, {"nonce", "wrong", errOIDCLogin}, {"iss", "another", errOIDCLogin}, {"aud", "wrong", errOIDCLogin},
		{"azp", "wrong", errOIDCLogin}, {"aud", []string{"katui", "others"}, errOIDCLogin}, {"sub", " ", errOIDCLogin},
		{"exp", 1, errOIDCLogin}, {"iat", nil, errOIDCLogin}, {"iat", time.Now().Add(time.Hour).Unix(), errOIDCLogin},
		{"roles", nil, errOIDCRole}, {"roles", []string{"katui.user"}, errOIDCRole}, {"roles", "Katui.User", errOIDCRole},
		{"Roles", []string{"Katui.User"}, errOIDCRole},
	} {
		cookie, path := s.grant(t, l, map[string]any{tc.claim: tc.value})
		if got, err := finishLogin(l, path, cookie); err != tc.want || got != (loginIdentity{}) {
			t.Errorf("accepted invalid %s = %v or unexpected result: %+v %v", tc.claim, tc.value, got, err)
		}
	}
	cookie, path := s.grant(t, l, nil)
	code := strings.Split(path, "&code=")[1]
	item, _ := s.codes.Load(code)
	grant := item.(authGrant)
	grant.raw = grant.raw[:len(grant.raw)-10] + "fake"
	s.codes.Store(code, grant)
	if _, err := finishLogin(l, path, cookie); err != errOIDCLogin {
		t.Errorf("accepted forged token: %v", err)
	}
}

func TestOIDCRejectsUnsafeConfiguration(t *testing.T) {
	s := localIssuer(t)
	for _, origin := range []string{
		"", "http://katui.example", "https://localhost/", "https://localhost?x=1", "https://localhost:99999",
		"https://user@localhost", "https://localhost#x", "https://LOCALHOST", "https://localhost:443", "http://localhost:080",
	} {
		cfg := s.cfg
		cfg.Origin = origin
		if _, err := newOIDC(t.Context(), cfg); err == nil {
			t.Errorf("accepted origin %q", origin)
		}
	}
	for _, tenant := range []string{"unsafe", "missing", "wrong", "unsupported"} {
		cfg := s.cfg
		cfg.Issuer = strings.Replace(cfg.Issuer, "/tenant/", "/"+tenant+"/", 1)
		if _, err := newOIDC(t.Context(), cfg); err == nil {
			t.Errorf("accepted invalid discovery for %q", tenant)
		}
	}
	cfg := s.cfg
	cfg.ClientSecret = ""
	if _, err := newOIDC(t.Context(), cfg); err == nil {
		t.Error("accepted empty secret")
	}
	cfg = s.cfg
	cfg.Origin = "https://katui.example"
	if _, err := newOIDC(t.Context(), cfg); err == nil {
		t.Error("accepted HTTP issuer outside local development")
	}
}
