package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

const maxPermittedFile = int64(1024 * 1024 * 1024)

type Config struct {
	Listen                 string            `json:"listen"`
	WorkRoot               string            `json:"work_root"`
	DefaultWorkdir         string            `json:"default_workdir,omitempty"`
	SkillsRoot             string            `json:"skills_root,omitempty"`
	SkillsRoots            []string          `json:"skills_roots,omitempty"`
	StateDir               string            `json:"state_dir"`
	TokenFile              string            `json:"token_file"`
	PublicURL              string            `json:"public_url,omitempty"`
	AllowedOrigins         []string          `json:"allowed_origins,omitempty"`
	AgentGatewayAdminURL   string            `json:"agentgateway_admin_url,omitempty"`
	AgentGatewayConfigPath string            `json:"agentgateway_config_path,omitempty"`
	MCPServers             []MCPServerConfig `json:"mcp_servers,omitempty"`
	ExecutableDirs         []string          `json:"executable_dirs,omitempty"`
	BootstrapFiles         []string          `json:"bootstrap_files,omitempty"`
	AnnotationsMode        string            `json:"annotations_mode,omitempty"`
	OAuth                  *OAuthConfig      `json:"oauth,omitempty"`
	Ignore                 *IgnoreConfig     `json:"ignore,omitempty"`
	MaxFileBytes           int64             `json:"max_file_bytes,omitempty"`
	MaxOutputBytes         int               `json:"max_output_bytes,omitempty"`
	CommandTimeoutSec      int               `json:"command_timeout_seconds,omitempty"`
	DefaultYieldMS         int               `json:"default_yield_ms,omitempty"`
	MaxYieldMS             int               `json:"max_yield_ms,omitempty"`
	MaxShellSessions       int               `json:"max_shell_sessions,omitempty"`
	MaxSearchEntries       int               `json:"max_search_entries,omitempty"`
	MaxSearchDepth         int               `json:"max_search_depth,omitempty"`
	MaxSearchFileBytes     int               `json:"max_search_file_bytes,omitempty"`
	MaxImageBytes          int               `json:"max_image_bytes,omitempty"`
	MCPDiscoveryTimeoutSec int               `json:"mcp_discovery_timeout_seconds,omitempty"`
	MCPScanWorkers         int               `json:"mcp_scan_workers,omitempty"`
	// SkillIndexEntryBytes and SkillIndexMaxBytes bound the initialize-only
	// Skills index: per-entry description and the whole described section.
	// Entry bytes are real bytes; the section may grow by a name-only tail so
	// every Skill name stays visible without a second skills_list call.
	SkillIndexEntryBytes int `json:"skill_index_entry_bytes,omitempty"`
	SkillIndexMaxBytes   int `json:"skill_index_max_bytes,omitempty"`
	// InitializeMaxBytes is the single hard ceiling for initialize instructions.
	// It exists because AGENTS.md and bootstrap_files each had an independent
	// max_output_bytes budget, so the worst case was about 1 MiB and a host
	// truncation silently ate the tail. Truncation order is Skills, bootstrap,
	// project rules; the fixed brief and environment never truncate.
	InitializeMaxBytes int `json:"initialize_max_bytes,omitempty"`
	// DebugRequestPhases keeps the per-request phase trace lines. It is off by
	// default in v2: slow-call warnings and final outcomes are still journaled,
	// while the ~41% of volume that only mattered while diagnosing the merged
	// surface is opt-in.
	DebugRequestPhases *bool `json:"debug_request_phases,omitempty"`
}

type MCPServerConfig struct {
	Name           string `json:"name"`
	URL            string `json:"url"`
	BearerTokenEnv string `json:"bearer_token_env,omitempty"`
}

// requestPhaseDebugOn reports whether per-phase journal lines are kept. The
// v2 default is off so a production journal stays readable; an operator sets
// debug_request_phases=true for one bounded investigation.
func (c Config) requestPhaseDebugOn() bool {
	return c.DebugRequestPhases != nil && *c.DebugRequestPhases
}

type ConfigStore struct {
	mu   sync.RWMutex
	path string
	cfg  Config
}

