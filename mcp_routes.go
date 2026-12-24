package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type SearchMCPInput struct {
	Query  string `json:"query,omitempty" jsonschema:"Optional literal name/description filter when source is selected; required for unscoped fallback."`
	Source string `json:"source,omitempty" jsonschema:"Module identifier that scopes this call to one live MCP module; when set, the query is optional."`
	Limit  int    `json:"limit,omitempty"`
}

type UpstreamSource struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Description string `json:"description,omitempty"`

	configured     bool
	bearerTokenEnv string
}

type SourcesOut struct {
	Sources []UpstreamSource `json:"sources"`
	Total   int              `json:"total"`
}

type SearchMatch struct {
	SourceId    string  `json:"sourceId"`
	ToolId      string  `json:"toolId"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Params      string  `json:"params,omitempty"`
	Score       float64 `json:"score"`
}

type CatalogSourceFailure struct {
	Source     string `json:"source"`
	Stage      string `json:"stage"`
	Kind       string `json:"kind"`
	DurationMS int64  `json:"durationMs"`
}

type SearchMCPOut struct {
	Matches            []SearchMatch          `json:"matches"`
	Query              string                 `json:"query"`
	Source             string                 `json:"source,omitempty"`
	Total              int                    `json:"total"`
	Hint               string                 `json:"hint,omitempty"`
	Incomplete         bool                   `json:"incomplete,omitempty"`
	UnavailableSources []string               `json:"unavailableSources,omitempty"`
	SourceFailures     []CatalogSourceFailure `json:"sourceFailures,omitempty"`
	Stale              bool                   `json:"stale,omitempty"`
}

type GetMCPOut struct {
	Source UpstreamSource `json:"source"`
	Tool   map[string]any `json:"tool"`
}

// routeDiscoveryClient serves both AgentGateway Admin API discovery and the
// direct Streamable HTTP route calls: no ambient proxy, no redirect following,
// and no ambient credentials.
var routeDiscoveryClient = &http.Client{
	Transport: func() *http.Transport {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		return transport
	}(),
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

const (
	// maxAdminDumpBytes bounds the config dump: a larger body is rejected
	// instead of streamed into memory.
	maxAdminDumpBytes        = 4 << 20
	gatewayRoutePrefix       = "/mcp/"
	maxRouteDescriptionRunes = 200
	agwDescMarker            = "agw-desc:"
)

// adminDump mirrors the AgentGateway Admin API config dump.
type adminDump struct {
	Binds []adminBind `json:"binds"`
}

type adminMatch struct {
	Path struct {
		Exact string `json:"exact"`
	} `json:"path"`
}

type adminRoute struct {
	Name    string       `json:"name"`
	Matches []adminMatch `json:"matches"`
}

type adminListener struct {
	Routes map[string]adminRoute `json:"routes"`
}

type adminBind struct {
	Address   string                   `json:"address"`
	Listeners map[string]adminListener `json:"listeners"`
}

// unwrapURLError strips the *url.Error wrapper so a loopback endpoint URL never
// leaks into a user-facing message; the wrapped cause still satisfies
// errors.Is(context.DeadlineExceeded/Canceled).
func unwrapURLError(err error) error {
	var ue *url.Error
	for errors.As(err, &ue) && ue.Err != nil {
		err = ue.Err
	}
	return err
}

// listSources returns configured endpoints without probing them, or the
// dedicated /mcp/<slug> routes from the live AgentGateway Admin API dump.
func (a *App) listSources(ctx context.Context) ([]UpstreamSource, error) {
	logRequestPhase(ctx, "route_discovery")
	cfg := a.config.Get()
	if len(cfg.MCPServers) > 0 {
		sources := make([]UpstreamSource, 0, len(cfg.MCPServers))
		for _, server := range cfg.MCPServers {
			sources = append(sources, UpstreamSource{
				ID: server.Name, Name: server.Name, URL: server.URL,
				configured: true, bearerTokenEnv: server.BearerTokenEnv,
			})
		}
		sort.Slice(sources, func(i, j int) bool { return sources[i].ID < sources[j].ID })
		return sources, nil
	}
	endpoint := strings.TrimSpace(cfg.AgentGatewayAdminURL)
	if endpoint == "" {
		return nil, errors.New("MCP sources not configured; set mcp_servers or agentgateway_admin_url")
	}
	reqCtx, cancel := upstreamContext(ctx, time.Duration(cfg.MCPDiscoveryTimeoutSec)*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := routeDiscoveryClient.Do(req)
	if err != nil {
		// Unwrap *url.Error first: its Error() text embeds the loopback Admin
		// URL, which must not leak into a user-facing discovery failure. The
		// wrapped cause keeps errors.Is(context.DeadlineExceeded/Canceled) true,
		// and a request whose own context ended is reported as that canonical
		// context error directly.
		err = unwrapURLError(err)
		if reqCtx.Err() != nil {
			err = reqCtx.Err()
		}
		return nil, fmt.Errorf("read AgentGateway runtime config: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Status only: an Admin API error body can echo credentials.
		return nil, fmt.Errorf("AgentGateway runtime config returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAdminDumpBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read AgentGateway runtime config: %w", err)
	}
	if len(body) > maxAdminDumpBytes {
		return nil, errors.New("AgentGateway runtime config exceeds the 4 MiB discovery limit")
	}
	var dump adminDump
	if err := json.Unmarshal(body, &dump); err != nil {
		return nil, fmt.Errorf("decode AgentGateway runtime config: %w", err)
	}
	return sourcesFromAdminDump(dump), nil
}

func (a *App) describeSources(sources []UpstreamSource) {
	if len(sources) == 0 || sources[0].configured {
		return
	}
	descriptions := loadAgwRouteDescriptions(a.config.Get().AgentGatewayConfigPath)
	for i := range sources {
		sources[i].setDescription(descriptions)
	}
}

// setDescription enriches discovery results that expose the route to callers.
func (source *UpstreamSource) setDescription(descriptions map[string]string) {
	for _, key := range []string{source.Name, strings.TrimPrefix(source.Name, "/"), source.ID} {
		if description := descriptions[key]; description != "" {
			source.Description = description
			return
		}
	}
}

// sourcesFromAdminDump extracts the dedicated /mcp/<slug> routes a config dump
// publishes. A wildcard bind is normalized to loopback because "[::]:19090" is
// not a dialable target.
func sourcesFromAdminDump(dump adminDump) []UpstreamSource {
	found := make(map[string]UpstreamSource)
	// The first bind advertising a path wins, regardless of dump order.
	binds := slices.Clone(dump.Binds)
	slices.SortStableFunc(binds, func(a, b adminBind) int { return strings.Compare(a.Address, b.Address) })
	for _, bind := range binds {
		host, port, err := net.SplitHostPort(bind.Address)
		if err != nil || port == "" {
			continue
		}
		host = normalizeRouteHost(host)
		// Iterate listeners and routes in sorted key order so a duplicate
		// path resolves to the same route on every run, independent of Go's
		// randomized map iteration.
		for _, listenerKey := range slices.Sorted(maps.Keys(bind.Listeners)) {
			listener := bind.Listeners[listenerKey]
			for _, routeKey := range slices.Sorted(maps.Keys(listener.Routes)) {
				route := listener.Routes[routeKey]
				for _, match := range route.Matches {
					path := strings.TrimSpace(match.Path.Exact)
					if !strings.HasPrefix(path, gatewayRoutePrefix) {
						continue
					}
					slug := strings.TrimPrefix(path, gatewayRoutePrefix)
					if slug == "" || strings.Contains(slug, "/") {
						continue
					}
					if _, exists := found[path]; exists {
						continue
					}
					name := strings.TrimSpace(route.Name)
					if name == "" {
						name = slug
					}
					found[path] = UpstreamSource{
						ID:   slug,
						Name: name,
						URL:  "http://" + net.JoinHostPort(host, port) + path,
					}
				}
			}
		}
	}
	sources := make([]UpstreamSource, 0, len(found))
	for _, source := range found {
		sources = append(sources, source)
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].ID < sources[j].ID })
	return sources
}

// normalizeRouteHost maps a wildcard or empty bind address to loopback.
func normalizeRouteHost(host string) string {
	switch strings.TrimSpace(host) {
	case "", "0.0.0.0", "::", "*":
		return "127.0.0.1"
	}
	return strings.TrimSpace(host)
}

// loadAgwRouteDescriptions reads only the configured AgentGateway YAML and
// extracts `# agw-desc:` route descriptions. It fails open (nil) on any error.
// Disposable: delete once upstream agentgateway#4724 lands.
func loadAgwRouteDescriptions(path string) map[string]string {
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDONLY|nonblockReadFlag, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil || len(data) > 1<<20 {
		return nil
	}
	return parseAgwRouteDescriptions(string(data))
}

// parseAgwRouteDescriptions scans the top-level routes: section. A route takes a
// `# agw-desc:` comment from the line before its `- name:` entry or inline on
// it; blank or non-name lines clear a pending comment, quotes around the route
// are trimmed, and the description is capped at 200 runes.
func parseAgwRouteDescriptions(text string) map[string]string {
	descriptions := make(map[string]string)
	inRoutes, pending := false, ""
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			pending = ""
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			if inRoutes {
				if desc := agwDescFromComment(trimmed); desc != "" {
					pending = desc
				}
			}
			continue
		}
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "	") && !strings.HasPrefix(trimmed, "-") {
			key, _, _ := strings.Cut(trimmed, ":")
			inRoutes, pending = strings.TrimSpace(key) == "routes", ""
			continue
		}
		if !inRoutes {
			continue
		}
		name, inline := parseAgwRouteEntry(trimmed)
		description := inline
		if description == "" {
			description = pending
		}
		pending = ""
		if name != "" && description != "" {
			descriptions[name] = description
		}
	}
	return descriptions
}

