package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The OAuth lifetime contract as of v2.0.3:
//
//	TTL 0 (the default) -> the server never expires the token. ExpiresAt is the
//	zero time, the sweep keeps it, and the token endpoint advertises the long
//	compatibility expires_in so a client that cannot handle a missing value
//	does not invent a short lifetime of its own.
//	TTL > 0 -> the optional operator limit is honoured exactly as before.
//
// Never-expiring grants can still be revoked or evicted at capacity.

const (
	oauthLifetimeClientID     = "gemini-web"
	oauthLifetimeClientSecret = "gemini-secret-0123456789"
	oauthLifetimeRedirectURI  = "https://oauth-redirect.googleusercontent.com/r/gemini-web"
	oauthLifetimeInitialize   = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"gemini-web","version":"1"}}}`
)

func oauthLifetimeServer(t *testing.T, mutateConfig func(*OAuthConfig)) (*App, *httptest.Server, string) {
	t.Helper()
	return v113OriginServer(t, func(cfg *Config) {
		cfg.OAuth = &OAuthConfig{
			Enabled: true,
			Clients: []OAuthClientConfig{{
				ClientID:           oauthLifetimeClientID,
				ClientName:         "Gemini Web",
				ClientSecretSHA256: sha256Hex(oauthLifetimeClientSecret),
				RedirectURIs:       []string{"https://oauth-redirect.googleusercontent.com/r/*"},
			}},
		}
		if mutateConfig != nil {
			mutateConfig(cfg.OAuth)
		}
	})
}

// mintTokens runs the authorization-code flow end to end and returns the token
// response plus the primary access and refresh token strings.
func mintTokens(t *testing.T, server *httptest.Server, client *http.Client, ownerToken string) (map[string]any, string, string) {
	t.Helper()
	base := server.URL
	verifier, challenge := oauthPKCEPair()
	params := oauthFlowParams{
		ClientID: oauthLifetimeClientID, RedirectURI: oauthLifetimeRedirectURI,
		State: "lifetime-state", Scope: "mcp", Challenge: challenge, Resource: base + "/mcp",
	}
	csrf := oauthCSRFToken(t, oauthAuthorizeGET(t, client, base, params))
	consent := oauthConsent(t, client, base, params, csrf, ownerToken, base, "authorize")
	if consent.StatusCode != http.StatusSeeOther {
		t.Fatalf("consent status %d: %s", consent.StatusCode, oauthBody(t, consent))
	}
	code := oauthLocationCode(t, consent)
	tokens := oauthExchangeCode(t, client, base, oauthLifetimeClientID, oauthLifetimeClientSecret, oauthLifetimeRedirectURI, verifier, code)
	accessToken, _ := tokens["access_token"].(string)
	refreshToken, _ := tokens["refresh_token"].(string)
	if accessToken == "" || refreshToken == "" {
		t.Fatalf("token response lacks tokens: %v", tokens)
	}
	return tokens, accessToken, refreshToken
}

func TestOAuthNeverExpiringTokensByDefault(t *testing.T) {
	app, server, ownerToken := oauthLifetimeServer(t, nil)
	base := server.URL
	client := oauthNoRedirectClient(server)

	// The configuration default is 0, and 0 must survive normalization as 0
	// rather than being replaced by the old 30-day / 90-day defaults.
	if ttl := app.config.Get().OAuth.AccessTokenTTLSec; ttl != 0 {
		t.Fatalf("default access_token_ttl_seconds = %d, want 0 (never expires)", ttl)
	}
	if days := app.config.Get().OAuth.RefreshTokenTTLDays; days != 0 {
		t.Fatalf("default refresh_token_ttl_days = %d, want 0 (never expires)", days)
	}

	tokens, accessToken, refreshToken := mintTokens(t, server, client, ownerToken)

	if got, _ := tokens["expires_in"].(float64); int(got) != oauthCompatExpiresIn {
		t.Fatalf("expires_in = %v, want compatibility hint %d", tokens["expires_in"], oauthCompatExpiresIn)
	}

	atRec, err := app.oauth.verifyAccessToken(accessToken)
	if err != nil {
		t.Fatalf("never-expiring access token must verify: %v", err)
	}
	if !atRec.ExpiresAt.IsZero() {
		t.Fatalf("access token expires_at = %v, want zero time", atRec.ExpiresAt)
	}
	rtRec, ok := app.oauth.refreshRecord(refreshToken)
	if !ok {
		t.Fatal("refresh token record missing")
	}
	if !rtRec.ExpiresAt.IsZero() {
		t.Fatalf("refresh token expires_at = %v, want zero time", rtRec.ExpiresAt)
	}

	// The persistent state must not carry a year-1 timestamp: omitzero keeps
	// the key out entirely, so a reader can tell "never" from "long ago".
	raw, err := os.ReadFile(filepath.Join(app.config.Get().StateDir, "oauth", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "0001-01-01") {
		t.Fatalf("state file serialized the zero time instead of omitting it")
	}

	for userID, token := range map[string]string{
		"owner:bearer":                   ownerToken,
		"oauth:" + oauthLifetimeClientID: accessToken,
	} {
		info, err := app.verifyBearerToken(context.Background(), token, nil)
		if err != nil {
			t.Fatalf("verifyBearerToken for %s: %v", userID, err)
		}
		if !info.Expiration.IsZero() {
			t.Errorf("TokenInfo.Expiration for %s = %v, want zero", userID, info.Expiration)
		}
		if info.UserID != userID {
			t.Errorf("TokenInfo.UserID = %q, want %q", info.UserID, userID)
		}
	}

	// A live request proves the token is usable on the real MCP path.
	session := oauthMCPInitialize(t, client, base, accessToken)
	oauthMCPTool(t, client, base, accessToken, session, "brief")
}

func TestOAuthNeverExpiringTokenRequiresMCPScope(t *testing.T) {
	app, server, _ := oauthLifetimeServer(t, nil)
	const accessToken = "amg_at_no-mcp-scope"
	app.oauth.mu.Lock()
	app.oauth.state.AccessTokens = append(app.oauth.state.AccessTokens, oauthAccessToken{
		TokenSHA256: sha256Hex(accessToken), ClientID: oauthLifetimeClientID, Scopes: []string{"other"},
	})
	app.oauth.mu.Unlock()

	resp := oauthMCPSend(t, oauthNoRedirectClient(server), server.URL, accessToken, "", oauthLifetimeInitialize)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("access token without mcp scope status = %d, want 403", resp.StatusCode)
	}
	challenge := resp.Header.Get("WWW-Authenticate")
	if !strings.Contains(challenge, `error="insufficient_scope"`) || !strings.Contains(challenge, `scope="mcp"`) {
		t.Fatalf("WWW-Authenticate = %q, want insufficient_scope for mcp", challenge)
	}
}

func TestOAuthNeverExpiringTokenSurvivesSweep(t *testing.T) {
	app, _, _ := oauthLifetimeServer(t, nil)
	o := app.oauth

	o.mu.Lock()
	o.state.AccessTokens = append(o.state.AccessTokens, oauthAccessToken{
		TokenSHA256: sha256Hex("amg_at_never-access"), ClientID: "client", CreatedAt: time.Now().Add(-48 * time.Hour),
	})
	o.state.RefreshTokens = append(o.state.RefreshTokens, oauthRefreshToken{
		TokenSHA256: sha256Hex("amg_rt_never-refresh"), ClientID: "client", CreatedAt: time.Now().Add(-48 * time.Hour),
	})
	changed := o.sweepLocked(time.Now().AddDate(10, 0, 0))
	keptAccess, keptRefresh := len(o.state.AccessTokens), len(o.state.RefreshTokens)
	o.mu.Unlock()

	if changed {
		t.Fatal("sweep reported a change while only never-expiring records were present")
	}
	if keptAccess != 1 || keptRefresh != 1 {
		t.Fatalf("sweep dropped never-expiring records: access=%d refresh=%d", keptAccess, keptRefresh)
	}

	// A decade later the access token still verifies, which is the whole point
	// of the zero sentinel.
	if _, err := o.verifyAccessToken("amg_at_never-access"); err != nil {
		t.Fatalf("never-expiring token stopped verifying: %v", err)
	}
}

func TestOAuthPositiveTTLStillExpires(t *testing.T) {
	app, server, ownerToken := oauthLifetimeServer(t, func(o *OAuthConfig) {
		o.AccessTokenTTLSec = 120
		o.RefreshTokenTTLDays = 1
	})
	client := oauthNoRedirectClient(server)

	tokens, accessToken, refreshToken := mintTokens(t, server, client, ownerToken)
	if got, _ := tokens["expires_in"].(float64); int(got) != 120 {
		t.Fatalf("expires_in = %v, want the configured 120", tokens["expires_in"])
	}
	atRec, err := app.oauth.verifyAccessToken(accessToken)
	if err != nil {
		t.Fatalf("fresh access token must verify: %v", err)
	}
	info, err := app.verifyBearerToken(context.Background(), accessToken, nil)
	if err != nil {
		t.Fatalf("verifyBearerToken: %v", err)
	}
	if !info.Expiration.Equal(atRec.ExpiresAt) {
		t.Fatalf("TokenInfo.Expiration = %v, want %v", info.Expiration, atRec.ExpiresAt)
	}
	if until := time.Until(info.Expiration); until <= 0 || until > 2*time.Minute {
		t.Fatalf("access token lifetime = %v, want about 120s", until)
	}
	rtRec, ok := app.oauth.refreshRecord(refreshToken)
	if !ok {
		t.Fatal("refresh token record missing")
	}
	if until := time.Until(rtRec.ExpiresAt); until <= 0 || until > 25*time.Hour {
		t.Fatalf("refresh token lifetime = %v, want about 24h", until)
	}

	if resp := oauthMCPSend(t, client, server.URL, accessToken, "", oauthLifetimeInitialize); resp.StatusCode != http.StatusOK {
		t.Fatalf("fresh access token status = %d, want 200", resp.StatusCode)
	}
	// The store must reject the token even within the SDK's 30s clock skew.
	app.oauth.mu.Lock()
	for i := range app.oauth.state.AccessTokens {
		app.oauth.state.AccessTokens[i].ExpiresAt = time.Now().Add(-5 * time.Second)
	}
	app.oauth.mu.Unlock()
	if resp := oauthMCPSend(t, client, server.URL, accessToken, "", oauthLifetimeInitialize); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired access token status = %d, want 401", resp.StatusCode)
	}

	app.oauth.mu.Lock()
	for i := range app.oauth.state.RefreshTokens {
		app.oauth.state.RefreshTokens[i].ExpiresAt = time.Now().Add(-time.Minute)
	}
	if !app.oauth.sweepLocked(time.Now()) {
		app.oauth.mu.Unlock()
		t.Fatal("sweep did not drop expired tokens under a positive TTL")
	}
	app.oauth.mu.Unlock()

	if _, err := app.oauth.verifyAccessToken(accessToken); err == nil {
		t.Fatal("expired access token still verified")
	}
}

// TestOAuthRefreshOnNeverExpiringGrant keeps the refresh grant usable and keeps
// the refresh token stable: a never-expiring server must not force re-consent.
func TestOAuthRefreshOnNeverExpiringGrant(t *testing.T) {
	app, server, ownerToken := oauthLifetimeServer(t, nil)
	client := oauthNoRedirectClient(server)
	base := server.URL

	_, accessToken, refreshToken := mintTokens(t, server, client, ownerToken)
	_ = accessToken

	refreshOnce := func(wantNewAccess bool, previousAccess string) map[string]any {
		t.Helper()
		response := oauthSend(t, client, http.MethodPost, base+"/oauth/token", oauthFormContentType, url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {refreshToken},
			"client_id":     {oauthLifetimeClientID},
			"client_secret": {oauthLifetimeClientSecret},
		}.Encode(), nil)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("refresh grant status %d: %s", response.StatusCode, oauthBody(t, response))
		}
		return oauthJSON(t, response)
	}

	first := refreshOnce(true, "")
	firstAccess, _ := first["access_token"].(string)
	if firstAccess == "" || firstAccess == accessToken {
		t.Fatalf("refresh did not mint a new access token: %v", first)
	}
	if got, _ := first["refresh_token"].(string); got != refreshToken {
		t.Fatal("refresh token rotated; a never-expiring grant must stay stable")
	}
	if got, _ := first["expires_in"].(float64); int(got) != oauthCompatExpiresIn {
		t.Fatalf("refreshed expires_in = %v, want %d", first["expires_in"], oauthCompatExpiresIn)
	}

	rec, err := app.oauth.verifyAccessToken(firstAccess)
	if err != nil {
		t.Fatalf("refreshed access token must verify: %v", err)
	}
	if !rec.ExpiresAt.IsZero() {
		t.Fatalf("refreshed access token expires_at = %v, want zero", rec.ExpiresAt)
	}
	rtRec, ok := app.oauth.refreshRecord(refreshToken)
	if !ok {
		t.Fatal("refresh token disappeared after a refresh")
	}
	if !rtRec.ExpiresAt.IsZero() {
		t.Fatalf("refresh token expiry became %v after a refresh, want zero", rtRec.ExpiresAt)
	}

	// Refreshing repeatedly must keep working: a client that refreshes hourly
	// for years never hits a wall.
	for i := 0; i < 3; i++ {
		tokens := refreshOnce(true, firstAccess)
		next, _ := tokens["access_token"].(string)
		if next == "" {
			t.Fatalf("refresh %d returned no access token", i)
		}
		if _, err := app.oauth.verifyAccessToken(next); err != nil {
			t.Fatalf("refresh %d access token must verify: %v", i, err)
		}
	}
}

// TestOAuthRevokeStillKillsNeverExpiringToken proves the survival of the only
// revocation path: TTL 0 means the server will not expire the grant, but an
// explicit revoke still ends it immediately.
func TestOAuthRevokeStillKillsNeverExpiringToken(t *testing.T) {
	app, server, ownerToken := oauthLifetimeServer(t, nil)
	client := oauthNoRedirectClient(server)
	base := server.URL

	_, accessToken, refreshToken := mintTokens(t, server, client, ownerToken)
	if _, err := app.oauth.verifyAccessToken(accessToken); err != nil {
		t.Fatalf("token must start valid: %v", err)
	}

	// Revoking the refresh token must also revoke the access tokens minted
	// from it, exactly as before.
	response := oauthSend(t, client, http.MethodPost, base+"/oauth/revoke", oauthFormContentType, url.Values{
		"token":           {refreshToken},
		"token_type_hint": {"refresh_token"},
		"client_id":       {oauthLifetimeClientID},
		"client_secret":   {oauthLifetimeClientSecret},
	}.Encode(), nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("revoke status %d: %s", response.StatusCode, oauthBody(t, response))
	}

	if _, err := app.oauth.verifyAccessToken(accessToken); err == nil {
		t.Fatal("revoked access token still verified; revoke must stay authoritative")
	}
	refreshAgain := oauthSend(t, client, http.MethodPost, base+"/oauth/token", oauthFormContentType, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {oauthLifetimeClientID},
		"client_secret": {oauthLifetimeClientSecret},
	}.Encode(), nil)
	if refreshAgain.StatusCode != http.StatusBadRequest {
		t.Fatalf("refresh after revoke status %d, want 400: %s", refreshAgain.StatusCode, oauthBody(t, refreshAgain))
	}
	if _, err := app.verifyBearerToken(context.Background(), accessToken, nil); err == nil {
		t.Fatal("revoked token passed verifyBearerToken")
	}
}

// TestOAuthStateSurvivesRestartWithNeverExpiringTokens proves an upgrade or a
// restart does not invalidate the live grants already on disk.
func TestOAuthStateSurvivesRestartWithNeverExpiringTokens(t *testing.T) {
	app, server, ownerToken := oauthLifetimeServer(t, nil)
	client := oauthNoRedirectClient(server)
	stateDir := app.config.Get().StateDir

	_, accessToken, refreshToken := mintTokens(t, server, client, ownerToken)
	statePath := filepath.Join(stateDir, "oauth", "state.json")
	before, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}

	// Rebuild the OAuth server from the persisted file, the same path a
	// restart takes. The legacy positive-TTL records must not be dropped by
	// the never-expire sweep.
	reloaded, err := newOAuthServer(app)
	if err != nil {
		t.Fatalf("reload from state file: %v", err)
	}
	if _, err := reloaded.verifyAccessToken(accessToken); err != nil {
		t.Fatalf("access token did not survive the restart: %v", err)
	}
	rtRec, ok := reloaded.refreshRecord(refreshToken)
	if !ok || !rtRec.ExpiresAt.IsZero() {
		t.Fatalf("refresh token did not survive the restart: ok=%v rec=%+v", ok, rtRec)
	}
	after, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("reload rewrote the state file for never-expiring tokens")
	}
}

// TestOAuthLegacyPositiveTTLRecordSurvivesUpgrade pins the production upgrade
// path: tokens already issued under the old 30-day / 90-day defaults keep their
// absolute ExpiresAt and stay valid until that time, while the new default only
// applies to tokens issued from now on.
func TestOAuthLegacyPositiveTTLRecordSurvivesUpgrade(t *testing.T) {
	app, _, _ := oauthLifetimeServer(t, nil)
	o := app.oauth

	legacyExpiry := time.Now().Add(9 * 24 * time.Hour).Truncate(time.Second)
	o.mu.Lock()
	o.state.AccessTokens = append(o.state.AccessTokens, oauthAccessToken{
		TokenSHA256: sha256Hex("amg_at_legacy"), ClientID: "legacy",
		ExpiresAt: legacyExpiry, CreatedAt: time.Now().Add(-21 * 24 * time.Hour),
	})
	o.state.RefreshTokens = append(o.state.RefreshTokens, oauthRefreshToken{
		TokenSHA256: sha256Hex("amg_rt_legacy"), ClientID: "legacy",
		ExpiresAt: time.Now().Add(60 * 24 * time.Hour), CreatedAt: time.Now().Add(-30 * 24 * time.Hour),
	})
	o.mu.Unlock()

	rec, err := o.verifyAccessToken("amg_at_legacy")
	if err != nil {
		t.Fatalf("legacy access token must verify: %v", err)
	}
	if rec.ExpiresAt.IsZero() {
		t.Fatal("a legacy record must keep its absolute expiry, not become never-expiring")
	}
	if !rec.ExpiresAt.Equal(legacyExpiry) {
		t.Fatalf("legacy expiry changed to %v, want %v", rec.ExpiresAt, legacyExpiry)
	}
	if _, ok := o.refreshRecord("amg_rt_legacy"); !ok {
		t.Fatal("legacy refresh token must survive the upgrade")
	}
}

// TestOAuthConfigTTLBoundsAndZeroAccepted checks the validation that replaced
// the old implicit defaults: 0 is valid and means "never", the documented
// positive ranges are still enforced, and gaps below the floor are rejected.
func TestOAuthConfigTTLBoundsAndZeroAccepted(t *testing.T) {
	base := func() *Config {
		return &Config{
			PublicURL: "https://amg.example.com",
			OAuth:     &OAuthConfig{Enabled: true},
		}
	}
	if err := normalizeOAuthConfig(base()); err != nil {
		t.Fatalf("default 0/0 must be accepted: %v", err)
	}
	cases := []struct {
		name string
		set  int
		days int
		ok   bool
	}{
		{"zero both", 0, 0, true},
		{"minimum access", 60, 0, true},
		{"maximum access", 31536000, 0, true},
		{"below access floor", 59, 0, false},
		{"above access ceiling", 31536001, 0, false},
		{"minimum refresh", 0, 1, true},
		{"maximum refresh", 0, 365, true},
		{"negative access", -1, 0, false},
		{"negative refresh", 0, -1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base()
			cfg.OAuth.AccessTokenTTLSec = tc.set
			cfg.OAuth.RefreshTokenTTLDays = tc.days
			err := normalizeOAuthConfig(cfg)
			if tc.ok && err != nil {
				t.Fatalf("expected valid, got %v", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("expected a validation error")
			}
			if tc.ok && (cfg.OAuth.AccessTokenTTLSec != tc.set || cfg.OAuth.RefreshTokenTTLDays != tc.days) {
				t.Fatalf("normalization changed explicit values: access=%d refresh=%d",
					cfg.OAuth.AccessTokenTTLSec, cfg.OAuth.RefreshTokenTTLDays)
			}
		})
	}
}

// TestOAuthStateJSONOmitsZeroExpiry pins the wire shape of the state file: the
// never sentinel is an absent key, not the year-1 timestamp.
func TestOAuthStateJSONOmitsZeroExpiry(t *testing.T) {
	payload, err := json.Marshal(oauthState{
		AccessTokens:  []oauthAccessToken{{TokenSHA256: "a", ClientID: "c", CreatedAt: time.Now()}},
		RefreshTokens: []oauthRefreshToken{{TokenSHA256: "r", ClientID: "c", CreatedAt: time.Now()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := string(payload)
	if strings.Contains(text, "0001-01-01") {
		t.Fatalf("zero expiry serialized as a timestamp: %s", text)
	}
	if strings.Contains(text, "expires_at") {
		t.Fatalf("zero expiry key present: %s", text)
	}

	// A positive expiry must still be written, and must round-trip.
	at := oauthAccessToken{TokenSHA256: "a", ClientID: "c", ExpiresAt: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC), CreatedAt: time.Now()}
	payload, err = json.Marshal(at)
	if err != nil {
		t.Fatal(err)
	}
	var decoded oauthAccessToken
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.ExpiresAt.Equal(at.ExpiresAt) {
		t.Fatalf("positive expiry round-trip = %v, want %v", decoded.ExpiresAt, at.ExpiresAt)
	}
}

// TestOAuthCompatExpiresInIsLongEnough keeps the compatibility hint above every
// known client's internal fallback (Claude Code's 30-minute-to-24-hour range)
// so a client that honours expires_in never refreshes defensively.
func TestOAuthCompatExpiresInIsLongEnough(t *testing.T) {
	if oauthCompatExpiresIn < 365*24*60*60 {
		t.Fatalf("compatibility expires_in = %d, want at least one year", oauthCompatExpiresIn)
	}
	if advertisedExpiresIn(0) != oauthCompatExpiresIn {
		t.Fatalf("advertisedExpiresIn(0) = %d", advertisedExpiresIn(0))
	}
	if advertisedExpiresIn(3600) != 3600 {
		t.Fatalf("advertisedExpiresIn must pass a configured TTL through, got %d", advertisedExpiresIn(3600))
	}
}