// defaultWorkdir is the out-of-the-box starting directory for relative paths
// and for tools that do not take an explicit directory. It is always inside
// WorkRoot; WorkRoot stays the security confinement boundary.
func (c Config) defaultWorkdir() string {
	if strings.TrimSpace(c.DefaultWorkdir) != "" {
		return filepath.Clean(c.DefaultWorkdir)
	}
	return filepath.Clean(c.WorkRoot)
}

// allowsOrigin reports whether a browser or desktop client origin may carry
// authenticated MCP requests. The configured public origin is always
// allowed. Additional remote client origins are opt-in via allowed_origins;
// "*" allows any origin and therefore disables the browser-side origin
// restriction entirely.
func (c Config) allowsOrigin(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return true
	}
	// "*" disables the origin restriction entirely, including for origins
	// that do not canonicalize ("null", malformed values).
	for _, allowed := range c.AllowedOrigins {
		if allowed == "*" {
			return true
		}
	}
	canonical, ok := canonicalOrigin(origin)
	if !ok {
		return false
	}
	if public, ok := canonicalOrigin(strings.TrimSuffix(strings.TrimSpace(c.PublicURL), "/")); ok && public == canonical {
		return true
	}
	for _, allowed := range c.AllowedOrigins {
		if allowed == canonical {
			return true
		}
	}
	return false
}

// canonicalOrigin parses a bare origin (scheme://host[:port]) and returns its
// canonical RFC 6454 form. Origins are case-insensitive: "HTTPS://Claude.AI"
// and "https://claude.ai" are the same origin. Anything that is not a bare
// origin -- opaque URIs, userinfo, a path, query, fragment, surrounding or
// embedded whitespace, and the literal "null" -- is rejected, so a malformed
// value can never be matched by accident.
func canonicalOrigin(raw string) (string, bool) {
	if raw == "" || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, " \t\r\n") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Opaque != "" || u.User != nil {
		return "", false
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host), true
}

// normalizeAllowedOrigins trims and validates the configured origin
// allowlist. Every entry must be "*" or a bare origin: scheme and host only,
// without path, query, fragment, credentials or trailing slash. Desktop
// clients use custom schemes (app://obsidian.md, vscode-webview://...,
// tauri://localhost) and are accepted as long as scheme and host are set.
func normalizeAllowedOrigins(entries []string) ([]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(entries))
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			return nil, errors.New("allowed_origins entries must not be empty")
		}
		if entry == "*" {
			out = append(out, "*")
			continue
		}
		canonical, ok := canonicalOrigin(entry)
		if !ok {
			return nil, fmt.Errorf("allowed_origins entry must be a bare scheme://host origin without path, query, fragment or credentials: %s", entry)
		}
		out = append(out, canonical)
	}
	return out, nil
}

// verifyDirWithinRoot proves that dir is a directory inside workRoot both
// lexically and after symlink resolution. A lexical check alone cannot see
// through a symlink that lives inside workRoot and points outside of it, so
// the resolved path is also opened through os.Root: the kernel VFS refuses to
// leave the root, which rejects the escape even if the link target changes
// between the check and the actual use.
func verifyDirWithinRoot(workRoot, dir string) error {
	p, err := resolveWorkPath(workRoot, dir)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(filepath.Clean(workRoot), p)
	if err != nil || !filepath.IsLocal(rel) {
		return errors.New("path escapes configured work_root")
	}
	rootFD, err := os.OpenRoot(workRoot)
	if err != nil {
		return err
	}
	defer rootFD.Close()
	if rel == "." {
		return nil
	}
	info, err := rootFD.Stat(rel)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("not a directory: %s", dir)
	}
	return nil
}

