package main

import (
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// ---------------------------------------------------------------------------
// HTTP endpoints

func (a *App) registerOAuth(mux *http.ServeMux) {
	o := a.oauth
	if o == nil {
		return
	}
	base := o.publicBase()
	prmStateful := allowHEAD(auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource:               base + "/mcp",
		AuthorizationServers:   []string{base},
		ScopesSupported:        []string{"mcp"},
		BearerMethodsSupported: []string{"header"},
	}))
	prmStateless := allowHEAD(auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource:               base + "/mcp/stateless",
		AuthorizationServers:   []string{base},
		ScopesSupported:        []string{"mcp"},
		BearerMethodsSupported: []string{"header"},
	}))
	for _, path := range []string{
		"/.well-known/oauth-protected-resource",
		"/.well-known/oauth-protected-resource/mcp",
	} {
		mux.Handle(path, a.oauthHostGuard("prm", prmStateful))
	}
	mux.Handle("/.well-known/oauth-protected-resource/mcp/stateless", a.oauthHostGuard("prm_stateless", prmStateless))
	for _, path := range []string{
		"/.well-known/oauth-authorization-server",
		"/.well-known/oauth-authorization-server/mcp",
		"/.well-known/openid-configuration",
		"/.well-known/openid-configuration/mcp",
	} {
		mux.Handle(path, a.oauthHostGuard("as_meta", allowHEAD(http.HandlerFunc(o.handleAuthServerMetadata))))
	}
	mux.Handle("/oauth/register", a.oauthHostGuard("register", http.HandlerFunc(o.handleRegister)))
	mux.Handle("/oauth/authorize", a.oauthHostGuard("authorize", http.HandlerFunc(o.handleAuthorize)))
	mux.Handle("/oauth/token", a.oauthHostGuard("token", http.HandlerFunc(o.handleToken)))
	mux.Handle("/oauth/revoke", a.oauthHostGuard("revoke", http.HandlerFunc(o.handleRevoke)))
}

type headOnlyWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *headOnlyWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.wroteHeader = true
		w.ResponseWriter.WriteHeader(code)
	}
}

func (w *headOnlyWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return len(p), nil
}

func (w *headOnlyWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// allowHEAD serves HTTP HEAD against a GET metadata handler with identical
// status and headers and an empty body, matching Connected Apps probes.
func allowHEAD(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		clone := r.Clone(r.Context())
		clone.Method = http.MethodGet
		hw := &headOnlyWriter{ResponseWriter: w}
		next.ServeHTTP(hw, clone)
		if !hw.wroteHeader {
			hw.WriteHeader(http.StatusOK)
		}
	})
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCaptureWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusCaptureWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// emitOAuthProbe logs only server-owned route/method/status constants (never
// URIs, query strings, headers, client names, or tokens).
func (a *App) emitOAuthProbe(route, method string, status int, reason string) {
	safeMethod := "OTHER"
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodOptions:
		safeMethod = method
	}
	attrs := []slog.Attr{slog.String("route", route), slog.String("method", safeMethod), slog.Int("status", status)}
	if reason != "" {
		attrs = append(attrs, slog.String("reason", reason))
	}
	logEvent(a.requestLogger, slog.LevelInfo, eventOAuth, attrs...)
}

func (a *App) oauthHostGuard(route string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.checkHost(w, r) {
			a.emitOAuthProbe(route, r.Method, http.StatusForbidden, "host_denied")
			return
		}
		sw := &statusCaptureWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		status := sw.status
		if status == 0 {
			status = http.StatusOK
		}
		a.emitOAuthProbe(route, r.Method, status, "")
	})
}