// parseAgwRouteEntry parses a `- name: <route>` entry, returning the route name
// (quotes trimmed) and an inline `# agw-desc:` description when present.
func parseAgwRouteEntry(trimmed string) (name, inlineDescription string) {
	rest, ok := strings.CutPrefix(trimmed, "-")
	if !ok {
		return "", ""
	}
	rest = strings.TrimSpace(rest)
	if !strings.HasPrefix(rest, "name:") {
		return "", ""
	}
	value := strings.TrimSpace(rest[len("name:"):])
	// A comment can follow the value on spaces or a tab; take the earliest
	// one so a tab-separated inline `# agw-desc:` parses the same way.
	idx := strings.Index(value, " #")
	if tab := strings.Index(value, "\t#"); tab >= 0 && (idx < 0 || tab < idx) {
		idx = tab
	}
	if idx >= 0 {
		inlineDescription = agwDescFromComment(value[idx+1:])
		value = strings.TrimSpace(value[:idx])
	}
	return strings.Trim(value, "\"'"), inlineDescription
}

// agwDescFromComment extracts the text after `# agw-desc:`, capped at 200 runes.
func agwDescFromComment(comment string) string {
	idx := strings.Index(comment, agwDescMarker)
	if idx < 0 {
		return ""
	}
	text := strings.TrimSpace(comment[idx+len(agwDescMarker):])
	if runes := []rune(text); len(runes) > maxRouteDescriptionRunes {
		text = strings.TrimSpace(string(runes[:maxRouteDescriptionRunes]))
	}
	return text
}