// normalizeAndValidateDynamicFields normalizes and validates the hot-tunable
// dynamic settings that are not covered by numeric tuning ranges: bootstrap
// files (absolute, resolved inside work_root) and the annotations mode. It is
// shared by file loading and ConfigStore.Update so a hot update cannot
// introduce a state that a restart would reject.
func (c *Config) normalizeAndValidateDynamicFields() error {
	clean := make([]string, len(c.BootstrapFiles))
	for i, file := range c.BootstrapFiles {
		trimmed := strings.TrimSpace(file)
		if strings.ContainsRune(trimmed, '\x00') {
			return errors.New("bootstrap_files entries must not contain NUL")
		}
		if trimmed == "" || !filepath.IsAbs(trimmed) {
			return errors.New("bootstrap_files must contain non-empty absolute paths")
		}
		resolved, err := resolveConfigPath(*c, trimmed)
		if err != nil {
			return fmt.Errorf("bootstrap_files entry must stay inside work_root: %w", err)
		}
		if strings.TrimSpace(resolved) != resolved {
			return errors.New("bootstrap_files entries must not resolve to leading or trailing whitespace")
		}
		clean[i] = resolved
	}
	mode := strings.ToLower(strings.TrimSpace(c.AnnotationsMode))
	if mode == "" {
		mode = "default"
	}
	if mode != "default" && mode != "trusted" {
		return fmt.Errorf("annotations_mode must be \"default\" or \"trusted\", got %q", mode)
	}
	c.BootstrapFiles = clean
	c.AnnotationsMode = mode
	return nil
}

// normalizeAndValidateAgentGateway validates the two optional AgentGateway
// coordinates. Route discovery reads the Admin API URL and the operator's
// config path only when they are set, so an empty value keeps shared MCP
// clearly unconfigured rather than guessing a host or a home directory.
func (c *Config) normalizeAndValidateAgentGateway() error {
	adminURL := strings.TrimSpace(c.AgentGatewayAdminURL)
	if adminURL != "" {
		if strings.ContainsRune(adminURL, 0) {
			return errors.New("agentgateway_admin_url must not contain NUL")
		}
		u, err := url.Parse(adminURL)
		if err != nil {
			return fmt.Errorf("agentgateway_admin_url must be a valid URL: %w", err)
		}
		if scheme := strings.ToLower(u.Scheme); scheme != "http" && scheme != "https" {
			return errors.New("agentgateway_admin_url must use http:// or https://")
		}
		if u.Host == "" {
			return errors.New("agentgateway_admin_url must include a host")
		}
		if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
			return errors.New("agentgateway_admin_url must not contain credentials, query, or fragment")
		}
	}
	configPath := strings.TrimSpace(c.AgentGatewayConfigPath)
	if configPath != "" {
		if strings.ContainsRune(configPath, 0) {
			return errors.New("agentgateway_config_path must not contain NUL")
		}
		if !filepath.IsAbs(configPath) {
			return errors.New("agentgateway_config_path must be an absolute path")
		}
	}
	c.AgentGatewayAdminURL = adminURL
	c.AgentGatewayConfigPath = configPath
	return nil
}

var (
	mcpServerNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	mcpTokenEnvPattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func (c Config) validateMCPServers() error {
	if len(c.MCPServers) > 0 && c.AgentGatewayAdminURL != "" {
		return errors.New("mcp_servers and agentgateway_admin_url are mutually exclusive")
	}
	seen := make(map[string]bool, len(c.MCPServers))
	for i, server := range c.MCPServers {
		if !mcpServerNamePattern.MatchString(server.Name) {
			return fmt.Errorf("mcp_servers[%d].name must match [A-Za-z0-9][A-Za-z0-9_-]*", i)
		}
		key := strings.ToLower(server.Name)
		if seen[key] {
			return fmt.Errorf("mcp_servers[%d].name duplicates an earlier source name (case-insensitive)", i)
		}
		seen[key] = true
		if !validMCPServerURL(server.URL) {
			// Never echo the URL: even an invalid entry may contain credentials.
			return fmt.Errorf("mcp_servers[%d].url must be HTTPS or literal loopback HTTP without credentials, a query, or a fragment", i)
		}
		if server.BearerTokenEnv != "" && !mcpTokenEnvPattern.MatchString(server.BearerTokenEnv) {
			return fmt.Errorf("mcp_servers[%d].bearer_token_env must be an environment variable name", i)
		}
	}
	return nil
}

func validMCPServerURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || strings.ContainsAny(raw, " \t\r\n#") || u.Opaque != "" ||
		u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return false
		}
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		addr, err := netip.ParseAddr(u.Hostname())
		return err == nil && addr.Zone() == "" && addr.IsLoopback()
	default:
		return false
	}
}