func (o *oauthServer) handleAuthServerMetadata(w http.ResponseWriter, r *http.Request) {
	setOAuthCORS(w, "GET, HEAD, OPTIONS", "Content-Type, Authorization, MCP-Protocol-Version")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	base := o.publicBase()
	meta := oauthex.AuthServerMeta{
		Issuer:                            base,
		AuthorizationEndpoint:             base + "/oauth/authorize",
		TokenEndpoint:                     base + "/oauth/token",
		RegistrationEndpoint:              base + "/oauth/register",
		RevocationEndpoint:                base + "/oauth/revoke",
		ResponseTypesSupported:            []string{"code"},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		TokenEndpointAuthMethodsSupported: []string{"none", "client_secret_post", "client_secret_basic"},
		CodeChallengeMethodsSupported:     []string{"S256"},
		ScopesSupported:                   []string{"mcp", "openid", "profile", "email"},
	}
	payload, err := json.Marshal(meta)
	if err != nil {
		http.Error(w, "failed to encode authorization server metadata", http.StatusInternalServerError)
		return
	}
	// AuthServerMeta always tags jwks_uri, so an empty value would advertise a
	// JWKS endpoint this server does not serve. Drop only that member; every
	// other field order and value stays byte-identical, and Encode's trailing
	// newline is preserved.
	if meta.JWKSURI == "" {
		payload = bytes.Replace(payload, []byte(`,"jwks_uri":""`), nil, 1)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write(append(payload, '\n'))
}

func (o *oauthServer) handleRegister(w http.ResponseWriter, r *http.Request) {
	setOAuthCORS(w, "GET, POST, OPTIONS", "Content-Type, Authorization")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeOAuthError(w, http.StatusMethodNotAllowed, "invalid_request", "POST required")
		return
	}
	c := o.app.config.Get()
	if c.OAuth != nil && c.OAuth.AllowDynamicReg != nil && !*c.OAuth.AllowDynamicReg {
		o.app.emitOAuthProbe("register_check", r.Method, http.StatusForbidden, "dcr_disabled")
		writeOAuthError(w, http.StatusForbidden, "invalid_client_metadata", "dynamic client registration is disabled")
		return
	}
	if !o.registerLimiter.Allow() {
		o.app.emitOAuthProbe("register_check", r.Method, http.StatusTooManyRequests, "rate_limited")
		writeOAuthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "too many registration attempts")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, oauthMaxBodyTokens)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		o.app.emitOAuthProbe("register_check", r.Method, http.StatusBadRequest, "body_unreadable")
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "request body is too large or unreadable")
		return
	}
	var meta oauthex.ClientRegistrationMetadata
	if err := json.Unmarshal(body, &meta); err != nil {
		o.app.emitOAuthProbe("register_check", r.Method, http.StatusBadRequest, "invalid_json")
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "request body must be a JSON object")
		return
	}
	if len(meta.RedirectURIs) == 0 || len(meta.RedirectURIs) > 16 {
		o.app.emitOAuthProbe("register_check", r.Method, http.StatusBadRequest, "redirect_count")
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "one to sixteen redirect_uris are required")
		return
	}
	allowlist := c.OAuth.AllowedRedirectURIs
	if len(allowlist) == 0 {
		allowlist = DefaultOAuthRedirectPatterns()
	}
	for _, uri := range meta.RedirectURIs {
		if _, ok := validRedirectCandidate(uri); !ok {
			o.app.emitOAuthProbe("register_check", r.Method, http.StatusBadRequest, "invalid_redirect_candidate")
			writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect_uri must be a clean https URL or http loopback URL")
			return
		}
		if !matchesAnyRedirectPattern(uri, allowlist) {
			o.app.emitOAuthProbe("register_check", r.Method, http.StatusBadRequest, "redirect_not_in_allowlist")
			writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect_uri is not allowed: "+uri)
			return
		}
	}
	method := strings.TrimSpace(meta.TokenEndpointAuthMethod)
	if method == "" {
		method = "none"
	}
	switch method {
	case "none", "client_secret_post", "client_secret_basic":
	default:
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "unsupported token_endpoint_auth_method")
		return
	}

	clientID := "amg_cid_" + randomHex(16)
	record := oauthClientRecord{
		ClientID:                clientID,
		ClientName:              meta.ClientName,
		RedirectURIs:            append([]string(nil), meta.RedirectURIs...),
		TokenEndpointAuthMethod: method,
		Dynamic:                 true,
		CreatedAt:               time.Now(),
	}
	var rawSecret string
	if method != "none" {
		rawSecret = "amg_cs_" + randomHex(32)
		record.ClientSecretSHA256 = sha256Hex(rawSecret)
	}

	o.mu.Lock()
	if len(o.state.Clients) >= oauthMaxDynamicClients {
		oldest := 0
		for i := range o.state.Clients {
			if o.state.Clients[i].CreatedAt.Before(o.state.Clients[oldest].CreatedAt) {
				oldest = i
			}
		}
		o.state.Clients = append(o.state.Clients[:oldest], o.state.Clients[oldest+1:]...)
	}
	o.state.Clients = append(o.state.Clients, record)
	err = o.saveLocked()
	o.mu.Unlock()
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "could not persist the client registration")
		return
	}

	response := map[string]any{
		"client_id":                  clientID,
		"client_id_issued_at":        record.CreatedAt.Unix(),
		"redirect_uris":              record.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": method,
	}
	if record.ClientName != "" {
		response["client_name"] = record.ClientName
	}
	if rawSecret != "" {
		response["client_secret"] = rawSecret
		response["client_secret_expires_at"] = 0
	}
	writeJSON(w, http.StatusCreated, response)
}