func selectSource(sources []UpstreamSource, id string) (UpstreamSource, error) {
	for _, source := range sources {
		if source.ID == id || source.Name == id {
			return source, nil
		}
	}
	return UpstreamSource{}, errors.New("unknown MCP route source; call mcp(action=sources) to list the live modules")
}

func moduleErrorKind(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	default:
		return "upstream_error"
	}
}

type moduleDirectoryError struct{ err error }

func (e *moduleDirectoryError) Error() string {
	message := "module directory failed (" + moduleErrorKind(e.err) + ")"
	var safe configuredMCPError
	if errors.As(e.err, &safe) {
		message += ": " + safe.Error()
	}
	return message
}
func (e *moduleDirectoryError) Unwrap() error { return e.err }

// maxRouteToolPages bounds tools/list pagination so a misbehaving upstream
// cannot keep the discovery loop alive forever.
const maxRouteToolPages = 50

// Only errors assembled locally may leave a configured transport. SDK errors
// can include response bodies, headers, or protocol data supplied by a peer.
type configuredMCPError string

func (e configuredMCPError) Error() string { return string(e) }

func safeConfiguredMCPError(err error) error {
	var safe configuredMCPError
	if errors.As(err, &safe) {
		return safe
	}
	return configuredMCPError("configured MCP source request failed (" + moduleErrorKind(err) + ")")
}