func readConfig(path string) (Config, error) {
	c := (Config{}).withTuningDefaults()
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, err
	}
	if c.WorkRoot == "" || c.TokenFile == "" || c.StateDir == "" || c.Listen == "" {
		return c, errors.New("listen, work_root, state_dir and token_file are required")
	}
	if !strings.HasPrefix(c.Listen, "127.0.0.1:") && !strings.HasPrefix(c.Listen, "[::1]:") {
		return c, errors.New("refusing non-loopback listener; use the existing HTTPS reverse proxy")
	}
	if err := c.validateTuning(); err != nil {
		return c, err
	}
	if !filepath.IsAbs(c.WorkRoot) || !filepath.IsAbs(c.StateDir) {
		return c, errors.New("work_root and state_dir must be absolute paths")
	}
	if strings.TrimSpace(c.DefaultWorkdir) != "" {
		if !filepath.IsAbs(c.DefaultWorkdir) {
			return c, errors.New("default_workdir must be an absolute path")
		}
		if _, err := resolveWorkPath(c.WorkRoot, c.DefaultWorkdir); err != nil {
			return c, fmt.Errorf("default_workdir must stay inside work_root: %w", err)
		}
		st, err := os.Stat(c.DefaultWorkdir)
		if err != nil || !st.IsDir() {
			return c, fmt.Errorf("default_workdir must be an existing directory: %s", c.DefaultWorkdir)
		}
		if err := verifyDirWithinRoot(c.WorkRoot, c.DefaultWorkdir); err != nil {
			return c, fmt.Errorf("default_workdir must resolve inside work_root: %w", err)
		}
	}
	for _, directory := range c.ExecutableDirs {
		if !filepath.IsAbs(directory) || strings.ContainsRune(directory, os.PathListSeparator) {
			return c, errors.New("executable_dirs must contain absolute directories without path-list separators")
		}
	}
	for _, directory := range c.SkillsRoots {
		if !filepath.IsAbs(directory) || strings.ContainsRune(directory, 0) {
			return c, errors.New("skills_roots must contain non-empty absolute paths without NUL")
		}
	}
	if err := c.normalizeAndValidateDynamicFields(); err != nil {
		return c, err
	}
	if err := c.normalizeAndValidateAgentGateway(); err != nil {
		return c, err
	}
	if err := c.validateMCPServers(); err != nil {
		return c, err
	}
	origins, err := normalizeAllowedOrigins(c.AllowedOrigins)
	if err != nil {
		return c, err
	}
	c.AllowedOrigins = origins
	if err := c.Ignore.validate(); err != nil {
		return c, err
	}
	if err := normalizeOAuthConfig(&c); err != nil {
		return c, err
	}
	return c, nil
}

