package main

// OAuth 2.1 authorization server for Google Gemini Web connected apps, Claude
// Web and generic MCP OAuth clients.
//
// The server is deliberately small: a single owner (the static Bearer token)
// approves every grant, and the only durable material is a set of SHA-256
// digests. Plaintext access tokens, refresh tokens and client secrets are
// returned once to the client and never written to disk.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"golang.org/x/time/rate"
)

const (
	oauthMaxDynamicClients = 128
	oauthMaxAccessTokens   = 512
	oauthMaxRefreshTokens  = 256
	oauthMaxCodes          = 256
	oauthMaxTickets        = 256

	oauthCodeTTL       = 5 * time.Minute
	oauthTicketTTL     = 10 * time.Minute
	oauthMaxBodySmall  = 16 << 10
	oauthMaxBodyTokens = 32 << 10

	// oauthCompatExpiresIn is what the token endpoint advertises as
	// expires_in when the server keeps tokens forever (TTL 0). The token
	// itself really never expires; the number exists only because some MCP
	// OAuth clients refuse to accept a missing expires_in and invent a very
	// short internal lifetime when it is absent (for example Claude Code
	// issue #26281), dropping the connection long before a refresh is due.
	// One year is far longer than any client's proactive-refresh window, so
	// a correct client refreshes on its own schedule and the refresh grant
	// keeps returning the same never-expiring refresh token.
	oauthCompatExpiresIn = 365 * 24 * 60 * 60
)

var errInvalidGrant = errors.New("invalid_grant")

// OAuthClientConfig is a client registered in the configuration file. The
// secret is stored as a SHA-256 hex digest so the file never contains the
// plaintext value.
type OAuthClientConfig struct {
	ClientID           string   `json:"client_id"`
	ClientName         string   `json:"client_name,omitempty"`
	ClientSecretSHA256 string   `json:"client_secret_sha256,omitempty"`
	RedirectURIs       []string `json:"redirect_uris,omitempty"`
}

// OAuthConfig enables the bundled OAuth 2.1 authorization server.
type OAuthConfig struct {
	Enabled             bool                `json:"enabled"`
	AllowedRedirectURIs []string            `json:"allowed_redirect_uris,omitempty"`
	AllowDynamicReg     *bool               `json:"allow_dynamic_registration,omitempty"`
	AccessTokenTTLSec   int                 `json:"access_token_ttl_seconds,omitempty"`
	RefreshTokenTTLDays int                 `json:"refresh_token_ttl_days,omitempty"`
	Clients             []OAuthClientConfig `json:"clients,omitempty"`
}

type oauthClientRecord struct {
	ClientID                string    `json:"client_id"`
	ClientName              string    `json:"client_name,omitempty"`
	ClientSecretSHA256      string    `json:"client_secret_sha256,omitempty"`
	RedirectURIs            []string  `json:"redirect_uris,omitempty"`
	TokenEndpointAuthMethod string    `json:"token_endpoint_auth_method,omitempty"`
	Dynamic                 bool      `json:"dynamic,omitempty"`
	CreatedAt               time.Time `json:"created_at"`
}

// ExpiresAt marks when the record dies. The zero time means "never" — the
// default when no TTL is configured — and every reader treats it that way.
// omitzero keeps the zero value out of the state file instead of writing the
// year-1 timestamp, because encoding/json's omitempty never omits a struct.
type oauthAccessToken struct {
	TokenSHA256        string    `json:"token_sha256"`
	ClientID           string    `json:"client_id"`
	Scopes             []string  `json:"scopes,omitempty"`
	ExpiresAt          time.Time `json:"expires_at,omitzero"`
	CreatedAt          time.Time `json:"created_at"`
	RefreshTokenSHA256 string    `json:"refresh_token_sha256,omitempty"`
}

// ExpiresAt uses the same zero-means-never convention as oauthAccessToken.
type oauthRefreshToken struct {
	TokenSHA256 string    `json:"token_sha256"`
	ClientID    string    `json:"client_id"`
	Scopes      []string  `json:"scopes,omitempty"`
	ExpiresAt   time.Time `json:"expires_at,omitzero"`
	CreatedAt   time.Time `json:"created_at"`
}