var mcpBearerTokenPattern = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)

type configuredMCPTransport struct {
	base          http.RoundTripper
	token         string
	refusedStatus atomic.Int32
}

func (t *configuredMCPTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	statusError := func(status int) error {
		return configuredMCPError(fmt.Sprintf("MCP upstream returned HTTP %d", status))
	}
	// The SDK still needs to close an existing session on the same endpoint.
	closingSession := req.Method == http.MethodDelete && req.Header.Get("Mcp-Session-Id") != ""
	if status := t.refusedStatus.Load(); status != 0 && !closingSession {
		return nil, statusError(int(status))
	}
	if t.token != "" {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+t.token)
	}
	response, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	status := response.StatusCode
	if status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusProxyAuthRequired ||
		(status >= 300 && status < 400) {
		// A legacy handshake fallback must not send a second request after
		// an auth failure or redirect. Close without exposing the peer's error
		// body, challenge, or Location to the SDK's error handling.
		t.refusedStatus.CompareAndSwap(0, int32(status))
		_ = response.Body.Close()
		return nil, statusError(status)
	}
	return response, nil
}

// connectUpstreamRoute opens one direct Streamable HTTP client session to a
// route endpoint, shared by visitRouteToolPages and mcpCallTool. It logs the
// "upstream_connect" phase and returns a cleanup func that logs
// "upstream_close" and closes the session, so the blocked-stage diagnostics
// sequence stays identical.
func (a *App) connectUpstreamRoute(parent, callCtx context.Context, source UpstreamSource) (*mcp.ClientSession, func(), error) {
	httpClient := routeDiscoveryClient
	if source.configured {
		var token string
		if source.bearerTokenEnv != "" {
			token = os.Getenv(source.bearerTokenEnv)
			if token == "" {
				return nil, nil, configuredMCPError("MCP source bearer token environment variable is unset or empty")
			}
			if !mcpBearerTokenPattern.MatchString(token) {
				return nil, nil, configuredMCPError("MCP source bearer token environment variable contains an invalid bearer token")
			}
		}
		client := *routeDiscoveryClient
		client.Transport = &configuredMCPTransport{base: client.Transport, token: token}
		httpClient = &client
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "agent-mcp-go-route-client", Version: version}, nil)
	logRequestPhase(parent, "upstream_connect")
	conn, err := client.Connect(callCtx, &mcp.StreamableClientTransport{Endpoint: source.URL, HTTPClient: httpClient, DisableStandaloneSSE: true}, nil)
	if err != nil {
		if callCtx.Err() != nil {
			err = callCtx.Err()
		} else if source.configured {
			err = safeConfiguredMCPError(err)
		} else {
			err = unwrapURLError(err)
		}
		return nil, nil, err
	}
	cleanup := func() {
		logRequestPhase(parent, "upstream_close")
		_ = conn.Close()
	}
	return conn, cleanup, nil
}