func (o *oauthServer) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	setConsentHeaders(w)
	switch r.Method {
	case http.MethodGet:
		o.authorizeGET(w, r)
	case http.MethodPost:
		o.authorizePOST(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func setConsentHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Frame-Options", "DENY")
	// Omit form-action: Chromium (issue #40923007) and WebKit enforce
	// form-action across every 302/303 redirect target after a form POST,
	// which blocks multi-origin OAuth callback chains (e.g. googleusercontent
	// -> gemini.google.com). default-src 'none' + base-uri 'none' + auto-escaped
	// html/template already prevent script or markup injection.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors 'none'")
	// no-referrer turns the Origin of a normal HTML form POST into "null" in
	// browsers (WHATWG Fetch §4.5), which fails our strict consent check.
	// same-origin preserves the tuple Origin on same-origin form POSTs while
	// sending zero Referer header on the 303 redirect to the client callback.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Cache-Control", "no-store")
}

func (o *oauthServer) authorizeGET(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	clientID := strings.TrimSpace(q.Get("client_id"))
	redirectURI := q.Get("redirect_uri")

	client, ok := o.client(clientID)
	if !ok {
		http.Error(w, "unknown client_id", http.StatusBadRequest)
		return
	}
	if !o.redirectAllowed(client, redirectURI) {
		http.Error(w, "invalid redirect_uri", http.StatusBadRequest)
		return
	}
	if q.Get("response_type") != "code" {
		o.redirectOAuthError(w, r, redirectURI, "invalid_request", "response_type must be code")
		return
	}
	challenge := q.Get("code_challenge")
	challengeMethod := q.Get("code_challenge_method")
	if client.ClientSecretSHA256 == "" || challenge != "" || challengeMethod != "" {
		if challengeMethod != "S256" || !validCodeChallenge(challenge) {
			o.redirectOAuthError(w, r, redirectURI, "invalid_request", "a valid S256 code_challenge is required")
			return
		}
	}
	resource := strings.TrimSpace(q.Get("resource"))
	if !o.resourceAllowed(resource) {
		o.redirectOAuthError(w, r, redirectURI, "invalid_target", "resource is not served by this authorization server")
		return
	}
	scopes := normalizeScopes(q.Get("scope"))
	if !o.ticketLimiter.Allow() {
		http.Error(w, "too many authorization requests", http.StatusTooManyRequests)
		return
	}
	ticket := &oauthTicket{
		ClientID: clientID, RedirectURI: redirectURI, State: q.Get("state"),
		Scopes: scopes, ScopeStr: strings.Join(scopes, " "),
		CodeChallenge: challenge, Resource: resource,
	}
	token := o.mintTicket(ticket)
	o.renderConsent(w, http.StatusOK, ticket, token, clientDisplayName(client), "")
}

func (o *oauthServer) authorizePOST(w http.ResponseWriter, r *http.Request) {
	if !o.consentOriginAllowed(r) {
		http.Error(w, "origin denied", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, oauthMaxBodySmall)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form body", http.StatusBadRequest)
		return
	}
	ticket, ok := o.consumeTicket(r.PostFormValue("csrf_token"))
	if !ok {
		http.Error(w, "invalid or expired authorization session", http.StatusBadRequest)
		return
	}
	if !ticketMatchesForm(ticket, r) {
		http.Error(w, "invalid or expired authorization session", http.StatusBadRequest)
		return
	}
	if r.PostFormValue("decision") == "deny" {
		o.redirectOAuthError(w, r, ticket.RedirectURI, "access_denied", "the resource owner denied the request")
		return
	}
	client, ok := o.client(ticket.ClientID)
	if !ok {
		http.Error(w, "invalid or expired authorization session", http.StatusBadRequest)
		return
	}
	if !o.passkeyLimiter.Allow() {
		http.Error(w, "too many attempts", http.StatusTooManyRequests)
		return
	}
	rawPasskey := strings.TrimSpace(r.PostFormValue("passkey"))
	validRaw := tokenEqual(rawPasskey, o.app.token)
	validStripped := tokenEqual(stripBearerPrefix(rawPasskey), o.app.token)
	if !validRaw && !validStripped {
		token := o.mintTicket(ticket)
		o.renderConsent(w, http.StatusUnauthorized, ticket, token, clientDisplayName(client), "Incorrect owner passkey. Try again.")
		return
	}
	code := o.mintCode(ticket.ClientID, ticket.RedirectURI, ticket.CodeChallenge, ticket.Resource, ticket.Scopes)
	redirectOAuthCode(w, r, ticket.RedirectURI, code, o.publicBase(), ticket.State)
}

func (o *oauthServer) consentOriginAllowed(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) > 1 {
		return false
	}
	origin := strings.TrimSpace(origins[0])
	if origin == "" {
		return false
	}
	if o.originAllowed(origin) {
		return true
	}
	// Privacy shields (Brave, Firefox XOriginPolicy) may still serialize an
	// opaque "null" Origin on a genuine first-party HTML form POST; accept it
	// only when the browser-enforced Fetch Metadata header confirms same-origin.
	if origin == "null" {
		sites := r.Header.Values("Sec-Fetch-Site")
		return len(sites) == 1 && sites[0] == "same-origin"
	}
	return false
}

func stripBearerPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) > 6 && strings.EqualFold(s[:6], "bearer") && (s[6] == ' ' || s[6] == '\t') {
		return strings.TrimSpace(s[6:])
	}
	return s
}

func ticketMatchesForm(ticket *oauthTicket, r *http.Request) bool {
	if r.PostFormValue("client_id") != ticket.ClientID {
		return false
	}
	if r.PostFormValue("redirect_uri") != ticket.RedirectURI {
		return false
	}
	if r.PostFormValue("state") != ticket.State {
		return false
	}
	if r.PostFormValue("code_challenge") != ticket.CodeChallenge {
		return false
	}
	if r.PostFormValue("resource") != ticket.Resource {
		return false
	}
	return normalizeScopeString(r.PostFormValue("scope")) == ticket.ScopeStr
}

func normalizeScopeString(raw string) string {
	return strings.Join(normalizeScopes(raw), " ")
}

func clientDisplayName(client oauthClientRecord) string {
	if name := strings.TrimSpace(client.ClientName); name != "" {
		return name
	}
	return client.ClientID
}

func redirectOAuthCode(w http.ResponseWriter, r *http.Request, rawRedirect, code, issuer, state string) {
	u, err := url.Parse(rawRedirect)
	if err != nil {
		http.Error(w, "invalid redirect_uri", http.StatusBadRequest)
		return
	}
	query := u.Query()
	query.Set("code", code)
	query.Set("iss", issuer)
	if state != "" {
		query.Set("state", state)
	}
	u.RawQuery = query.Encode()
	w.Header().Set("Location", u.String())
	w.WriteHeader(http.StatusSeeOther)
}

