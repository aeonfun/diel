package computeruse

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

// TestProvisionBrowserUse: the written config seeds the default browser profile's
// allowed_domains (exact + subdomain wildcard) and the isolated user-data-dir,
// runs headless, and overwrites a stale unrestricted config so the allowlist is
// enforced rather than left null.
func TestProvisionBrowserUse(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "browseruse")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A stale config browser-use would have written on first use: no restrictions.
	stale := `{"browser_profile":{"x":{"id":"x","default":true,"allowed_domains":null}},"llm":{},"agent":{}}`
	if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}

	cu := config.ComputerUse{
		Enabled:      true,
		Backend:      "local",
		ProfileDir:   "/tmp/iso-profile",
		AllowDomains: []string{"example.com", "docs.internal"},
	}
	if err := ProvisionBrowserUse(cfgDir, cu); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(cfgDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got buConfig
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("written config is not valid json: %v", err)
	}
	if len(got.BrowserProfile) != 1 {
		t.Fatalf("want exactly one profile, got %d", len(got.BrowserProfile))
	}
	var p buProfileEntry
	for _, v := range got.BrowserProfile {
		p = v
	}
	if !p.Default {
		t.Error("profile must be the default")
	}
	if !p.Headless {
		t.Error("profile should run headless")
	}
	// The extensions browser-use installs by default are downloaded at browser
	// start, off the allowlist, so the key must be written and false.
	var rawCfg struct {
		BrowserProfile map[string]map[string]any `json:"browser_profile"`
	}
	if err := json.Unmarshal(raw, &rawCfg); err != nil {
		t.Fatal(err)
	}
	for _, v := range rawCfg.BrowserProfile {
		if ext, ok := v["enable_default_extensions"]; !ok || ext != false {
			t.Errorf("enable_default_extensions = %v (present %v), want false", ext, ok)
		}
	}
	if p.UserDataDir == nil || *p.UserDataDir != "/tmp/iso-profile" {
		t.Errorf("user_data_dir = %v, want /tmp/iso-profile", p.UserDataDir)
	}
	// The keychain-safe flags must be present, or Chrome prompts on every launch
	// under omp's isolated HOME.
	haveArgs := map[string]bool{}
	for _, a := range p.Args {
		haveArgs[a] = true
	}
	if !haveArgs["--password-store=basic"] || !haveArgs["--use-mock-keychain"] {
		t.Errorf("profile args %v missing the keychain-safe flags", p.Args)
	}
	want := map[string]bool{"example.com": true, "*.example.com": true, "docs.internal": true, "*.docs.internal": true}
	for _, d := range p.AllowedDomains {
		delete(want, d)
	}
	if len(want) != 0 {
		t.Fatalf("allowed_domains %v missing %v", p.AllowedDomains, want)
	}
	// llm and agent keys must remain present so browser-use keeps DB-style parsing.
	if got.LLM == nil || got.Agent == nil {
		t.Error("llm and agent objects must be present")
	}
}

// TestProvisionBrowserUseNoop: an empty config dir or empty allowlist writes
// nothing.
func TestProvisionBrowserUseNoop(t *testing.T) {
	if err := ProvisionBrowserUse("", config.ComputerUse{AllowDomains: []string{"x.com"}}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := ProvisionBrowserUse(dir, config.ComputerUse{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(err) {
		t.Fatal("no allowlist should write no config")
	}
}

// TestLocalBackend: Local tracks the resolved backend, not the raw string.
func TestLocalBackend(t *testing.T) {
	if !Local(config.ComputerUse{}, "local") {
		t.Error("default backend on local is a local browser")
	}
	if Local(config.ComputerUse{Backend: "browserbase"}, "local") {
		t.Error("browserbase is not a local browser")
	}
	if !Local(config.ComputerUse{Backend: "auto"}, "local") {
		t.Error("auto on the local executor is a local browser")
	}
	if Local(config.ComputerUse{Backend: "auto"}, "actions") {
		t.Error("auto on actions is a remote browser")
	}
}

// TestBrowserUseConfigEnv: the env pins the provisioned config and turns off
// browser-use telemetry, which otherwise reports every tool call off the
// allowlist.
func TestBrowserUseConfigEnv(t *testing.T) {
	got := map[string]bool{}
	for _, kv := range BrowserUseConfigEnv("/tmp/bu") {
		got[kv] = true
	}
	for _, want := range []string{"BROWSER_USE_CONFIG_DIR=/tmp/bu", "ANONYMIZED_TELEMETRY=false"} {
		if !got[want] {
			t.Errorf("env %v missing %s", got, want)
		}
	}
}