// normalizeOAuthConfig validates and completes the optional OAuth section.
// Everything omitted in the file gets a safe default, so enabling OAuth only
// requires public_url and (for pre-registered clients) a client list.
func normalizeOAuthConfig(c *Config) error {
	o := c.OAuth
	if o == nil || !o.Enabled {
		return nil
	}
	base := strings.TrimSuffix(strings.TrimSpace(c.PublicURL), "/")
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Opaque != "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.RawFragment != "" {
		return errors.New("oauth requires public_url to be a bare origin URL without path, query, or fragment")
	}
	if scheme := strings.ToLower(u.Scheme); scheme != "http" && scheme != "https" {
		return errors.New("oauth public_url must use http:// or https://")
	}
	c.PublicURL = base

	if len(o.AllowedRedirectURIs) == 0 {
		o.AllowedRedirectURIs = DefaultOAuthRedirectPatterns()
	}
	for _, pattern := range o.AllowedRedirectURIs {
		if err := validateRedirectPattern(pattern); err != nil {
			return fmt.Errorf("oauth allowed_redirect_uris: %w", err)
		}
	}

	// TTL 0 is the default and means the server never expires the token.
	// A positive value keeps the optional time limit; anything between the
	// documented floor and ceiling is accepted.
	if o.AccessTokenTTLSec != 0 && (o.AccessTokenTTLSec < 60 || o.AccessTokenTTLSec > 365*86400) {
		return errors.New("oauth access_token_ttl_seconds must be 0 (never expires) or between 60 and 31536000")
	}
	if o.RefreshTokenTTLDays != 0 && (o.RefreshTokenTTLDays < 1 || o.RefreshTokenTTLDays > 365) {
		return errors.New("oauth refresh_token_ttl_days must be 0 (never expires) or between 1 and 365")
	}

	seen := make(map[string]bool, len(o.Clients))
	for i := range o.Clients {
		client := &o.Clients[i]
		client.ClientID = strings.TrimSpace(client.ClientID)
		if client.ClientID == "" {
			return errors.New("oauth clients must have a non-empty client_id")
		}
		if seen[client.ClientID] {
			return fmt.Errorf("oauth client_id is duplicated: %s", client.ClientID)
		}
		seen[client.ClientID] = true
		if client.ClientSecretSHA256 != "" {
			if len(client.ClientSecretSHA256) != 64 {
				return fmt.Errorf("oauth client %s client_secret_sha256 must be a SHA-256 hex digest", client.ClientID)
			}
			for _, r := range client.ClientSecretSHA256 {
				if !isHexDigit(r) {
					return fmt.Errorf("oauth client %s client_secret_sha256 must be a SHA-256 hex digest", client.ClientID)
				}
			}
			client.ClientSecretSHA256 = strings.ToLower(client.ClientSecretSHA256)
		}
		for _, uri := range client.RedirectURIs {
			if err := validateRedirectPattern(uri); err != nil {
				return fmt.Errorf("oauth client %s redirect_uris: %w", client.ClientID, err)
			}
		}
	}
	return nil
}

func isHexDigit(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F'
}

func cloneConfigSlices(c Config) Config {
	out := c
	out.AllowedOrigins = append([]string(nil), c.AllowedOrigins...)
	out.BootstrapFiles = append([]string(nil), c.BootstrapFiles...)
	out.SkillsRoots = append([]string(nil), c.SkillsRoots...)
	out.MCPServers = append([]MCPServerConfig(nil), c.MCPServers...)
	if c.ExecutableDirs != nil {
		out.ExecutableDirs = append([]string(nil), c.ExecutableDirs...)
	}
	if c.DebugRequestPhases != nil {
		// A caller must not be able to alias the stored pointer and mutate the
		// live config through it, so each read gets its own copy.
		v := *c.DebugRequestPhases
		out.DebugRequestPhases = &v
	}
	return out
}

// Defaults and resource ranges are shared by configuration and hot updates.
func (c Config) withTuningDefaults() Config {
	c = cloneConfigSlices(c)
	if c.MaxFileBytes == 0 {
		c.MaxFileBytes = 300 * 1024 * 1024
	}
	if c.MaxOutputBytes == 0 {
		c.MaxOutputBytes = 512 * 1024
	}
	if c.CommandTimeoutSec == 0 {
		c.CommandTimeoutSec = 60
	}
	if c.DefaultYieldMS == 0 {
		c.DefaultYieldMS = 10000
	}
	if c.MaxYieldMS == 0 {
		c.MaxYieldMS = 30000
	}
	if c.MaxShellSessions == 0 {
		c.MaxShellSessions = 8
	}
	if c.MaxSearchEntries == 0 {
		c.MaxSearchEntries = 50000
	}
	if c.MaxSearchDepth == 0 {
		c.MaxSearchDepth = 64
	}
	if c.MaxSearchFileBytes == 0 {
		c.MaxSearchFileBytes = 4 * 1024 * 1024
	}
	if c.MaxImageBytes == 0 {
		c.MaxImageBytes = 5 << 20
	}
	if c.MCPDiscoveryTimeoutSec == 0 {
		c.MCPDiscoveryTimeoutSec = 45
	}
	if c.MCPScanWorkers == 0 {
		c.MCPScanWorkers = 8
	}
	if c.SkillIndexEntryBytes == 0 {
		c.SkillIndexEntryBytes = 160
	}
	if c.SkillIndexMaxBytes == 0 {
		c.SkillIndexMaxBytes = 24000
	}
	if c.InitializeMaxBytes == 0 {
		c.InitializeMaxBytes = 64 * 1024
	}
	return c
}

type tuningRange struct {
	name             string
	value, low, high int64
}