func (o *oauthServer) redirectOAuthError(w http.ResponseWriter, r *http.Request, rawRedirect, code, description string) {
	u, err := url.Parse(rawRedirect)
	if err != nil {
		http.Error(w, "invalid redirect_uri", http.StatusBadRequest)
		return
	}
	query := u.Query()
	query.Set("error", code)
	query.Set("error_description", description)
	if state := r.FormValue("state"); state != "" {
		query.Set("state", state)
	} else if state := r.URL.Query().Get("state"); state != "" {
		query.Set("state", state)
	}
	query.Set("iss", o.publicBase())
	u.RawQuery = query.Encode()
	w.Header().Set("Location", u.String())
	w.WriteHeader(http.StatusSeeOther)
}

func (o *oauthServer) handleToken(w http.ResponseWriter, r *http.Request) {
	setOAuthCORS(w, "POST, OPTIONS", "Content-Type, Authorization, MCP-Protocol-Version")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeOAuthError(w, http.StatusMethodNotAllowed, "invalid_request", "POST required")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, oauthMaxBodyTokens)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "malformed form body")
		return
	}
	clientID, clientSecret, usedBasic, credentialsOK := tokenClientCredentials(r)
	if !credentialsOK {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "invalid client authentication")
		return
	}
	client, ok := o.client(clientID)
	if !ok {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "unknown client")
		return
	}
	if client.ClientSecretSHA256 != "" {
		if !secretMatches(client.ClientSecretSHA256, clientSecret) {
			if usedBasic {
				w.Header().Set("WWW-Authenticate", `Basic realm="oauth"`)
			}
			writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "client authentication failed")
			return
		}
	}

	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		o.handleAuthorizationCodeGrant(w, r, clientID)
	case "refresh_token":
		o.handleRefreshGrant(w, r, clientID)
	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "grant_type must be authorization_code or refresh_token")
	}
}

func (o *oauthServer) handleAuthorizationCodeGrant(w http.ResponseWriter, r *http.Request, clientID string) {
	rec, ok := o.consumeCode(r.PostFormValue("code"))
	if !ok {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "authorization code is invalid or expired")
		return
	}
	if rec.ClientID != clientID || rec.RedirectURI != r.PostFormValue("redirect_uri") {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "authorization code does not belong to this client and redirect_uri")
		return
	}
	verifier := r.PostFormValue("code_verifier")
	if rec.CodeChallenge != "" || verifier != "" {
		if rec.CodeChallenge == "" || !validCodeVerifier(verifier) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "a valid PKCE code_verifier is required")
			return
		}
		expected := pkceChallengeForVerifier(verifier)
		if subtle.ConstantTimeCompare([]byte(expected), []byte(rec.CodeChallenge)) != 1 {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "PKCE verification failed")
			return
		}
	}
	resource := strings.TrimSpace(r.PostFormValue("resource"))
	if resource != "" && !o.resourceAllowed(resource) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_target", "resource is not served by this authorization server")
		return
	}
	if rec.Resource != "" && resource != "" && resource != rec.Resource {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "resource does not match authorization request")
		return
	}
	rawAT, rawRT, ttlSec, err := o.issueTokens(clientID, rec.Scopes)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "could not persist issued tokens")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": rawAT, "token_type": "Bearer", "expires_in": advertisedExpiresIn(ttlSec),
		"refresh_token": rawRT, "scope": strings.Join(rec.Scopes, " "),
	})
}

func (o *oauthServer) handleRefreshGrant(w http.ResponseWriter, r *http.Request, clientID string) {
	rawRT := r.PostFormValue("refresh_token")
	if rawRT == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "refresh_token is required")
		return
	}
	resource := strings.TrimSpace(r.PostFormValue("resource"))
	if resource != "" && !o.resourceAllowed(resource) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_target", "resource is not served by this authorization server")
		return
	}
	rawAT, scopes, ttlSec, err := o.refreshAccessToken(rawRT, clientID)
	if errors.Is(err, errInvalidGrant) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "refresh_token is invalid or expired")
		return
	}
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "could not persist refreshed tokens")
		return
	}
	// Gemini requires the refresh token to stay stable across refreshes.
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": rawAT, "token_type": "Bearer", "expires_in": advertisedExpiresIn(ttlSec),
		"refresh_token": rawRT, "scope": strings.Join(scopes, " "),
	})
}