type oauthState struct {
	Clients       []oauthClientRecord `json:"clients,omitempty"`
	AccessTokens  []oauthAccessToken  `json:"access_tokens,omitempty"`
	RefreshTokens []oauthRefreshToken `json:"refresh_tokens,omitempty"`
}

type oauthCode struct {
	Code          string
	ClientID      string
	RedirectURI   string
	Scopes        []string
	CodeChallenge string
	Resource      string
	CreatedAt     time.Time
	ExpiresAt     time.Time
}

type oauthTicket struct {
	ClientID      string
	RedirectURI   string
	State         string
	Scopes        []string
	ScopeStr      string
	CodeChallenge string
	Resource      string
	CreatedAt     time.Time
	ExpiresAt     time.Time
}

type oauthServer struct {
	app       *App
	statePath string

	mu      sync.Mutex
	state   oauthState
	codes   map[string]*oauthCode
	tickets map[string]*oauthTicket

	registerLimiter *rate.Limiter
	ticketLimiter   *rate.Limiter
	passkeyLimiter  *rate.Limiter
}

func newOAuthServer(a *App) (*oauthServer, error) {
	c := a.config.Get()
	o := &oauthServer{
		app:             a,
		statePath:       filepath.Join(c.StateDir, "oauth", "state.json"),
		codes:           make(map[string]*oauthCode),
		tickets:         make(map[string]*oauthTicket),
		registerLimiter: rate.NewLimiter(rate.Every(2*time.Second), 10),
		ticketLimiter:   rate.NewLimiter(rate.Limit(5), 30),
		passkeyLimiter:  rate.NewLimiter(rate.Every(time.Second), 5),
	}
	b, err := os.ReadFile(o.statePath)
	switch {
	case err == nil:
		if err := json.Unmarshal(b, &o.state); err != nil {
			return nil, fmt.Errorf("oauth state %s is unreadable: %w", o.statePath, err)
		}
	case errors.Is(err, os.ErrNotExist):
	default:
		return nil, err
	}
	o.mu.Lock()
	changed := o.sweepLocked(time.Now())
	var saveErr error
	if changed {
		saveErr = o.saveLocked()
	}
	o.mu.Unlock()
	if saveErr != nil {
		return nil, saveErr
	}
	return o, nil
}

func (o *oauthServer) publicBase() string {
	return strings.TrimSuffix(strings.TrimSpace(o.app.config.Get().PublicURL), "/")
}