// visitRouteToolPages reports why pagination stopped early. Listings can use
// partial results, but an exact schema miss needs the reason for truncation.
func (a *App) visitRouteToolPages(parent context.Context, source UpstreamSource, visit func([]*mcp.Tool) bool) (truncated string, err error) {
	cfg := a.config.Get()
	// An upstream negotiation must not inherit inbound MCP protocol values.
	ctx, cancel := upstreamContext(parent, time.Duration(cfg.MCPDiscoveryTimeoutSec)*time.Second)
	defer cancel()
	conn, cleanup, err := a.connectUpstreamRoute(parent, ctx, source)
	if err != nil {
		return "", &moduleDirectoryError{err}
	}
	defer cleanup()
	logRequestPhase(parent, "upstream_list")
	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < maxRouteToolPages; page++ {
		result, err := conn.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			if ctx.Err() != nil {
				err = ctx.Err()
			} else if source.configured {
				err = safeConfiguredMCPError(err)
			} else {
				err = unwrapURLError(err)
			}
			return "", &moduleDirectoryError{err}
		}
		if !visit(result.Tools) || result.NextCursor == "" {
			return "", nil
		}
		next := result.NextCursor
		if seen[next] {
			return "tools/list returned a repeated nextCursor", nil
		}
		seen[next] = true
		cursor = next
	}
	return fmt.Sprintf("tools/list still has a nextCursor after %d pages", maxRouteToolPages), nil
}

type routeToolList struct {
	tools      []*mcp.Tool
	incomplete bool
}

func (a *App) fetchRouteTools(parent context.Context, source UpstreamSource) (routeToolList, error) {
	var list routeToolList
	reason, err := a.visitRouteToolPages(parent, source, func(page []*mcp.Tool) bool {
		list.tools = append(list.tools, page...)
		return true
	})
	list.incomplete = reason != ""
	return list, err
}

// The fallback inventory belongs only to this request; selected modules skip it.
func scanModuleTools(parent context.Context, cfg Config, sources []UpstreamSource, list func(context.Context, UpstreamSource) (routeToolList, error)) (SearchMCPOut, error) {
	if err := parent.Err(); err != nil {
		return SearchMCPOut{}, err
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(cfg.MCPDiscoveryTimeoutSec)*time.Second)
	defer cancel()
	type result struct {
		source string
		routeToolList
		err     error
		elapsed time.Duration
	}
	jobs := make(chan UpstreamSource)
	results := make(chan result, len(sources))
	workers := min(cfg.MCPScanWorkers, len(sources))
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for source := range jobs {
				start := time.Now()
				tools, err := list(ctx, source)
				if ctx.Err() != nil {
					err = ctx.Err()
				}
				results <- result{source.ID, tools, err, time.Since(start)}
			}
		}()
	}
	go func() {
		defer close(results)
		defer wg.Wait()
		defer close(jobs)
		for _, source := range sources {
			if ctx.Err() != nil {
				return
			}
			select {
			case jobs <- source:
			case <-ctx.Done():
				return
			}
		}
	}()
	out := SearchMCPOut{Matches: []SearchMatch{}}
	seen := map[string]bool{}
	started := time.Now()
	for found := range results {
		seen[found.source] = true
		if found.err != nil {
			out.UnavailableSources = append(out.UnavailableSources, found.source)
			out.SourceFailures = append(out.SourceFailures, CatalogSourceFailure{found.source, "tools_list", moduleErrorKind(found.err), found.elapsed.Milliseconds()})
			continue
		}
		out.Incomplete = out.Incomplete || found.incomplete
		out.Matches = append(out.Matches, moduleSummaries(found.source, found.tools)...)
	}
	for _, source := range sources {
		if !seen[source.ID] {
			out.UnavailableSources = append(out.UnavailableSources, source.ID)
			out.SourceFailures = append(out.SourceFailures, CatalogSourceFailure{source.ID, "scan_queue", moduleErrorKind(ctx.Err()), time.Since(started).Milliseconds()})
		}
	}
	sort.Strings(out.UnavailableSources)
	sort.Slice(out.SourceFailures, func(i, j int) bool { return out.SourceFailures[i].Source < out.SourceFailures[j].Source })
	out.Incomplete = out.Incomplete || len(out.UnavailableSources) > 0
	return out, nil
}

