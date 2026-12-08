package computeruse

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/aeonfun/aeon-next/internal/config"
)

// Local reports whether the resolved computer-use backend for an executor is a
// local browser (the default browser-use setup). Remote backends drive a cloud
// browser and provision their allowlist through the vendor, not a local file.
func Local(cu config.ComputerUse, executor string) bool {
	return isLocalBackend(EffectiveBackend(cu, executor))
}

// browser-use reads its configuration from <config-dir>/config.json, defaulting
// to $HOME/.config/browseruse. The MCP server builds the browser's default
// profile from this file, and its SecurityWatchdog fails a navigation closed when
// the profile's allowed_domains is set and the target host is not covered. The
// domain allowlist is therefore only enforced at the browser once this file
// carries it; the injected prompt alone does not block a navigation.

type buProfileEntry struct {
	ID             string   `json:"id"`
	Default        bool     `json:"default"`
	Headless       bool     `json:"headless"`
	UserDataDir    *string  `json:"user_data_dir"`
	AllowedDomains []string `json:"allowed_domains"`
	// Args are extra Chromium launch flags. Because omp runs the MCP server under
	// an isolated $HOME, Chrome cannot reach the macOS login keychain and pops a
	// blocking "Keychain Not Found" dialog on every launch (and can fail to start
	// headless). Forcing the basic/mock password store keeps it non-interactive.
	Args []string `json:"args"`
	// EnableDefaultExtensions is written false: by default browser-use downloads
	// three browser extensions (uBlock, a cookie-banner blocker, ClearURLs) when
	// the browser starts, a request to hosts outside the run's allowlist.
	EnableDefaultExtensions bool `json:"enable_default_extensions"`
}

// keychainSafeArgs stop Chrome from reaching for the macOS login keychain, which
// is unreachable under omp's isolated $HOME and otherwise prompts on every launch.
var keychainSafeArgs = []string{"--password-store=basic", "--use-mock-keychain"}

type buConfig struct {
	BrowserProfile map[string]buProfileEntry `json:"browser_profile"`
	// llm and agent are kept as present (possibly empty) objects so browser-use
	// recognizes the file as its DB-style config rather than migrating it and
	// dropping the profile we wrote.
	LLM   map[string]any `json:"llm"`
	Agent map[string]any `json:"agent"`
}

// fixedProfileID is a stable id for the single default profile we write. It is a
// constant (not random) so provisioning is deterministic and idempotent across
// runs; browser-use keys profiles by id, so reusing one overwrites in place.
const fixedProfileID = "00000000-0000-4000-8000-aeoncu01"

// ProvisionBrowserUse writes a browser-use config into dir (the directory
// BROWSER_USE_CONFIG_DIR names) so the local browser backend enforces
// cu.AllowDomains. It overwrites any existing config so a stale file
// (browser-use writes one with allowed_domains=null on first use) cannot leave
// the allowlist unenforced. It is a no-op when the allowlist is empty, since
// Preflight already refuses that case. profileDir pins the isolated
// user-data-dir; the browser runs headless so a scheduled run never steals focus.
func ProvisionBrowserUse(dir string, cu config.ComputerUse) error {
	if strings.TrimSpace(dir) == "" || len(cu.AllowDomains) == 0 {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var udd *string
	if p := strings.TrimSpace(cu.ProfileDir); p != "" {
		udd = &p
	}
	cfg := buConfig{
		BrowserProfile: map[string]buProfileEntry{
			fixedProfileID: {
				ID:             fixedProfileID,
				Default:        true,
				Headless:       true,
				UserDataDir:    udd,
				AllowedDomains: browserUseAllowPatterns(cu.AllowDomains),
				Args:           keychainSafeArgs,

				EnableDefaultExtensions: false,
			},
		},
		LLM:   map[string]any{},
		Agent: map[string]any{},
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "config.json"), append(raw, '\n'), 0o644)
}

// BrowserUseDir is the per-run directory the runner writes the browser-use
// config into, outside the workspace. The runner removes it when the run ends,
// and the interceptor when it shuts its backend down.
func BrowserUseDir(runID string) string {
	return filepath.Join(os.TempDir(), "aeon-cu-"+runID+"-browseruse")
}

// BrowserUseConfigEnv pins browser-use to the config ProvisionBrowserUse wrote
// into dir. browser-use looks under $XDG_CONFIG_HOME before $HOME, and the omp
// child env keeps the operator's XDG_CONFIG_HOME (a GitHub runner sets
// /home/runner/.config), so without this the MCP server reads a different config
// with no allowlist and a headed browser, which exits at once on a machine with
// no display.
//
// It also turns off browser-use's telemetry. Left on, the MCP server reports its
// start and every tool call to PostHog, including the command line of the
// process that launched it (the interceptor, with the workspace path and run
// id): a request outside the allowlist on every call. Cloud sync defaults to the
// telemetry setting, so it goes off with it.
func BrowserUseConfigEnv(dir string) []string {
	return []string{"BROWSER_USE_CONFIG_DIR=" + dir, "ANONYMIZED_TELEMETRY=false"}
}

// browserUseAllowPatterns expands the operator allowlist into browser-use domain
// patterns. Each domain is listed exactly and as "*.<domain>" so subdomains are
// covered, matching the subdomain rule aeon's own Decide uses. A pattern the
// operator already wrote with a wildcard is passed through untouched.
func browserUseAllowPatterns(domains []string) []string {
	out := make([]string, 0, len(domains)*2)
	seen := map[string]bool{}
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, d := range domains {
		d = strings.TrimSpace(strings.ToLower(d))
		if d == "" {
			continue
		}
		add(d)
		if !strings.Contains(d, "*") {
			add("*." + d)
		}
	}
	return out
}

// ProfilePath is the absolute path of the isolated browser profile
// (profile_dir), with a leading ~/ taken from home and a relative path from the
// workspace, or "" when none is set.
func ProfilePath(cu config.ComputerUse, workspace, home string) string {
	p := strings.TrimSpace(cu.ProfileDir)
	switch {
	case p == "":
		return ""
	case p == "~" || strings.HasPrefix(p, "~/"):
		if home == "" {
			return ""
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	case !filepath.IsAbs(p):
		p = filepath.Join(workspace, p)
	}
	return filepath.Clean(p)
}