func (c Config) tuningRanges() []tuningRange {
	return []tuningRange{
		{"max_file_bytes", c.MaxFileBytes, 1 << 20, maxPermittedFile},
		{"max_output_bytes", int64(c.MaxOutputBytes), 1024, 4 << 20},
		{"command_timeout_seconds", int64(c.CommandTimeoutSec), 1, 3600},
		{"default_yield_ms", int64(c.DefaultYieldMS), 250, 60000},
		{"max_yield_ms", int64(c.MaxYieldMS), 1000, 120000},
		{"max_shell_sessions", int64(c.MaxShellSessions), 1, 32},
		{"max_search_entries", int64(c.MaxSearchEntries), 1, 1000000},
		{"max_search_depth", int64(c.MaxSearchDepth), 1, 256},
		{"max_search_file_bytes", int64(c.MaxSearchFileBytes), 1024, 16 << 20},
		{"max_image_bytes", int64(c.MaxImageBytes), 1024, 32 << 20},
		{"mcp_discovery_timeout_seconds", int64(c.MCPDiscoveryTimeoutSec), 1, 120},
		{"mcp_scan_workers", int64(c.MCPScanWorkers), 1, 32},
		{"skill_index_entry_bytes", int64(c.SkillIndexEntryBytes), 80, 4000},
		{"skill_index_max_bytes", int64(c.SkillIndexMaxBytes), 1024, 1 << 20},
		{"initialize_max_bytes", int64(c.InitializeMaxBytes), 8 << 10, 1 << 20},
	}
}
func (c Config) validateTuning() error {
	for _, t := range c.tuningRanges() {
		if t.value < t.low || t.value > t.high {
			return fmt.Errorf("%s must be between %d and %d", t.name, t.low, t.high)
		}
	}
	if c.DefaultYieldMS > c.MaxYieldMS {
		return fmt.Errorf("default_yield_ms (%d) must not exceed max_yield_ms (%d)", c.DefaultYieldMS, c.MaxYieldMS)
	}
	return nil
}

func newConfigStore(path string) (*ConfigStore, error) {
	c, err := readConfig(path)
	if err != nil {
		return nil, err
	}
	return &ConfigStore{path: path, cfg: c}, nil
}
func (s *ConfigStore) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.withTuningDefaults()
}

// Update is a test convenience wrapper around UpdateWithChange; production
// handlers use UpdateWithChange so they can distinguish a real write from a
// no-op.
func (s *ConfigStore) Update(in SettingsInput) (Config, error) {
	cfg, _, err := s.UpdateWithChange(in)
	return cfg, err
}