func moduleSummaries(source string, tools []*mcp.Tool) []SearchMatch {
	matches := []SearchMatch{}
	seen := map[string]bool{}
	for _, tool := range tools {
		if tool == nil || tool.Name == "" || seen[tool.Name] {
			continue
		}
		seen[tool.Name] = true
		matches = append(matches, SearchMatch{SourceId: source, ToolId: tool.Name, Name: tool.Name, Description: tool.Description, Params: parameterSignature(tool.InputSchema), Score: 1})
	}
	return matches
}

// Parameter signature rendering: compact, deterministic, and bounded so a huge
// schema never bloats a directory summary.
const (
	maxSignatureParams = 12
	maxSignatureChars  = 320
)

// parameterSignature renders a tool's inputSchema as e.g.
// "query: string*, limit?: int, domains?: string[]". Required parameters come
// first, then optional ones, each group sorted by name.
func parameterSignature(schema any) string {
	root, ok := schema.(map[string]any)
	if !ok {
		return ""
	}
	properties, ok := root["properties"].(map[string]any)
	if !ok || len(properties) == 0 {
		return ""
	}
	required := map[string]bool{}
	if list, ok := root["required"].([]any); ok {
		for _, name := range list {
			if s, ok := name.(string); ok {
				required[s] = true
			}
		}
	}
	names := make([]string, 0, len(properties))
	for name := range properties {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if required[names[i]] != required[names[j]] {
			return required[names[i]]
		}
		return names[i] < names[j]
	})
	parts := make([]string, 0, len(names))
	for _, name := range names {
		kind := schemaType(properties[name])
		if required[name] {
			parts = append(parts, name+": "+kind+"*")
			continue
		}
		parts = append(parts, name+"?: "+kind)
	}
	if len(parts) > maxSignatureParams {
		parts = parts[:maxSignatureParams]
	}
	render := func() string {
		text := strings.Join(parts, ", ")
		if hidden := len(names) - len(parts); hidden > 0 {
			text += fmt.Sprintf(", ... (+%d more; use action=schema)", hidden)
		}
		return text
	}
	// The cap counts the whole rendered string, truncation notice included.
	for len(parts) > 1 && len(render()) > maxSignatureChars {
		parts = parts[:len(parts)-1]
	}
	text := render()
	if len(text) > maxSignatureChars {
		return ""
	}
	return text
}

// schemaType reduces one JSON Schema property to a short, stable type label.
func schemaType(property any) string {
	schema, ok := property.(map[string]any)
	if !ok {
		return "any"
	}
	hasType := false
	kinds := make([]string, 0, 4)
	switch value := schema["type"].(type) {
	case string:
		hasType = true
		kinds = append(kinds, value)
	case []any:
		// A nullable union such as ["null","string"] keeps its meaningful half;
		// a real union such as ["string","integer"] keeps every concrete member.
		hasType = true
		for _, item := range value {
			if s, ok := item.(string); ok {
				kinds = append(kinds, s)
			}
		}
	}
	// Drop null and duplicates while keeping the declaration order.
	seen := make(map[string]bool, len(kinds))
	concrete := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		if kind == "null" || seen[kind] {
			continue
		}
		seen[kind] = true
		concrete = append(concrete, kind)
	}
	if len(concrete) == 1 {
		return singleSchemaType(schema, concrete[0])
	}
	if len(concrete) >= 2 && len(concrete) <= 3 {
		names := make([]string, 0, len(concrete))
		for _, kind := range concrete {
			name, ok := compactTypeName(kind)
			if !ok {
				return "any"
			}
			names = append(names, name)
		}
		return strings.Join(names, "|")
	}
	// No concrete type: a small closed string set is still a usable contract.
	if !hasType {
		if rendered, ok := smallStringEnumType(schema); ok {
			return rendered
		}
	}
	return "any"
}