func randomHex(n int) string {
	b := make([]byte, n)
	// crypto/rand.Read never returns an error on supported platforms; a
	// failure here means the process cannot mint unguessable credentials.
	if _, err := rand.Read(b); err != nil {
		panic("oauth: crypto/rand unavailable: " + err.Error())
	}
	return hex.EncodeToString(b)
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (o *oauthServer) saveLocked() error {
	b, err := json.MarshalIndent(o.state, "", "  ")
	if err != nil {
		return err
	}
	return atomicFile(o.statePath, append(b, '\n'), 0600)
}

// sweepLocked drops expired access and refresh tokens, plus access tokens whose
// refresh token was dropped. A zero ExpiresAt means the record never expires,
// so it is kept. It reports whether the state changed.
func (o *oauthServer) sweepLocked(now time.Time) bool {
	changed := false
	access := make([]oauthAccessToken, 0, len(o.state.AccessTokens))
	for _, t := range o.state.AccessTokens {
		if t.ExpiresAt.IsZero() || now.Before(t.ExpiresAt) {
			access = append(access, t)
		} else {
			changed = true
		}
	}
	refresh := make([]oauthRefreshToken, 0, len(o.state.RefreshTokens))
	for _, t := range o.state.RefreshTokens {
		if t.ExpiresAt.IsZero() || now.Before(t.ExpiresAt) {
			refresh = append(refresh, t)
		} else {
			changed = true
		}
	}
	if len(refresh) != len(o.state.RefreshTokens) {
		live := make(map[string]bool, len(refresh))
		for _, t := range refresh {
			live[t.TokenSHA256] = true
		}
		kept := access[:0]
		for _, t := range access {
			if t.RefreshTokenSHA256 == "" || live[t.RefreshTokenSHA256] {
				kept = append(kept, t)
			} else {
				changed = true
			}
		}
		access = kept
	}
	o.state.AccessTokens = access
	o.state.RefreshTokens = refresh
	return changed
}

// client resolves a static configuration client first, then a dynamically
// registered one.
func (o *oauthServer) client(clientID string) (oauthClientRecord, bool) {
	if clientID == "" {
		return oauthClientRecord{}, false
	}
	if c := o.app.config.Get(); c.OAuth != nil {
		for _, cl := range c.OAuth.Clients {
			if cl.ClientID != clientID {
				continue
			}
			return oauthClientRecord{
				ClientID:                cl.ClientID,
				ClientName:              cl.ClientName,
				ClientSecretSHA256:      cl.ClientSecretSHA256,
				RedirectURIs:            cl.RedirectURIs,
				TokenEndpointAuthMethod: clientAuthMethod(cl.ClientSecretSHA256),
			}, true
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, cl := range o.state.Clients {
		if cl.ClientID == clientID {
			return cl, true
		}
	}
	return oauthClientRecord{}, false
}

func clientAuthMethod(secretSHA256 string) string {
	if secretSHA256 == "" {
		return "none"
	}
	return "client_secret_post"
}

// ---------------------------------------------------------------------------
// Pending codes and consent tickets

func (o *oauthServer) mintCode(clientID, redirectURI, challenge, resource string, scopes []string) string {
	now := time.Now()
	code := "amg_ac_" + randomHex(32)
	o.mu.Lock()
	for key, c := range o.codes {
		if now.After(c.ExpiresAt) {
			delete(o.codes, key)
		}
	}
	if len(o.codes) >= oauthMaxCodes {
		var oldestKey string
		var oldest time.Time
		for key, c := range o.codes {
			if oldestKey == "" || c.CreatedAt.Before(oldest) {
				oldestKey, oldest = key, c.CreatedAt
			}
		}
		delete(o.codes, oldestKey)
	}
	o.codes[code] = &oauthCode{
		Code: code, ClientID: clientID, RedirectURI: redirectURI, Scopes: scopes,
		CodeChallenge: challenge, Resource: resource, CreatedAt: now, ExpiresAt: now.Add(oauthCodeTTL),
	}
	o.mu.Unlock()
	return code
}

func (o *oauthServer) consumeCode(raw string) (*oauthCode, bool) {
	if raw == "" {
		return nil, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	c, ok := o.codes[raw]
	if !ok {
		return nil, false
	}
	delete(o.codes, raw)
	if time.Now().After(c.ExpiresAt) {
		return nil, false
	}
	return c, true
}

func (o *oauthServer) mintTicket(t *oauthTicket) string {
	token := randomHex(32)
	now := time.Now()
	t.CreatedAt = now
	t.ExpiresAt = now.Add(oauthTicketTTL)
	o.mu.Lock()
	for key, existing := range o.tickets {
		if now.After(existing.ExpiresAt) {
			delete(o.tickets, key)
		}
	}
	if len(o.tickets) >= oauthMaxTickets {
		var oldestKey string
		var oldest time.Time
		for key, existing := range o.tickets {
			if oldestKey == "" || existing.CreatedAt.Before(oldest) {
				oldestKey, oldest = key, existing.CreatedAt
			}
		}
		delete(o.tickets, oldestKey)
	}
	o.tickets[token] = t
	o.mu.Unlock()
	return token
}

func (o *oauthServer) consumeTicket(raw string) (*oauthTicket, bool) {
	if raw == "" {
		return nil, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	t, ok := o.tickets[raw]
	if !ok {
		return nil, false
	}
	delete(o.tickets, raw)
	if time.Now().After(t.ExpiresAt) {
		return nil, false
	}
	return t, true
}

// ---------------------------------------------------------------------------
// Token lifecycle

// verifyAccessToken resolves a plaintext access token without persisting the
// plaintext; only its digest is compared.
func (o *oauthServer) verifyAccessToken(raw string) (*oauthAccessToken, error) {
	if !strings.HasPrefix(raw, "amg_at_") {
		return nil, auth.ErrInvalidToken
	}
	hash := sha256Hex(raw)
	now := time.Now()
	o.mu.Lock()
	changed := o.sweepLocked(now)
	var found *oauthAccessToken
	for i := range o.state.AccessTokens {
		if digestEqual(o.state.AccessTokens[i].TokenSHA256, hash) {
			rec := o.state.AccessTokens[i]
			found = &rec
			break
		}
	}
	if changed {
		_ = o.saveLocked()
	}
	o.mu.Unlock()
	if found == nil || (!found.ExpiresAt.IsZero() && !now.Before(found.ExpiresAt)) {
		return nil, auth.ErrInvalidToken
	}
	return found, nil
}

// expiryAfter returns the absolute expiry for a lifetime measured from now.
// A non-positive lifetime is the "never expires" sentinel: the zero time.
func expiryAfter(now time.Time, lifetime time.Duration) time.Time {
	if lifetime <= 0 {
		return time.Time{}
	}
	return now.Add(lifetime)
}

// advertisedExpiresIn is the expires_in hint sent to the OAuth client. A server
// TTL of 0 keeps the token forever, but the response still carries a long
// finite number so clients that cannot handle a missing expires_in do not
// invent a short lifetime of their own. See oauthCompatExpiresIn.
func advertisedExpiresIn(ttlSec int) int {
	if ttlSec <= 0 {
		return oauthCompatExpiresIn
	}
	return ttlSec
}

func (o *oauthServer) issueTokens(clientID string, scopes []string) (string, string, int, error) {
	c := o.app.config.Get()
	// Zero is the default and means "never expires"; a positive value is the
	// optional operator-set limit. The returned int is the raw configured TTL,
	// and the handler advertises it through advertisedExpiresIn.
	ttlSec := 0
	refreshDays := 0
	if c.OAuth != nil && c.OAuth.AccessTokenTTLSec > 0 {
		ttlSec = c.OAuth.AccessTokenTTLSec
	}
	if c.OAuth != nil && c.OAuth.RefreshTokenTTLDays > 0 {
		refreshDays = c.OAuth.RefreshTokenTTLDays
	}
	now := time.Now()
	rawAT := "amg_at_" + randomHex(32)
	rawRT := "amg_rt_" + randomHex(32)
	rtHash := sha256Hex(rawRT)

	o.mu.Lock()
	o.sweepLocked(now)
	if len(o.state.RefreshTokens) >= oauthMaxRefreshTokens {
		o.evictOldestRefreshLocked()
	}
	o.state.RefreshTokens = append(o.state.RefreshTokens, oauthRefreshToken{
		TokenSHA256: rtHash, ClientID: clientID, Scopes: scopes,
		ExpiresAt: expiryAfter(now, time.Duration(refreshDays)*24*time.Hour), CreatedAt: now,
	})
	if len(o.state.AccessTokens) >= oauthMaxAccessTokens {
		o.evictOldestAccessLocked()
	}
	o.state.AccessTokens = append(o.state.AccessTokens, oauthAccessToken{
		TokenSHA256: sha256Hex(rawAT), ClientID: clientID, Scopes: scopes,
		ExpiresAt: expiryAfter(now, time.Duration(ttlSec)*time.Second), CreatedAt: now,
		RefreshTokenSHA256: rtHash,
	})
	err := o.saveLocked()
	o.mu.Unlock()
	if err != nil {
		return "", "", 0, err
	}
	return rawAT, rawRT, ttlSec, nil
}

// refreshAccessToken extends the lifetime of the existing refresh token and
// mints a new access token for it. The refresh token itself is never rotated.
func (o *oauthServer) refreshAccessToken(rawRT, clientID string) (string, []string, int, error) {
	c := o.app.config.Get()
	ttlSec := 0
	refreshDays := 0
	if c.OAuth != nil && c.OAuth.AccessTokenTTLSec > 0 {
		ttlSec = c.OAuth.AccessTokenTTLSec
	}
	if c.OAuth != nil && c.OAuth.RefreshTokenTTLDays > 0 {
		refreshDays = c.OAuth.RefreshTokenTTLDays
	}
	now := time.Now()
	hash := sha256Hex(rawRT)
	rawAT := "amg_at_" + randomHex(32)

	o.mu.Lock()
	o.sweepLocked(now)
	matched := -1
	for i := range o.state.RefreshTokens {
		if digestEqual(o.state.RefreshTokens[i].TokenSHA256, hash) && o.state.RefreshTokens[i].ClientID == clientID {
			matched = i
			break
		}
	}
	if matched < 0 {
		o.mu.Unlock()
		return "", nil, 0, errInvalidGrant
	}
	o.state.RefreshTokens[matched].ExpiresAt = expiryAfter(now, time.Duration(refreshDays)*24*time.Hour)
	scopes := append([]string(nil), o.state.RefreshTokens[matched].Scopes...)
	if len(o.state.AccessTokens) >= oauthMaxAccessTokens {
		o.evictOldestAccessLocked()
	}
	o.state.AccessTokens = append(o.state.AccessTokens, oauthAccessToken{
		TokenSHA256: sha256Hex(rawAT), ClientID: clientID, Scopes: scopes,
		ExpiresAt: expiryAfter(now, time.Duration(ttlSec)*time.Second), CreatedAt: now,
		RefreshTokenSHA256: hash,
	})
	err := o.saveLocked()
	o.mu.Unlock()
	if err != nil {
		return "", nil, 0, err
	}
	return rawAT, scopes, ttlSec, nil
}

// refreshRecord returns the stored refresh token for a plaintext value, using
// the same digest-only comparison as the token endpoint.
func (o *oauthServer) refreshRecord(raw string) (oauthRefreshToken, bool) {
	hash := sha256Hex(raw)
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, t := range o.state.RefreshTokens {
		if digestEqual(t.TokenSHA256, hash) {
			return t, true
		}
	}
	return oauthRefreshToken{}, false
}

func (o *oauthServer) revokeToken(clientID, raw string) error {
	if raw == "" {
		return nil
	}
	hash := sha256Hex(raw)
	o.mu.Lock()
	defer o.mu.Unlock()
	changed := false

	access := make([]oauthAccessToken, 0, len(o.state.AccessTokens))
	for _, t := range o.state.AccessTokens {
		if t.TokenSHA256 == hash && (clientID == "" || t.ClientID == clientID) {
			changed = true
			continue
		}
		access = append(access, t)
	}
	o.state.AccessTokens = access

	refresh := make([]oauthRefreshToken, 0, len(o.state.RefreshTokens))
	revokedRefresh := false
	for _, t := range o.state.RefreshTokens {
		if t.TokenSHA256 == hash && (clientID == "" || t.ClientID == clientID) {
			changed = true
			revokedRefresh = true
			continue
		}
		refresh = append(refresh, t)
	}
	o.state.RefreshTokens = refresh
	if revokedRefresh {
		kept := make([]oauthAccessToken, 0, len(o.state.AccessTokens))
		for _, t := range o.state.AccessTokens {
			if t.RefreshTokenSHA256 == hash {
				changed = true
				continue
			}
			kept = append(kept, t)
		}
		o.state.AccessTokens = kept
	}
	if !changed {
		return nil
	}
	return o.saveLocked()
}

func (o *oauthServer) evictOldestAccessLocked() {
	if len(o.state.AccessTokens) == 0 {
		return
	}
	oldest := 0
	for i := range o.state.AccessTokens {
		if o.state.AccessTokens[i].CreatedAt.Before(o.state.AccessTokens[oldest].CreatedAt) {
			oldest = i
		}
	}
	o.state.AccessTokens = append(o.state.AccessTokens[:oldest], o.state.AccessTokens[oldest+1:]...)
}

func (o *oauthServer) evictOldestRefreshLocked() {
	if len(o.state.RefreshTokens) == 0 {
		return
	}
	oldest := 0
	for i := range o.state.RefreshTokens {
		if o.state.RefreshTokens[i].CreatedAt.Before(o.state.RefreshTokens[oldest].CreatedAt) {
			oldest = i
		}
	}
	dropped := o.state.RefreshTokens[oldest].TokenSHA256
	o.state.RefreshTokens = append(o.state.RefreshTokens[:oldest], o.state.RefreshTokens[oldest+1:]...)
	kept := make([]oauthAccessToken, 0, len(o.state.AccessTokens))
	for _, t := range o.state.AccessTokens {
		if t.RefreshTokenSHA256 != dropped {
			kept = append(kept, t)
		}
	}
	o.state.AccessTokens = kept
}