func (o *oauthServer) handleRevoke(w http.ResponseWriter, r *http.Request) {
	setOAuthCORS(w, "POST, OPTIONS", "Content-Type, Authorization")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeOAuthError(w, http.StatusMethodNotAllowed, "invalid_request", "POST required")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, oauthMaxBodySmall)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "malformed form body")
		return
	}
	clientID := strings.TrimSpace(r.PostFormValue("client_id"))
	id, secret, usedBasic, credentialsOK := tokenClientCredentials(r)
	if id != "" {
		clientID = id
	}
	if len(r.Header.Values("Authorization")) > 0 && !credentialsOK {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "invalid client authentication")
		return
	}
	if clientID == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "client_id is required")
		return
	}
	client, ok := o.client(clientID)
	if !ok {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "unknown client_id")
		return
	}
	if client.ClientSecretSHA256 != "" {
		if !credentialsOK || !secretMatches(client.ClientSecretSHA256, secret) {
			if usedBasic {
				w.Header().Set("WWW-Authenticate", `Basic realm="oauth"`)
			}
			writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "client authentication failed")
			return
		}
	}
	if err := o.revokeToken(clientID, r.PostFormValue("token")); err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "could not persist revocation")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

func setOAuthCORS(w http.ResponseWriter, methods, headers string) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", methods)
	w.Header().Set("Access-Control-Allow-Headers", headers)
}

// ---------------------------------------------------------------------------
// Client authentication helpers

// tokenClientCredentials extracts client credentials from HTTP Basic
// (RFC 6749 §2.3.1, form-urlencoded before base64) or the POST form body.
// Sending both a Basic header and a form client_secret is rejected.
func tokenClientCredentials(r *http.Request) (clientID, clientSecret string, usedBasic, ok bool) {
	formSecret := r.PostFormValue("client_secret")
	formID := strings.TrimSpace(r.PostFormValue("client_id"))
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(header), "basic ") {
		usedBasic = true
		raw := strings.TrimSpace(header[len("basic "):])
		decoded, err := base64.StdEncoding.DecodeString(raw)
		if err != nil {
			return "", "", usedBasic, false
		}
		parts := strings.SplitN(string(decoded), ":", 2)
		if len(parts) != 2 {
			return "", "", usedBasic, false
		}
		id, secret := parts[0], parts[1]
		if v, err := url.QueryUnescape(id); err == nil {
			id = v
		}
		if v, err := url.QueryUnescape(secret); err == nil {
			secret = v
		}
		if formSecret != "" {
			return "", "", usedBasic, false
		}
		if formID != "" && formID != id {
			return "", "", usedBasic, false
		}
		return id, secret, usedBasic, id != ""
	}
	return formID, formSecret, false, formID != ""
}

func digestEqual(a, b string) bool {
	if len(a) != len(b) || a == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func secretMatches(expectedSHA256, raw string) bool {
	if raw == "" || expectedSHA256 == "" {
		return false
	}
	return digestEqual(sha256Hex(raw), expectedSHA256)
}

// ---------------------------------------------------------------------------
// JSON and consent rendering

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, status, map[string]string{"error": code, "error_description": description})
}

type oauthConsentView struct {
	ClientName    string
	ClientID      string
	RedirectURI   string
	Scopes        string
	CSRFToken     string
	State         string
	CodeChallenge string
	Resource      string
	Error         string
}