// UpdateWithChange applies a hot settings change and reports whether the
// effective configuration actually changed. The persisted file is skipped when
// the new values are value-equivalent to the old ones, so a no-op such as
// {"reset": false} or repeating a current value cannot refresh config.json's
// mtime or produce a false "saved and active" receipt.
func (s *ConfigStore) UpdateWithChange(in SettingsInput) (Config, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.cfg.withTuningDefaults()
	next := previous.withTuningDefaults()
	if in.Reset != nil && *in.Reset {
		// Keep only the structural fields an operator must not lose by asking
		// for defaults: everything that is not hot-tunable survives a reset.
		fresh := (Config{}).withTuningDefaults()
		fresh.Listen, fresh.WorkRoot, fresh.DefaultWorkdir = next.Listen, next.WorkRoot, next.DefaultWorkdir
		fresh.SkillsRoot, fresh.StateDir, fresh.TokenFile = next.SkillsRoot, next.StateDir, next.TokenFile
		fresh.SkillsRoots, fresh.MCPServers = next.SkillsRoots, next.MCPServers
		fresh.PublicURL = next.PublicURL
		fresh.AgentGatewayAdminURL, fresh.AgentGatewayConfigPath = next.AgentGatewayAdminURL, next.AgentGatewayConfigPath
		fresh.AllowedOrigins, fresh.ExecutableDirs = next.AllowedOrigins, next.ExecutableDirs
		fresh.OAuth, fresh.Ignore = next.OAuth, next.Ignore
		next = fresh
	}
	if in.MaxFileBytes != nil {
		next.MaxFileBytes = *in.MaxFileBytes
	}
	if in.MaxOutputBytes != nil {
		next.MaxOutputBytes = *in.MaxOutputBytes
	}
	if in.CommandTimeoutSeconds != nil {
		next.CommandTimeoutSec = *in.CommandTimeoutSeconds
	}
	if in.DefaultYieldMS != nil {
		next.DefaultYieldMS = *in.DefaultYieldMS
	}
	if in.MaxYieldMS != nil {
		next.MaxYieldMS = *in.MaxYieldMS
	}
	if in.AnnotationsMode != nil {
		next.AnnotationsMode = *in.AnnotationsMode
	}
	if in.BootstrapFiles != nil {
		next.BootstrapFiles = append([]string(nil), (*in.BootstrapFiles)...)
	}
	if in.MaxShellSessions != nil {
		next.MaxShellSessions = *in.MaxShellSessions
	}
	if in.MaxSearchEntries != nil {
		next.MaxSearchEntries = *in.MaxSearchEntries
	}
	if in.MaxSearchDepth != nil {
		next.MaxSearchDepth = *in.MaxSearchDepth
	}
	if in.MaxSearchFileBytes != nil {
		next.MaxSearchFileBytes = *in.MaxSearchFileBytes
	}
	if in.MaxImageBytes != nil {
		next.MaxImageBytes = *in.MaxImageBytes
	}
	if in.MCPDiscoveryTimeoutSeconds != nil {
		next.MCPDiscoveryTimeoutSec = *in.MCPDiscoveryTimeoutSeconds
	}
	if in.MCPScanWorkers != nil {
		next.MCPScanWorkers = *in.MCPScanWorkers
	}
	if in.SkillIndexEntryBytes != nil {
		next.SkillIndexEntryBytes = *in.SkillIndexEntryBytes
	}
	if in.SkillIndexMaxBytes != nil {
		next.SkillIndexMaxBytes = *in.SkillIndexMaxBytes
	}
	if in.InitializeMaxBytes != nil {
		next.InitializeMaxBytes = *in.InitializeMaxBytes
	}
	if in.DebugRequestPhases != nil {
		// Copy the value, never alias the caller's pointer, so a later mutation
		// of the caller's bool cannot reach the stored config.
		v := *in.DebugRequestPhases
		next.DebugRequestPhases = &v
	}
	if err := next.normalizeAndValidateDynamicFields(); err != nil {
		return Config{}, false, err
	}
	if err := next.validateTuning(); err != nil {
		return Config{}, false, err
	}

	if configValuesEqual(previous, next) {
		return previous, false, nil
	}
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return Config{}, false, err
	}
	if err = atomicFile(s.path, append(b, '\n'), 0600); err != nil {
		return Config{}, false, err
	}
	s.cfg = next
	return next.withTuningDefaults(), true, nil
}

// configValuesEqual compares effective configurations. A nil debug flag and an
// explicit false have the same behavior, so they must not force a rewrite just
// because their Go representation differs.
func configValuesEqual(a, b Config) bool {
	aDebug, bDebug := a.requestPhaseDebugOn(), b.requestPhaseDebugOn()
	a.DebugRequestPhases, b.DebugRequestPhases = nil, nil
	// withTuningDefaults clones a non-nil empty slice into nil. Empty and nil
	// lists have identical behavior here, so canonicalize before comparing.
	for _, list := range []*[]string{&a.AllowedOrigins, &b.AllowedOrigins, &a.BootstrapFiles, &b.BootstrapFiles, &a.ExecutableDirs, &b.ExecutableDirs} {
		if len(*list) == 0 {
			*list = nil
		}
	}
	return aDebug == bDebug && reflect.DeepEqual(a, b)
}

func atomicFile(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".agent-mcp-go-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(perm); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func readBearerToken(path string) ([]byte, error) {
	b, err := readPrivateTokenFile(path)
	if err != nil {
		return nil, err
	}
	b = []byte(strings.TrimSpace(string(b)))
	if len(b) < 32 {
		return nil, errors.New("bearer token must have at least 32 characters")
	}
	return b, nil
}

func tokenEqual(got string, want []byte) bool {
	if len(got) != len(want) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), want) == 1
}
