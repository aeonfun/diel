package omp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// OpenRouter output ceiling (issue #333).
//
// omp leaves the output-token field off every OpenRouter request unless the
// caller set one explicitly (so OpenRouter can route to upstreams whose caps
// differ from omp's catalog), and its headless agent loop never sets one.
// OpenRouter then prices each request at the model's whole completion window
// (the upstream maximum, or context minus prompt) and answers 402 "requires
// more credits, or fewer max_tokens" once the key's remaining credit is below
// that, however few tokens the turn actually needs. A long run fails late,
// after the real work is done.
//
// omp's only lever is a models.yml model override: maxTokens together with
// compat.alwaysSendMaxTokens makes it send the cap as max_output_tokens
// (Responses) or max_completion_tokens (Chat Completions). omp reads models.yml
// only from the profile's agent dir, so a capped run gets a per-run $HOME whose
// .omp is the isolated home's view of the operator's (symlinks, so the
// credential vault and caches are the real ones) except for a generated
// models.yml.

const openRouterProvider = "openrouter"

// capHomeMarker, inside a per-run capped $HOME or an isolated $HOME, records
// the operator's real ~/.omp. A delegated child's diel inherits that $HOME
// from the parent's omp and must mirror (or link) the real ~/.omp, not the
// parent's view of it.
const capHomeMarker = ".diel-real-omp"

// modelsConfigFiles are the names omp loads (or migrates) its models config
// from. An operator file under any of them owns the models config: diel
// does not merge into it.
var modelsConfigFiles = []string{"models.yml", "models.yaml", "models.json"}

// thinkingSuffixes are omp's trailing ":level" selector suffixes. They are not
// part of the catalog id a models.yml override is keyed by.
var thinkingSuffixes = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// catalogTimeout bounds the `omp models` lookup that clamps the cap to the
// model's catalog ceiling. The lookup is best-effort: on timeout the configured
// cap is used as is.
const catalogTimeout = 30 * time.Second

// OutputCapModelIDs returns the omp catalog ids a models.yml override must name
// to cap model, or nil when model is not an OpenRouter selector. A trailing
// thinking suffix is stripped; the full id is kept too, since OpenRouter ids
// themselves can carry a colon (":free").
func OutputCapModelIDs(model string) []string {
	provider, id, ok := strings.Cut(strings.TrimSpace(model), "/")
	if !ok || provider != openRouterProvider || id == "" {
		return nil
	}
	ids := []string{id}
	if i := strings.LastIndex(id, ":"); i > 0 && slices.Contains(thinkingSuffixes, id[i+1:]) {
		ids = append(ids, id[:i])
	}
	return ids
}

func outputCapOverrides(ids []string, limit int) map[string]any {
	overrides := map[string]any{}
	for _, id := range ids {
		overrides[id] = map[string]any{
			"maxTokens": limit,
			"compat":    map[string]any{"alwaysSendMaxTokens": true},
		}
	}
	return overrides
}

