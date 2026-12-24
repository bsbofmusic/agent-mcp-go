package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func (s *ConfigStore) Update(in SettingsInput) (Config, error) {
	cfg, _, err := s.UpdateWithChange(in)
	return cfg, err
}

// writeAgentGatewayConfig marshals cfg into a temp config.json so readConfig
// exercises the real load path, including JSON key handling.
func writeAgentGatewayConfig(t *testing.T, cfg Config) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// validAgentGatewayConfig returns the minimal structural config readConfig
// requires, so each case only varies the AgentGateway coordinates under test.
func validAgentGatewayConfig(t *testing.T) Config {
	t.Helper()
	dir := t.TempDir()
	cfg := (Config{}).withTuningDefaults()
	cfg.Listen = "127.0.0.1:3100"
	cfg.WorkRoot = dir
	cfg.StateDir = filepath.Join(dir, "state")
	cfg.TokenFile = filepath.Join(dir, "token")
	return cfg
}

// TestConfigAgentGatewayValidationAndReset covers the two optional AgentGateway
// coordinates end to end: valid values load, every malformed value is refused at
// readConfig, the retired shared_mcp_bin key is ignored, and a settings reset
// keeps both coordinates so an operator cannot lose the deployment wiring by
// asking for defaults.
func TestConfigAgentGatewayValidationAndReset(t *testing.T) {
	t.Run("valid http and https admin url with absolute config path", func(t *testing.T) {
		for _, adminURL := range []string{"http://127.0.0.1:19090/config", "https://gateway.example.com/admin"} {
			cfg := validAgentGatewayConfig(t)
			cfg.AgentGatewayAdminURL = adminURL
			cfg.AgentGatewayConfigPath = filepath.Join(t.TempDir(), "gateway.yaml")
			got, err := readConfig(writeAgentGatewayConfig(t, cfg))
			if err != nil {
				t.Fatalf("readConfig(%q): %v", adminURL, err)
			}
			if got.AgentGatewayAdminURL != adminURL || got.AgentGatewayConfigPath != cfg.AgentGatewayConfigPath {
				t.Errorf("AgentGateway coordinates not preserved: %q %q", got.AgentGatewayAdminURL, got.AgentGatewayConfigPath)
			}
		}
	})

	t.Run("invalid admin url rejected", func(t *testing.T) {
		for _, tc := range []struct{ name, value string }{
			{"ftp scheme", "ftp://gateway.example.com/admin"},
			{"userinfo", "http://user:pass@gateway.example.com/admin"},
			{"query", "http://gateway.example.com/admin?x=1"},
			{"fragment", "http://gateway.example.com/admin#frag"},
			{"empty host", "http:///admin"},
			{"NUL", "http://gateway.example.com/ad\x00min"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := validAgentGatewayConfig(t)
				cfg.AgentGatewayAdminURL = tc.value
				if _, err := readConfig(writeAgentGatewayConfig(t, cfg)); err == nil {
					t.Fatalf("invalid agentgateway_admin_url %q accepted", tc.value)
				}
			})
		}
	})

	t.Run("invalid config path rejected", func(t *testing.T) {
		for _, tc := range []struct{ name, value string }{
			{"relative", "gateway.yaml"},
			{"NUL", "/tmp/gateway\x00.yaml"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := validAgentGatewayConfig(t)
				cfg.AgentGatewayConfigPath = tc.value
				if _, err := readConfig(writeAgentGatewayConfig(t, cfg)); err == nil {
					t.Fatalf("invalid agentgateway_config_path %q accepted", tc.value)
				}
			})
		}
	})

	t.Run("legacy shared_mcp_bin key ignored", func(t *testing.T) {
		cfg := validAgentGatewayConfig(t)
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		// Splice the retired key in beside the structural fields; readConfig must
		// decode the rest and simply drop the unknown property.
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatal(err)
		}
		obj["shared_mcp_bin"] = "/opt/agent-mcp-go/bin/shared-mcp"
		path := filepath.Join(t.TempDir(), "config.json")
		b, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := readConfig(path)
		if err != nil {
			t.Fatalf("readConfig rejected a legacy shared_mcp_bin key: %v", err)
		}
		if got.Listen != cfg.Listen || got.WorkRoot != cfg.WorkRoot {
			t.Errorf("legacy key disturbed structural fields: %q %q", got.Listen, got.WorkRoot)
		}
	})

	t.Run("reset preserves AgentGateway coordinates", func(t *testing.T) {
		dir := t.TempDir()
		adminURL := "https://gateway.example.com/admin"
		configPath := filepath.Join(dir, "gateway.yaml")
		store := &ConfigStore{
			path: filepath.Join(dir, "config.json"),
			cfg: Config{
				Listen:                 "127.0.0.1:3100",
				WorkRoot:               dir,
				StateDir:               filepath.Join(dir, "state"),
				TokenFile:              filepath.Join(dir, "token"),
				AgentGatewayAdminURL:   adminURL,
				AgentGatewayConfigPath: configPath,
			},
		}
		reset := true
		got, err := store.Update(SettingsInput{Reset: &reset})
		if err != nil {
			t.Fatalf("reset: %v", err)
		}
		if got.AgentGatewayAdminURL != adminURL || got.AgentGatewayConfigPath != configPath {
			t.Fatalf("reset dropped AgentGateway coordinates: %q %q", got.AgentGatewayAdminURL, got.AgentGatewayConfigPath)
		}
		persisted, err := readConfig(store.path)
		if err != nil {
			t.Fatalf("read persisted config: %v", err)
		}
		if persisted.AgentGatewayAdminURL != adminURL || persisted.AgentGatewayConfigPath != configPath {
			t.Errorf("reset did not persist AgentGateway coordinates: %q %q", persisted.AgentGatewayAdminURL, persisted.AgentGatewayConfigPath)
		}
	})
}
