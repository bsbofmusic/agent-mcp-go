package main

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

const (
	oauthLoopbackPattern127       = "http://127.0.0.1:*"
	oauthLoopbackPatternLocalhost = "http://localhost:*"
)

// DefaultOAuthRedirectPatterns lists the hosted callbacks of the clients AMG
// supports out of the box plus loopback callbacks for desktop clients.
func DefaultOAuthRedirectPatterns() []string {
	return []string{
		"https://*.googleusercontent.com/*",
		"https://*.google.com/*",
		"https://oauth-redirect.googleusercontent.com/*",
		"https://oauth-redirect-sandbox.googleusercontent.com/*",
		"https://oauth-redirect-test.googleusercontent.com/*",
		"https://gemini.google.com/*",
		"https://claude.ai/*",
		"https://*.anthropic.com/*",
		"https://chatgpt.com/*",
		"https://*.openai.com/*",
		"http://127.0.0.1:*",
		"http://localhost:*",
	}
}

func (o *oauthServer) redirectAllowed(client oauthClientRecord, redirectURI string) bool {
	c := o.app.config.Get()
	if c.OAuth == nil || redirectURI == "" {
		return false
	}
	if _, ok := validRedirectCandidate(redirectURI); !ok {
		return false
	}
	allowlist := c.OAuth.AllowedRedirectURIs
	if len(allowlist) == 0 {
		allowlist = DefaultOAuthRedirectPatterns()
	}
	if !matchesAnyRedirectPattern(redirectURI, allowlist) {
		return false
	}
	if len(client.RedirectURIs) == 0 {
		return true
	}
	if client.Dynamic {
		for _, registered := range client.RedirectURIs {
			if registered == redirectURI {
				return true
			}
		}
		return false
	}
	return matchesAnyRedirectPattern(redirectURI, client.RedirectURIs)
}

func (o *oauthServer) resourceAllowed(resource string) bool {
	if resource == "" {
		return true
	}
	base := o.publicBase()
	return oauthex.MatchesResource([]string{base, base + "/mcp", base + "/mcp/stateless"}, resource)
}