// modelsYAML renders a models.yml with providers. JSON is valid YAML, and
// marshalling quotes every id safely.
func modelsYAML(providers map[string]any) ([]byte, error) {
	raw, err := json.MarshalIndent(map[string]any{"providers": providers}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// realOmpDir returns the operator's real ~/.omp, following a per-run capped
// $HOME or an isolated $HOME (both record it in capHomeMarker) back to it.
func realOmpDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if raw, err := os.ReadFile(filepath.Join(home, capHomeMarker)); err == nil {
		if p := strings.TrimSpace(string(raw)); p != "" {
			return p, nil
		}
	}
	return filepath.Join(home, ".omp"), nil
}

// agentDirRel is the profile's agent dir relative to ~/.omp.
func agentDirRel(profile string) []string {
	if profile == "" {
		return []string{"agent"}
	}
	return []string{"profiles", profile, "agent"}
}

// outputCapHome prepares the per-run $HOME for a capped OpenRouter run or a
// Bankr run (bankr.go). It returns "" and no error when req is neither. When
// the operator's agent dir already has a models config, it returns "" and a
// note instead: that file wins and diel does not rewrite operator config.
// cleanup removes the home.
func outputCapHome(ctx context.Context, bin string, env []string, req Request) (home string, cleanup func(), note string, err error) {
	cleanup = func() {}
	var ids []string
	if req.MaxOutputTokens > 0 {
		ids = OutputCapModelIDs(req.Model)
	}
	bankr := IsBankrModel(req.Model)
	if len(ids) == 0 && !bankr {
		return "", cleanup, "", nil
	}
	realOmp, err := realOmpDir()
	if err != nil {
		return "", cleanup, "", err
	}
	agentDir := filepath.Join(append([]string{realOmp}, agentDirRel(req.Profile)...)...)
	for _, name := range modelsConfigFiles {
		if _, err := os.Stat(filepath.Join(agentDir, name)); err == nil {
			if bankr {
				return "", cleanup, fmt.Sprintf("bankr provider not added: %s already exists; declare %s there (baseUrl %s, api anthropic-messages, apiKey %s)",
					filepath.Join(agentDir, name), bankrProvider, bankrBaseURL, bankrKeyEnv), nil
			}
			return "", cleanup, fmt.Sprintf("max_output_tokens not applied: %s already exists; add a modelOverrides entry for %s there (maxTokens plus compat.alwaysSendMaxTokens: true)",
				filepath.Join(agentDir, name), req.Model), nil
		}
	}
	providers := map[string]any{}
	if bankr {
		providers[bankrProvider] = bankrProviderConfig(ctx, envValue(env, bankrKeyEnv), req.Model)
	} else {
		limit := req.MaxOutputTokens
		if ceiling := catalogMaxTokens(ctx, bin, env, req.Profile, ids); ceiling > 0 && ceiling < limit {
			limit = ceiling
		}
		providers[openRouterProvider] = map[string]any{"modelOverrides": outputCapOverrides(ids, limit)}
	}
	models, err := modelsYAML(providers)
	if err != nil {
		return "", cleanup, "", err
	}
	home, err = os.MkdirTemp("", "diel-omp-home-cap-")
	if err != nil {
		return "", cleanup, "", err
	}
	cleanup = func() { _ = os.RemoveAll(home) }
	if err := os.WriteFile(filepath.Join(home, capHomeMarker), []byte(realOmp+"\n"), 0o600); err != nil {
		cleanup()
		return "", func() {}, "", err
	}
	if err := mirrorOmp(realOmp, home, req.Profile, models); err != nil {
		cleanup()
		return "", func() {}, "", err
	}
	linkCompilerCaches(operatorHome(realOmp), home)
	return home, cleanup, "", nil
}

// mirrorOmp builds home/.omp as the same view of realOmp an isolated home gets
// (linkOmpView: only what omp reads for profile, issue #350), then turns the
// links along the path to the profile's agent dir into real dirs whose entries
// are symlinks to the operator's own files, so the agent dir's models config
// can be replaced by models. A missing realOmp (a fresh runner) yields just
// that path and the generated file.
func mirrorOmp(realOmp, home, profile string, models []byte) error {
	profile = ompProfile(profile)
	src, dst := realOmp, filepath.Join(home, ".omp")
	if _, err := os.Stat(realOmp); err == nil {
		if err := linkOmpView(realOmp, dst, profile); err != nil {
			return err
		}
	}
	rel := agentDirRel(profile)
	for i, next := range rel {
		src, dst = filepath.Join(src, next), filepath.Join(dst, next)
		fi, err := os.Lstat(dst)
		if err == nil && fi.Mode()&os.ModeSymlink == 0 {
			continue // a dir the view built: keep its scoping
		}
		if err == nil {
			if err := os.Remove(dst); err != nil {
				return err
			}
		}
		skip := modelsConfigFiles
		if i < len(rel)-1 {
			skip = []string{rel[i+1]}
		}
		if err := linkEntries(src, dst, skip...); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(dst, "models.yml"), models, 0o600)
}

// linkEntries creates dst and symlinks every entry of src into it, except skip.
func linkEntries(src, dst string, skip ...string) error {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		if slices.Contains(skip, e.Name()) {
			continue
		}
		if err := os.Symlink(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// catalogMaxTokens returns omp's catalog output ceiling for the first of ids
// it lists under OpenRouter, or 0 when unknown. The cap never raises a model
// above its catalog value. Best-effort: any failure leaves the configured cap.
func catalogMaxTokens(ctx context.Context, bin string, env []string, profile string, ids []string) int {
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	var args []string
	if profile != "" {
		args = append(args, "--profile", profile)
	}
	args = append(args, "models", openRouterProvider, "--json")
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	cmd.Stdin = nil
	out, err := cmd.Output()
	if err != nil {
		return 0
	}
	var listing struct {
		Models []struct {
			Provider  string `json:"provider"`
			ID        string `json:"id"`
			MaxTokens *int   `json:"maxTokens"`
		} `json:"models"`
	}
	if json.Unmarshal(out, &listing) != nil {
		return 0
	}
	for _, id := range ids {
		for _, r := range listing.Models {
			if r.ID == id && (r.Provider == "" || r.Provider == openRouterProvider) && r.MaxTokens != nil {
				return *r.MaxTokens
			}
		}
	}
	return 0
}
