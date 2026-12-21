package webui

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// OIDCConfig identifies one trusted issuer and a confidential web client.
type OIDCConfig struct {
	Issuer, ClientID, ClientSecret, Origin string
	RequiredRole, AdminRole                string
}

type loginIdentity struct {
	audit        auditScope
	User, Name   string
	Expires      time.Time
	AdminAllowed bool
}

type oidcLogin struct {
	client       *http.Client
	auth         oauth2.Config
	verify       *oidc.IDTokenVerifier
	issuer       string
	requiredRole string
	adminRole    string
	flowCookie   http.Cookie
	stateKey     [32]byte
}

var (
	errOIDCRole  = errors.New("missing required application role")
	errOIDCLogin = errors.New("OIDC sign-in failed")
)

// Plain HTTP is only for local development with a loopback callback.
func oidcURL(raw string, allowLocalHTTP bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || requestHost(u.Host) == "" || u.User != nil || strings.Contains(raw, "#") ||
		strings.HasSuffix(u.Host, ":") || strings.HasPrefix(u.Port(), "0") ||
		(u.Scheme != "https" && !(allowLocalHTTP && u.Scheme == "http" && loopbackHost(u.Hostname()))) {
		return nil, errors.New("expected an HTTPS URL without user information or fragment")
	}
	return u, nil
}

func publicOrigin(raw string) (*url.URL, error) {
	origin, err := oidcURL(raw, true)
	// The browser sends its canonical origin on writes. Reject settings
	// that would prevent a match after an otherwise successful sign-in.
	if err != nil || raw != origin.Scheme+"://"+strings.ToLower(origin.Host) ||
		(origin.Scheme == "https" && origin.Port() == "443") || (origin.Scheme == "http" && origin.Port() == "80") {
		return nil, errors.New("use a lowercase HTTPS origin without a default port or trailing slash for the public URL")
	}
	return origin, nil
}