// singleSchemaType renders one declared type. It delegates the scalar label to
// compactTypeName, keeps the element suffix on an array, and keeps the closed
// set on a string, so there is no duplicated per-type switch here.
func singleSchemaType(schema map[string]any, kind string) string {
	if kind == "string" {
		if rendered, ok := smallStringEnumType(schema); ok {
			return rendered
		}
		return "string"
	}
	if kind == "array" {
		if items, ok := schema["items"].(map[string]any); ok {
			if element := schemaType(items); element != "" && element != "any" {
				return element + "[]"
			}
		}
		return "array"
	}
	if name, ok := compactTypeName(kind); ok {
		return name
	}
	return "any"
}

// compactTypeName is the union-member spelling: short, and never carries the
// array element suffix, which would be ambiguous inside "a|b".
func compactTypeName(kind string) (string, bool) {
	switch kind {
	case "string":
		return "string", true
	case "integer":
		return "int", true
	case "number":
		return "num", true
	case "boolean":
		return "bool", true
	case "object":
		return "object", true
	case "array":
		return "array", true
	}
	return "", false
}

// smallStringEnumType renders a compact closed string set, e.g.
// "string(fast|safe)", in one scan over the enum. The bool is false when the
// enum is absent or not worth rendering.
func smallStringEnumType(schema map[string]any) (string, bool) {
	values, ok := schema["enum"].([]any)
	if !ok || len(values) == 0 || len(values) > 4 {
		return "", false
	}
	names := make([]string, 0, len(values))
	for _, value := range values {
		s, ok := value.(string)
		if !ok || s == "" || len(s) > 16 {
			return "", false
		}
		names = append(names, s)
	}
	return "string(" + strings.Join(names, "|") + ")", true
}

// resolveRouteSource lists the live routes and selects the one matching sourceID
// under the request context. It is shared by searchRouteTools, mcpToolSchema and
// mcpCallTool so the discovery-plus-select plumbing lives in one place.
func (a *App) resolveRouteSource(ctx context.Context, sourceID string) (UpstreamSource, error) {
	sources, err := a.listSources(ctx)
	if err != nil {
		return UpstreamSource{}, err
	}
	return selectSource(sources, sourceID)
}

func (a *App) searchRouteTools(ctx context.Context, in SearchMCPInput) (SearchMCPOut, error) {
	cfg := a.config.Get()
	query := strings.ToLower(strings.TrimSpace(in.Query))
	if in.Source == "" && query == "" {
		return SearchMCPOut{}, errors.New("query is required without source; select a module with mcp(action=sources)")
	}
	if in.Limit < 0 {
		return SearchMCPOut{}, errors.New("limit must be nonnegative")
	}
	out := SearchMCPOut{Matches: []SearchMatch{}}
	if in.Source != "" {
		source, err := a.resolveRouteSource(ctx, in.Source)
		if err != nil {
			return SearchMCPOut{}, err
		}
		list, err := a.fetchRouteTools(ctx, source)
		if err != nil {
			return SearchMCPOut{}, err
		}
		out.Matches = moduleSummaries(source.ID, list.tools)
		out.Incomplete = list.incomplete
	} else {
		sources, err := a.listSources(ctx)
		if err != nil {
			return SearchMCPOut{}, err
		}
		logRequestPhase(ctx, "module_scan")
		out, err = scanModuleTools(withoutRequestTrace(ctx), cfg, sources, a.fetchRouteTools)
		if err != nil {
			return SearchMCPOut{}, err
		}
	}
	matches := []SearchMatch{}
	for _, match := range out.Matches {
		if query == "" || strings.Contains(strings.ToLower(match.Name+" "+match.Description), query) {
			matches = append(matches, match)
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].SourceId == matches[j].SourceId {
			return matches[i].ToolId < matches[j].ToolId
		}
		return matches[i].SourceId < matches[j].SourceId
	})
	out.Total = len(matches)
	if in.Limit > 0 && len(matches) > in.Limit {
		matches = matches[:in.Limit]
	}
	out.Matches, out.Query, out.Source = matches, in.Query, in.Source
	out.Hint = "Call directly if params suffice, or use mcp(action=schema) for the full inputSchema."
	return out, nil
}

