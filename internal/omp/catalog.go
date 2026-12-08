package omp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// OpenRouter catalog refresh.
//
// In print mode omp resolves --model against the OpenRouter catalog it has
// cached in the profile's models.db, and on a fresh HOME (every Actions runner)
// that is the catalog bundled into the binary. omp 18.8.3's bundled catalog
// predates anthropic/claude-haiku-5.5, so the pinned
// openrouter/anthropic/claude-haiku-5.5 (the OpenRouter small and scorer
// default) was fuzzy-matched to the retired anthropic/claude-3.5-haiku and every
// such run failed "404 No endpoints found". A stale cache does the same. omp
// only fetches the live catalog for `omp models`, so before an OpenRouter
// attempt the engine runs `omp models refresh openrouter` in the run's HOME.

// catalogRefreshTimeout bounds the refresh; on timeout the run goes ahead on
// whatever catalog omp has.
const catalogRefreshTimeout = 20 * time.Second

// catalogFreshFor is how long a successful refresh is trusted, across engine
// processes, before the next OpenRouter run refreshes again.
const catalogFreshFor = 24 * time.Hour

// catalogRefreshed holds the HOME|profile keys this process already tried, so
// a refresh (or a failing one, offline) costs each engine process at most one
// call per omp HOME and profile.
var (
	catalogMu        sync.Mutex
	catalogRefreshed = map[string]bool{}
)

// refreshCatalog makes sure omp's OpenRouter catalog for the run's HOME and
// profile is current when model is an OpenRouter selector. env is the
// environment the run itself uses (its HOME and OPENROUTER_API_KEY). It
// returns "" when nothing was needed or the refresh worked, else why it failed;
// the run goes ahead either way.
func refreshCatalog(ctx context.Context, bin string, env []string, profile, model string) string {
	if !isOpenRouterModel(model) {
		return ""
	}
	key := envValue(env, "HOME") + "\x00" + ompProfile(profile)
	catalogMu.Lock()
	defer catalogMu.Unlock()
	if catalogRefreshed[key] {
		return ""
	}
	catalogRefreshed[key] = true
	stamp := catalogStamp(key)
	if fi, err := os.Stat(stamp); err == nil && time.Since(fi.ModTime()) < catalogFreshFor {
		return ""
	}
	if err := runCatalogRefresh(ctx, bin, env, profile); err != nil {
		return "openrouter catalog refresh failed: " + err.Error()
	}
	if stamp != "" && os.MkdirAll(filepath.Dir(stamp), 0o700) == nil {
		_ = os.WriteFile(stamp, nil, 0o600)
	}
	return ""
}

func isOpenRouterModel(model string) bool {
	provider, id, ok := strings.Cut(strings.TrimSpace(model), "/")
	return ok && provider == openRouterProvider && id != ""
}

// runCatalogRefresh runs `omp models refresh openrouter --json`. omp exits 0
// with an empty list when it could not fetch (no key, offline), so an empty
// list is a failure too.
func runCatalogRefresh(ctx context.Context, bin string, env []string, profile string) error {
	ctx, cancel := context.WithTimeout(ctx, catalogRefreshTimeout)
	defer cancel()
	var args []string
	if profile != "" {
		args = append(args, "--profile", profile)
	}
	args = append(args, "models", "refresh", openRouterProvider, "--json")
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	cmd.Stdin = nil
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return fmt.Errorf("timed out after %s", catalogRefreshTimeout)
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return fmt.Errorf("%v: %s", err, firstLine(string(ee.Stderr)))
		}
		return err
	}
	var listing struct {
		Models []json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(out, &listing); err != nil {
		return fmt.Errorf("unreadable omp models output: %w", err)
	}
	if len(listing.Models) == 0 {
		return errors.New("omp fetched no openrouter models (missing OPENROUTER_API_KEY or offline)")
	}
	return nil
}

// catalogStamp is the file whose mtime records the last successful refresh for
// key, or "" when there is no user cache dir.
func catalogStamp(key string) string {
	base, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(base, "aeon", "omp-catalog", hex.EncodeToString(sum[:8])+"-"+openRouterProvider)
}

func envValue(env []string, key string) string {
	prefix := key + "="
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], prefix) {
			return strings.TrimPrefix(env[i], prefix)
		}
	}
	return ""
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