func (o *oauthServer) originAllowed(origin string) bool {
	if origin == "" {
		return true
	}
	got, ok := canonicalOrigin(origin)
	if !ok {
		return false
	}
	if want, ok := canonicalOrigin(o.publicBase()); ok && got == want {
		return true
	}
	if want, ok := canonicalOrigin("http://" + o.app.config.Get().Listen); ok && got == want {
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// Redirect URI validation

func validRedirectCandidate(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Opaque != "" {
		return nil, false
	}
	if u.Fragment != "" || u.RawFragment != "" || u.User != nil {
		return nil, false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if scheme != "https" {
		if scheme != "http" || (host != "127.0.0.1" && host != "localhost") {
			return nil, false
		}
	}
	if hasParentSegment(u.Path) {
		return nil, false
	}
	if port := u.Port(); port != "" {
		if _, err := strconv.Atoi(port); err != nil {
			return nil, false
		}
	}
	return u, true
}

func hasParentSegment(path string) bool {
	for _, segment := range strings.Split(path, "/") {
		if segment == ".." {
			return true
		}
	}
	return false
}

// validateRedirectPattern accepts an exact redirect URI, a loopback wildcard,
// or an HTTPS prefix wildcard ending in "/*" (optionally with a "*.domain"
// subdomain wildcard).
func validateRedirectPattern(raw string) error {
	p := strings.TrimSpace(raw)
	if p == "" {
		return errors.New("redirect URI pattern must not be empty")
	}
	if p == oauthLoopbackPattern127 || p == oauthLoopbackPatternLocalhost || p == "https://*" {
		return nil
	}
	if strings.HasSuffix(p, "/*") {
		base := strings.TrimSuffix(p, "*")
		lowerBase := strings.ToLower(base)
		check := base
		hasSubWildcard := strings.HasPrefix(lowerBase, "https://*.")
		if hasSubWildcard {
			check = "https://wildcard." + base[len("https://*."):]
		}
		u, err := url.Parse(check)
		if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" {
			return fmt.Errorf("invalid redirect URI wildcard: %s", p)
		}
		if !strings.EqualFold(u.Scheme, "https") {
			return fmt.Errorf("redirect URI wildcard must use https: %s", p)
		}
		if hasSubWildcard {
			domain := strings.TrimPrefix(strings.ToLower(u.Hostname()), "wildcard.")
			if domain == "" || strings.Contains(domain, "*") || strings.Count(domain, ".") < 1 {
				return fmt.Errorf("redirect URI host wildcard requires a registrable domain: %s", p)
			}
		}
		if !strings.HasSuffix(u.Path, "/") || hasParentSegment(u.Path) {
			return fmt.Errorf("redirect URI wildcard must end in a clean path prefix: %s", p)
		}
		return nil
	}
	if _, ok := validRedirectCandidate(p); !ok {
		return fmt.Errorf("invalid redirect URI: %s", p)
	}
	return nil
}

func normalizedHTTPSPort(port string) string {
	if port == "443" {
		return ""
	}
	return port
}

// matchRedirectPattern reports whether candidate matches one configured
// pattern. The candidate is always validated first, so a malformed or
// non-TLS (non-loopback) callback can never match.
func matchRedirectPattern(candidate, pattern string) bool {
	cu, ok := validRedirectCandidate(candidate)
	if !ok {
		return false
	}
	p := strings.TrimSpace(pattern)
	switch p {
	case "https://*":
		return strings.EqualFold(cu.Scheme, "https")
	case oauthLoopbackPattern127, oauthLoopbackPatternLocalhost:
		if !strings.EqualFold(cu.Scheme, "http") {
			return false
		}
		host := strings.ToLower(cu.Hostname())
		if p == oauthLoopbackPattern127 {
			return host == "127.0.0.1"
		}
		return host == "localhost"
	}
	if strings.HasSuffix(p, "/*") {
		prefix := strings.TrimSuffix(p, "*")
		wildcardSub := strings.HasPrefix(strings.ToLower(prefix), "https://*.")
		parseTarget := prefix
		if wildcardSub {
			parseTarget = "https://wildcard." + prefix[len("https://*."):]
		}
		pu, err := url.Parse(parseTarget)
		if err != nil || pu.Host == "" || !strings.EqualFold(cu.Scheme, "https") {
			return false
		}
		if wildcardSub {
			baseDomain := strings.ToLower(strings.TrimPrefix(pu.Hostname(), "wildcard."))
			gotHost := strings.ToLower(cu.Hostname())
			if !strings.HasSuffix(gotHost, "."+baseDomain) || normalizedHTTPSPort(cu.Port()) != normalizedHTTPSPort(pu.Port()) {
				return false
			}
		} else if !strings.EqualFold(cu.Hostname(), pu.Hostname()) || normalizedHTTPSPort(cu.Port()) != normalizedHTTPSPort(pu.Port()) {
			return false
		}
		return cu.Path == pu.Path || strings.HasPrefix(cu.Path, pu.Path)
	}
	pu, ok := validRedirectCandidate(p)
	if !ok {
		return false
	}
	return strings.EqualFold(cu.Scheme, pu.Scheme) &&
		strings.EqualFold(cu.Host, pu.Host) &&
		cu.Path == pu.Path &&
		cu.RawQuery == pu.RawQuery
}

func matchesAnyRedirectPattern(candidate string, patterns []string) bool {
	for _, pattern := range patterns {
		if matchRedirectPattern(candidate, pattern) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Scope and PKCE helpers

func normalizeScopes(raw string) []string {
	scopes := make([]string, 0, 4)
	seen := map[string]bool{}
	for _, s := range strings.Fields(raw) {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		scopes = append(scopes, s)
	}
	if len(scopes) == 0 {
		return []string{"mcp"}
	}
	if !seen["mcp"] {
		scopes = append(scopes, "mcp")
	}
	return scopes
}

func validCodeChallenge(s string) bool {
	if len(s) < 43 || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

func validCodeVerifier(s string) bool {
	if len(s) < 43 || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '-' || r == '_' || r == '.' || r == '~' {
			continue
		}
		return false
	}
	return true
}

func pkceChallengeForVerifier(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