// decodedTool keeps every upstream field (inputSchema, annotations, _meta,
// outputSchema, title, ...) instead of projecting a lossy subset.
func decodedTool(raw json.RawMessage) (map[string]any, error) {
	var tool map[string]any
	if err := json.Unmarshal(raw, &tool); err != nil {
		return nil, err
	}
	if tool == nil {
		return nil, errors.New("upstream schema is not a JSON object")
	}
	return tool, nil
}

// An upstream call negotiates its own version, without inbound MCP values.
func upstreamContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(timeout)
	if earlier, ok := parent.Deadline(); ok && earlier.Before(deadline) {
		deadline = earlier
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	stop := context.AfterFunc(parent, cancel)
	return ctx, func() { stop(); cancel() }
}

// mcpToolSchema returns one upstream tool's exact current schema, read directly
// from that route instead of from a cached directory or a helper subprocess.
func (a *App) mcpToolSchema(ctx context.Context, sourceID, tool string) (*mcp.CallToolResult, GetMCPOut, error) {
	if tool == "" {
		return nil, GetMCPOut{}, errors.New("tool is required")
	}
	source, err := a.resolveRouteSource(ctx, sourceID)
	if err != nil {
		return nil, GetMCPOut{}, err
	}
	var found *mcp.Tool
	reason, err := a.visitRouteToolPages(ctx, source, func(page []*mcp.Tool) bool {
		for _, candidate := range page {
			if candidate != nil && candidate.Name == tool {
				found = candidate
				return false
			}
		}
		return true
	})
	if err != nil {
		return nil, GetMCPOut{}, err
	}
	if reason != "" {
		return nil, GetMCPOut{}, &moduleDirectoryError{configuredMCPError(reason)}
	}
	if found == nil {
		return nil, GetMCPOut{}, errors.New("tool schema not found in selected source")
	}
	if found.InputSchema == nil {
		return nil, GetMCPOut{}, errors.New("tool found in selected source but missing inputSchema")
	}
	raw, err := json.Marshal(found)
	if err != nil {
		return nil, GetMCPOut{}, err
	}
	exact, err := decodedTool(raw)
	if err != nil {
		return nil, GetMCPOut{}, err
	}
	if !source.configured {
		source.setDescription(loadAgwRouteDescriptions(a.config.Get().AgentGatewayConfigPath))
	}
	return nil, GetMCPOut{Source: source, Tool: exact}, nil
}

// mcpCallTool invokes one upstream tool directly with the official Go SDK, so
// native MCP content blocks (images, resources) and structured results survive
// the hop instead of being flattened to text.
func (a *App) mcpCallTool(ctx context.Context, sourceID, tool string, args map[string]any) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(tool) == "" {
		return nil, nil, errors.New("tool is required")
	}
	src, err := a.resolveRouteSource(ctx, sourceID)
	if err != nil {
		return nil, nil, err
	}
	cfg := a.config.Get()
	// Inbound values would reuse the outer protocol header during a fallback.
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	callCtx, cancel := upstreamContext(ctx, time.Duration(cfg.CommandTimeoutSec)*time.Second)
	defer cancel()
	conn, cleanup, err := a.connectUpstreamRoute(ctx, callCtx, src)
	if err != nil {
		// A loopback endpoint URL inside the *url.Error must never leak.
		err = unwrapURLError(err)
		if callCtx.Err() != nil {
			err = callCtx.Err()
		}
		return nil, nil, err
	}
	defer cleanup()
	logRequestPhase(ctx, "upstream_call")
	v, err := conn.CallTool(callCtx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		if callCtx.Err() != nil {
			err = callCtx.Err()
		} else if src.configured {
			err = safeConfiguredMCPError(err)
		} else {
			err = unwrapURLError(err)
		}
	}
	return v, nil, err
}