func newOIDC(ctx context.Context, cfg OIDCConfig) (*oidcLogin, error) {
	origin, err := publicOrigin(cfg.Origin)
	if err != nil {
		return nil, err
	}
	issuer, err := oidcURL(cfg.Issuer, loopbackHost(origin.Hostname()))
	if err != nil || issuer.RawQuery != "" || issuer.ForceQuery {
		return nil, errors.New("invalid OIDC issuer URL")
	}
	if strings.TrimSpace(cfg.ClientID) == "" || strings.TrimSpace(cfg.ClientSecret) == "" {
		return nil, errors.New("OIDC client ID and client secret are required")
	}
	client := &http.Client{
		Timeout: 10 * time.Second,
		// Never forward a code or client secret through a redirect.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, client), cfg.Issuer)
	if err != nil {
		return nil, errors.New("OIDC discovery failed, check the exact issuer and tenant")
	}
	var metadata struct {
		Keys    string   `json:"jwks_uri"`
		Methods []string `json:"token_endpoint_auth_methods_supported"`
	}
	if err := provider.Claims(&metadata); err != nil {
		return nil, errors.New("invalid OIDC discovery metadata")
	}
	endpoint := provider.Endpoint()
	for _, raw := range []string{endpoint.AuthURL, endpoint.TokenURL, metadata.Keys} {
		if _, err := oidcURL(raw, issuer.Scheme == "http"); err != nil {
			return nil, errors.New("invalid or insecure OIDC endpoint")
		}
	}
	// Choose the advertised method explicitly. Auto-detection may retry an
	// exchange with an already spent authorization code.
	switch {
	case metadata.Methods == nil || slices.Contains(metadata.Methods, "client_secret_basic"):
		endpoint.AuthStyle = oauth2.AuthStyleInHeader
	case slices.Contains(metadata.Methods, "client_secret_post"):
		endpoint.AuthStyle = oauth2.AuthStyleInParams
	default:
		return nil, errors.New("OIDC provider does not support client secret authentication")
	}
	l := &oidcLogin{
		client: client, issuer: cfg.Issuer,
		requiredRole: cfg.RequiredRole, adminRole: cfg.AdminRole,
		auth: oauth2.Config{
			ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, Endpoint: endpoint,
			RedirectURL: cfg.Origin + "/oidc/callback", Scopes: []string{oidc.ScopeOpenID, "profile"},
		},
		verify: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
		flowCookie: http.Cookie{
			Name: "__Host-katui-login", Path: "/", HttpOnly: true, Secure: true,
			SameSite: http.SameSiteLaxMode, MaxAge: 5 * 60,
		},
	}
	if origin.Scheme == "http" {
		l.flowCookie.Name, l.flowCookie.Secure = "katui-login-local", false
	}
	rand.Read(l.stateKey[:])
	return l, nil
}

// Bind the returned state to this browser's short-lived nonce and PKCE verifier
// without allocating server sessions for unauthenticated requests.
func (l *oidcLogin) state(value string) string {
	mac := hmac.New(sha256.New, l.stateKey[:])
	mac.Write([]byte(value))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (l *oidcLogin) start(w http.ResponseWriter, r *http.Request) {
	nonce, verifier := rand.Text(), oauth2.GenerateVerifier()
	cookie := l.flowCookie
	cookie.Value = strconv.FormatInt(time.Now().Unix()+int64(cookie.MaxAge), 10) + "." + nonce + "." + verifier
	http.SetCookie(w, &cookie)
	target := l.auth.AuthCodeURL(l.state(cookie.Value), oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier))
	http.Redirect(w, r, target, http.StatusFound)
}

func (l *oidcLogin) callback(w http.ResponseWriter, r *http.Request) (loginIdentity, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	cookies := r.CookiesNamed(l.flowCookie.Name)
	if err != nil || len(cookies) != 1 || len(query["state"]) != 1 ||
		!hmac.Equal([]byte(query.Get("state")), []byte(l.state(cookies[0].Value))) {
		return loginIdentity{}, errOIDCLogin
	}
	clear := l.flowCookie
	clear.MaxAge = -1
	http.SetCookie(w, &clear)
	parts := strings.Split(cookies[0].Value, ".")
	expires, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || len(parts) != 3 || expires <= time.Now().Unix() || query.Has("error") ||
		(query.Has("iss") && (len(query["iss"]) != 1 || query.Get("iss") != l.issuer)) ||
		len(query["code"]) != 1 || query.Get("code") == "" {
		return loginIdentity{}, errOIDCLogin
	}
	nonce, verifier := parts[1], parts[2]
	ctx, cancel := context.WithTimeout(oidc.ClientContext(r.Context(), l.client), 15*time.Second)
	defer cancel()
	token, err := l.auth.Exchange(ctx, query.Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		// OAuth error responses may contain sensitive fields.
		return loginIdentity{}, errOIDCLogin
	}
	raw, _ := token.Extra("id_token").(string)
	id, err := l.verify.Verify(ctx, raw)
	if err != nil || id.Issuer != l.issuer || id.Nonce != nonce || len(id.Audience) != 1 ||
		strings.TrimSpace(id.Subject) == "" || id.IssuedAt.IsZero() || !id.IssuedAt.Before(id.Expiry) ||
		id.IssuedAt.After(time.Now().Add(time.Minute)) {
		return loginIdentity{}, errOIDCLogin
	}
	// OIDC claim names are case-sensitive. Using a struct here would also
	// accept an unrelated "Roles" claim as an authorization grant.
	var claims map[string]any
	if err := id.Claims(&claims); err != nil {
		return loginIdentity{}, errOIDCLogin
	}
	if party, present := claims["azp"]; present && party != l.auth.ClientID {
		return loginIdentity{}, errOIDCLogin
	}
	// Only attribute a request after token and nonce validation. A missing
	// app role still produces an attributable denial, never a login.
	login, _ := claims["preferred_username"].(string)
	scopeID := auditScope{auth: "oidc", actor: cmp.Or(login, id.Subject), subject: id.Subject}
	scopeID.bind(w)
	roles, _ := claims["roles"].([]any)
	if l.requiredRole != "" && !slices.Contains(roles, any(l.requiredRole)) {
		return loginIdentity{}, errOIDCRole
	}
	name, _ := claims["name"].(string)
	// Only immutable claims scope the device profile store. A rename must
	// never give another account access to the previous user's connections.
	scope, _ := json.Marshal([3]string{id.Issuer, l.auth.ClientID, id.Subject})
	hash := sha256.Sum256(scope)
	return loginIdentity{
		audit: scopeID,
		User:  base64.RawURLEncoding.EncodeToString(hash[:]),
		Name:  cmp.Or(name, login, "Signed in"), Expires: id.Expiry,
		AdminAllowed: l.adminRole == "" || slices.Contains(roles, any(l.adminRole)),
	}, nil
}
