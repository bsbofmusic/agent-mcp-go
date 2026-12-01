package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type TextOut struct {
	Output string `json:"output"`
}
type PathInput struct {
	Path string `json:"path,omitempty" jsonschema:"Optional path; absolute, or relative to the configured default working directory. Defaults to the default working directory."`
}
type ReadInput struct {
	Path   string `json:"path"`
	Offset int    `json:"offset,omitempty" jsonschema:"Zero-based starting line."`
	Limit  int    `json:"limit,omitempty" jsonschema:"Optional number of lines; omitted or zero reads until the configured output budget."`
}
type SkillReadInput struct {
	Name     string `json:"name"`
	Resource string `json:"resource,omitempty" jsonschema:"Skill-relative support document; default SKILL.md."`
	Offset   int    `json:"offset,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}
type NoteInput struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Scope string `json:"scope,omitempty" jsonschema:"Optional task identifier for durable continuity across reconnects."`
}
type RecallInput struct {
	Scope  string `json:"scope,omitempty"`
	Key    string `json:"key,omitempty" jsonschema:"Exact note key to return."`
	Prefix string `json:"prefix,omitempty" jsonschema:"Note key prefix to match."`
}
type SettingsInput struct {
	MaxFileBytes                 *int64    `json:"max_file_bytes,omitempty"`
	MaxOutputBytes               *int      `json:"max_output_bytes,omitempty"`
	CommandTimeoutSeconds        *int      `json:"command_timeout_seconds,omitempty"`
	DefaultYieldMS               *int      `json:"default_yield_ms,omitempty"`
	MaxYieldMS                   *int      `json:"max_yield_ms,omitempty"`
	AnnotationsMode              *string   `json:"annotations_mode,omitempty"`
	BootstrapFiles               *[]string `json:"bootstrap_files,omitempty"`
	MaxShellSessions             *int      `json:"max_shell_sessions,omitempty"`
	MaxSearchEntries             *int      `json:"max_search_entries,omitempty"`
	MaxSearchDepth               *int      `json:"max_search_depth,omitempty"`
	MaxSearchFileBytes           *int      `json:"max_search_file_bytes,omitempty"`
	MaxImageBytes                *int      `json:"max_image_bytes,omitempty"`
	MCPDiscoveryTimeoutSeconds   *int      `json:"mcp_discovery_timeout_seconds,omitempty"`
	MCPScanWorkers               *int      `json:"mcp_scan_workers,omitempty"`
	ReviewBaselineTimeoutSeconds *int      `json:"review_baseline_timeout_seconds,omitempty"`
	ReviewBaselineSkipPaths      *[]string `json:"review_baseline_skip_paths,omitempty"`
	SkillIndexEntryBytes         *int      `json:"skill_index_entry_bytes,omitempty"`
	SkillIndexMaxBytes           *int      `json:"skill_index_max_bytes,omitempty"`
	InitializeMaxBytes           *int      `json:"initialize_max_bytes,omitempty"`
	DebugRequestPhases           *bool     `json:"debug_request_phases,omitempty"`
	ReviewBaselineEnabled        *bool     `json:"review_baseline_enabled,omitempty"`
	// Reset restores every tunable field to its built-in default before the
	// other supplied fields are applied, so an operator never needs a shell to
	// undo a bad hot update.
	Reset *bool `json:"reset,omitempty"`
}

func tuningText(c Config) string {
	var b strings.Builder
	defaults := (Config{}).withTuningDefaults().tuningRanges()
	for i, t := range c.tuningRanges() {
		var bound string
		switch t.name {
		case "default_yield_ms":
			bound = ", <=max_yield_ms"
		case "max_yield_ms":
			bound = ", >=default_yield_ms"
		}
		fmt.Fprintf(&b, "%s=%d (default=%d, range=%d..%d%s)\n", t.name, t.value, defaults[i].value, t.low, t.high, bound)
	}
	mode := c.AnnotationsMode
	if mode == "" {
		mode = "default"
	}
	fmt.Fprintf(&b, "annotations_mode=%s (default=default, allowed=default|trusted)\n", mode)
	fmt.Fprintf(&b, "bootstrap_files=%d paths=%v (default=[], work_root-contained absolute paths)\n", len(c.BootstrapFiles), c.BootstrapFiles)
	fmt.Fprintf(&b, "review_baseline_skip_paths=%d paths=%v (default=[], work_root-contained absolute prefixes)\n", len(c.ReviewBaselineSkipPaths), c.ReviewBaselineSkipPaths)
	fmt.Fprintf(&b, "debug_request_phases=%t (default=false)\n", c.requestPhaseDebugOn())
	fmt.Fprintf(&b, "review_baseline_enabled=%t (default=true)\n", c.reviewBaselineOn())
	return strings.TrimSuffix(b.String(), "\n")
}

func execSessionOwner(ctx context.Context, req *mcp.CallToolRequest) string {
	if mode, _ := ctx.Value(mcpHTTPModeKey{}).(string); mode == "stateless" {
		// Official Go SDK creates a fresh transport session for every
		// Stateless HTTP POST. Continuity in that mode relies on the
		// unpredictable, 46-bit numeric capability handle.
		return ""
	}
	if req != nil && req.Session != nil {
		return req.Session.ID()
	}
	return ""
}

func resolveWorkPath(root, requested string) (string, error) {
	if requested == "" {
		requested = root
	}
	var p string
	if filepath.IsAbs(requested) {
		p = filepath.Clean(requested)
	} else {
		p = filepath.Join(root, requested)
	}
	r, err := filepath.Rel(filepath.Clean(root), p)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(os.PathSeparator)) {
		return "", errors.New("path escapes configured work_root")
	}
	return p, nil
}

// resolveConfigPath resolves a caller-supplied path against the configured
// default working directory. Empty paths and relative paths are anchored at
// Config.defaultWorkdir(); absolute paths are honoured as-is. WorkRoot stays
// the security confinement boundary in every case.
func resolveConfigPath(c Config, requested string) (string, error) {
	base := c.defaultWorkdir()
	if strings.TrimSpace(requested) == "" {
		requested = base
	} else if !filepath.IsAbs(requested) {
		requested = filepath.Join(base, requested)
	}
	return resolveWorkPath(c.WorkRoot, requested)
}

// Same 1024-based compact sizes CodexFree used for its directory listing.
func codexSize(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%dB", bytes)
	}
	if bytes < 1024*1024 {
		return fmt.Sprintf("%.1fKB", float64(bytes)/1024)
	}
	return fmt.Sprintf("%.1fMB", float64(bytes)/(1024*1024))
}

// rememberNote stores one bounded task-local note for the caller's scope.
// Writes are serialized per scope only: independent agents keep their own
// scopes parallel, and a canceled caller never blocks another agent.
func (a *App) rememberNote(ctx context.Context, req *mcp.CallToolRequest, in NoteInput) (TextOut, error) {
	if strings.TrimSpace(in.Key) == "" {
		return TextOut{}, errors.New("note key must not be blank")
	}
	var out TextOut
	err := a.withScopeState(ctx, req, in.Scope, true, func(dir string, _ bool) error {
		path := filepath.Join(dir, "notes.json")
		notes := map[string]string{}
		if b, e := os.ReadFile(path); e == nil {
			if e = json.Unmarshal(b, &notes); e != nil {
				return e
			}
		} else if !os.IsNotExist(e) {
			return e
		}
		if notes == nil {
			return errors.New("task notes must be a JSON object")
		}
		if in.Value == "" {
			delete(notes, in.Key)
		} else {
			notes[in.Key] = in.Value
		}
		b, err := json.MarshalIndent(notes, "", "  ")
		if err != nil {
			return err
		}
		if in.Value != "" && len(b) > a.config.Get().MaxOutputBytes {
			return errors.New("task notes exceed max_output_bytes; remove notes or raise the budget")
		}
		if err := atomicFile(path, b, 0600); err != nil {
			return err
		}
		out = TextOut{"task-local note stored"}
		if in.Value == "" {
			out = TextOut{"task-local note deleted"}
		}
		return nil
	})
	return out, err
}

// recallNotes returns the task-local notes of the caller's scope. An optional
// exact key or key prefix narrows the result to matching notes; both empty
// returns the whole note set.
func (a *App) recallNotes(ctx context.Context, req *mcp.CallToolRequest, in RecallInput) (TextOut, error) {
	var out TextOut
	err := a.withScopeState(ctx, req, in.Scope, false, func(dir string, _ bool) error {
		b, err := os.ReadFile(filepath.Join(dir, "notes.json"))
		if os.IsNotExist(err) {
			out = TextOut{"{}"}
			return nil
		}
		if err != nil {
			return err
		}
		if in.Key == "" && in.Prefix == "" {
			out = TextOut{string(b)}
			return nil
		}
		notes := map[string]string{}
		if err := json.Unmarshal(b, &notes); err != nil {
			return err
		}
		matched := map[string]string{}
		for key, value := range notes {
			if in.Key != "" {
				// An explicit key wins over a prefix when both are supplied.
				if key == in.Key {
					matched[key] = value
				}
				continue
			}
			if strings.HasPrefix(key, in.Prefix) {
				matched[key] = value
			}
		}
		encoded, err := json.MarshalIndent(matched, "", "  ")
		if err != nil {
			return err
		}
		out = TextOut{string(encoded)}
		return nil
	})
	return out, err
}
