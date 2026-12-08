package secrets

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
)

// SourceToken is the repo secret the workflow checks out the engine source
// repo with.
const SourceToken = "AEON_SOURCE_TOKEN"

// SourceFallbacks are the repo secrets the workflow uses for the source
// checkout when SourceToken is not set, in order. The fleet PAT (GH_GLOBAL)
// is not one: every secret the run job names is within a skill's reach.
var SourceFallbacks = []string{"GH_OPERATOR_TOKEN"}

// SourceHint says what the source token is for: reading the ENGINE source
// repo src, not the instance repo.
func SourceHint(src string) string {
	return fmt.Sprintf("it must be able to READ the engine source repo %s (not this instance repo); a fine-grained token must select %s with Contents: Read", src, src)
}

// RepoPrivate asks gh whether repo is private. known is false when gh is not
// on PATH or cannot tell (no access, no network), so callers keep the advice
// they would give without the answer.
func RepoPrivate(ctx context.Context, repo string) (private, known bool) {
	if _, err := exec.LookPath("gh"); err != nil {
		return false, false
	}
	out, err := exec.CommandContext(ctx, "gh", "api", "repos/"+repo, "--jq", ".private").Output()
	if err != nil {
		return false, false
	}
	switch strings.TrimSpace(string(out)) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// ApplySourceVisibility settles the source-token item once the source repo's
// visibility is known: a public source needs no token, so the item goes; a
// private one cannot be built on Actions without it, so it is required. An
// unknown answer leaves it optional.
func ApplySourceVisibility(items []Item, src string, private, known bool) []Item {
	if !known {
		return items
	}
	if !private {
		return slices.DeleteFunc(items, func(it Item) bool { return it.Name == SourceToken })
	}
	for i := range items {
		if items[i].Name == SourceToken {
			items[i].Optional = false
			items[i].Note = "read private engine source " + src
		}
	}
	return items
}

// GitHubAPI is the REST base CanReadRepo calls; tests point it at a local
// server.
var GitHubAPI = "https://api.github.com"

// CanReadRepo checks that token can read repo: GET /repos/<repo> must answer
// 200. The token travels in a request header from this process, never in a
// child's argv.
func CanReadRepo(ctx context.Context, token, repo string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(GitHubAPI, "/")+"/repos/"+repo, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("could not reach GitHub: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub answered HTTP %d", resp.StatusCode)
	}
	return nil
}

// LoginUnsetHere reports whether a login item a local run needs has no env
// value on this machine, so whether the omp vault is worth asking (LoggedIn).
func LoginUnsetHere(workspace string, items []Item) bool {
	for _, it := range items {
		if it.Kind == KindLogin && it.Local && LocalSource(workspace, it) == "" {
			return true
		}
	}
	return false
}

// LoggedIn lists the providers a local run can log in to without the login's
// env var: those signed in to the omp profile vault and those with a durable
// token in the env. It runs omp, so ask only when LoginUnsetHere.
func LoggedIn(cfg *config.File) map[string]bool {
	out := auth.DurableAuthed()
	if subs, err := auth.List(cfg); err == nil {
		for _, s := range subs {
			out[auth.CanonicalProvider(s.Provider)] = true
		}
	}
	return out
}