func (o *oauthServer) renderConsent(w http.ResponseWriter, status int, ticket *oauthTicket, csrf, clientName, failure string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	view := oauthConsentView{
		ClientName: clientName, ClientID: ticket.ClientID, RedirectURI: ticket.RedirectURI,
		Scopes: ticket.ScopeStr, CSRFToken: csrf, State: ticket.State,
		CodeChallenge: ticket.CodeChallenge, Resource: ticket.Resource, Error: failure,
	}
	if err := oauthConsentTemplate.Execute(w, view); err != nil {
		// The status line and headers are already on the wire; nothing else
		// can be reported without corrupting the page.
		return
	}
}

var oauthConsentTemplate = template.Must(template.New("consent").Parse(oauthConsentHTML))

const oauthConsentHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Authorize access</title>
<style>
:root { color-scheme: light dark; --ink: #14161a; --muted: #5c6470; --line: #d9dee6; --bg: #f6f7f9; --card: #ffffff; --accent: #2563eb; }
@media (prefers-color-scheme: dark) { :root { --ink: #e8eaee; --muted: #a2aab6; --line: #2c323c; --bg: #11141a; --card: #1a1e25; --accent: #6d9bff; } }
* { box-sizing: border-box; }
body { margin: 0; min-height: 100vh; display: grid; place-items: center; padding: 24px; background: var(--bg); color: var(--ink); font: 16px/1.5 system-ui, -apple-system, "Segoe UI", Roboto, sans-serif; }
main { width: 100%; max-width: 480px; background: var(--card); border: 1px solid var(--line); border-radius: 16px; padding: 28px; box-shadow: 0 10px 30px rgb(0 0 0 / 0.08); }
h1 { margin: 0 0 8px; font-size: 1.35rem; }
p { margin: 0 0 16px; }
.lede { color: var(--muted); }
.error { border: 1px solid #d14343; background: rgb(209 67 67 / 0.1); color: #b3261e; padding: 10px 12px; border-radius: 10px; }
dl { display: grid; grid-template-columns: auto 1fr; gap: 8px 16px; margin: 0 0 20px; font-size: 0.92rem; }
dt { color: var(--muted); }
dd { margin: 0; overflow-wrap: anywhere; }
label { display: block; font-weight: 600; margin-bottom: 6px; }
input[type=password] { width: 100%; padding: 12px; border: 1px solid var(--line); border-radius: 10px; background: transparent; color: inherit; font: inherit; }
.actions { display: flex; gap: 12px; margin-top: 20px; }
button { flex: 1; padding: 12px 16px; border-radius: 10px; border: 1px solid var(--accent); background: var(--accent); color: #fff; font: inherit; font-weight: 600; cursor: pointer; }
button.deny { background: transparent; color: var(--ink); border-color: var(--line); }
</style>
</head>
<body>
<main>
<h1>Authorize access</h1>
<p class="lede"><strong>{{.ClientName}}</strong> is requesting access to this workspace.</p>
{{if .Error}}<p class="error" role="alert">{{.Error}}</p>{{end}}
<dl>
<dt>Client ID</dt><dd>{{.ClientID}}</dd>
<dt>Callback</dt><dd>{{.RedirectURI}}</dd>
<dt>Scopes</dt><dd>{{.Scopes}}</dd>
</dl>
<form method="post" action="/oauth/authorize">
<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
<input type="hidden" name="client_id" value="{{.ClientID}}">
<input type="hidden" name="redirect_uri" value="{{.RedirectURI}}">
<input type="hidden" name="state" value="{{.State}}">
<input type="hidden" name="scope" value="{{.Scopes}}">
<input type="hidden" name="code_challenge" value="{{.CodeChallenge}}">
<input type="hidden" name="resource" value="{{.Resource}}">
<label for="passkey">Owner passkey <span style="font-weight:400;color:var(--muted)">(raw token or Bearer …)</span></label>
<input id="passkey" name="passkey" type="password" autocomplete="off" data-1p-ignore="true" data-lpignore="true" required autofocus>
<div class="actions">
<button type="submit" name="decision" value="authorize">Authorize</button>
<button type="submit" name="decision" value="deny" class="deny" formnovalidate>Deny</button>
</div>
</form>
</main>
</body>
</html>
`
