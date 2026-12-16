package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"

	"github.com/aeonfun/diel/internal/auth"
	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/daemon"
)

// Row is one line of `diel secrets status`. It never carries a value.
type Row struct {
	Item
	NeededBy string `json:"needed_by"`
	// LocalState: "set (env)", "set (daemon.env)", "set (gh auth)", "set (omp
	// login)" (a login met by the omp vault), "unset",
	// or "-" when no local run needs it.
	LocalState string `json:"local_state"`
	// RepoState: "set", "set (<other secret>)", "missing", "?" (not checked)
	// or "-" when no Actions run needs it.
	RepoState string `json:"repo_state"`
	// WorkflowState: "yes", "no", "?" (no workflow file) or "-".
	WorkflowState string `json:"workflow_state"`
	// Problems are why a required secret is not where it is needed.
	Problems []string `json:"problems,omitempty"`
}

// StatusInput is what Rows compares.
type StatusInput struct {
	Items     []Item
	Workspace string
	Repo      string
	// RepoNames are the secret names the repo has, nil when not checked.
	RepoNames map[string]bool
	// Workflow is the parsed workflow, nil when there is none.
	Workflow *Workflow
	// LoggedIn are the providers this machine logs in to without the login's
	// env var (LoggedIn), so a local run's login item is met. nil when not
	// checked.
	LoggedIn map[string]bool
}

// Rows builds the status table.
func Rows(in StatusInput) []Row {
	out := make([]Row, 0, len(in.Items))
	for _, it := range in.Items {
		r := Row{Item: it, NeededBy: it.By(), LocalState: "-", RepoState: "-", WorkflowState: "-"}
		if len(it.Withheld) > 0 && !it.Local && !it.Actions {
			r.NeededBy += " (withheld: needs a " + it.Gate + " grant)"
		}
		if it.Local {
			r.LocalState = "unset"
			if src := LocalSource(in.Workspace, it); src != "" {
				r.LocalState = "set (" + src + ")"
			} else if it.Kind == KindLogin && in.LoggedIn[auth.CanonicalProvider(it.Note)] {
				// omp logs in from the profile vault (or a durable token);
				// the repo still needs the secret for Actions.
				r.LocalState = "set (omp login)"
			} else if !it.Optional {
				r.Problems = append(r.Problems, "unset on this machine")
			}
		}
		if it.Actions {
			r.RepoState = "?"
			if in.RepoNames != nil {
				r.RepoState = "missing"
				for _, n := range in.Workflow.RepoSecrets(it) {
					if in.RepoNames[n] {
						r.RepoState = "set"
						if n != it.Secret {
							r.RepoState = "set (" + n + ")"
						}
						break
					}
				}
				if r.RepoState == "missing" && !it.Optional {
					r.Problems = append(r.Problems, "missing on "+in.Repo)
				}
			}
			r.WorkflowState = "?"
			if in.Workflow != nil {
				r.WorkflowState = "no"
				if in.Workflow.Delivers(it) {
					r.WorkflowState = "yes"
				} else if !it.Optional || it.Kind == KindSkill {
					r.Problems = append(r.Problems, "the workflow does not deliver it")
				}
			}
		}
		out = append(out, r)
	}
	return out
}

// Leftover is a repo secret left from MiniAeon or Aeon Next, whose MINIAEON_*
// and AEON_* names Diel never reads.
type Leftover struct {
	Name string `json:"name"`
	// Product is the earlier Diel the name is from: MiniAeon or Aeon Next.
	Product string `json:"product"`
	// RenameTo is the DIEL_* name Diel reads in its place.
	RenameTo string `json:"rename_to"`
	// Renamed is true when the repo already has RenameTo, so the leftover
	// only needs removing.
	Renamed bool `json:"renamed"`
}

// Leftovers lists the MINIAEON_* secrets in names (a repo's secret names),
// and the AEON_* ones whose DIEL_* name is set too (an AEON_* name alone may
// be the Aeon product's; AEON_FEE_* is never Diel's), sorted.
func Leftovers(names map[string]bool) []Leftover {
	var out []Leftover
	for n := range names {
		if rest, ok := strings.CutPrefix(n, "MINIAEON_"); ok && rest != "" {
			to := "DIEL_" + rest
			out = append(out, Leftover{Name: n, Product: "MiniAeon", RenameTo: to, Renamed: names[to]})
			continue
		}
		if rest, ok := strings.CutPrefix(n, "AEON_"); ok && rest != "" && !strings.HasPrefix(n, "AEON_FEE_") && names["DIEL_"+rest] {
			out = append(out, Leftover{Name: n, Product: "Aeon Next", RenameTo: "DIEL_" + rest, Renamed: true})
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// Failing reports whether any required secret is missing where it is needed.
func Failing(rows []Row) bool {
	for _, r := range rows {
		if !r.Optional && len(r.Problems) > 0 {
			return true
		}
	}
	return false
}

// LocalSource names where this machine has it: "daemon.env", "env", "gh auth"
// (the operator's gh login, filled by the CLI), or "". A value only in pass
// is not counted: local runs read daemon.env, which `secrets sync` fills.
func LocalSource(workspace string, it Item) string {
	for _, n := range localNames(it) {
		if daemon.EnvFileValue(workspace, n) != "" {
			return "daemon.env"
		}
		if os.Getenv(n) != "" {
			if auth.FilledFromGH(n) {
				return "gh auth"
			}
			return "env"
		}
	}
	return ""
}

func localNames(it Item) []string {
	// The cross-repo token is read under its own name only: the operator's
	// GH_GLOBAL can push to this repo, so it must never be sent as it.
	if it.Secret == CrossRepoSecret {
		return []string{CrossRepoSecret}
	}
	out := []string{it.Name}
	if it.Secret != it.Name {
		out = append(out, it.Secret)
	}
	return out
}

// GHRepoSecrets lists the names of the Actions secrets repo can use (its own,
// then its organization's, best effort) with `gh`. Values never leave GitHub.
func GHRepoSecrets(ctx context.Context, repo string) (map[string]bool, error) {
	if _, err := exec.LookPath("gh"); err != nil {
		return nil, fmt.Errorf("gh CLI not found on PATH")
	}
	cmd := exec.CommandContext(ctx, "gh", "secret", "list", "--repo", repo, "--json", "name")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("gh secret list: %s", firstLine(stderr.String(), err))
	}
	var list []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("gh secret list: %w", err)
	}
	out := map[string]bool{}
	for _, s := range list {
		out[s.Name] = true
	}
	org, err := exec.CommandContext(ctx, "gh", "api", "repos/"+repo+"/actions/organization-secrets", "--jq", ".secrets[].name").Output()
	if err == nil {
		for _, n := range strings.Fields(string(org)) {
			out[n] = true
		}
	}
	return out, nil
}

func firstLine(s string, err error) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return err.Error()
	}
	return s
}

// Value sources for push.
const (
	FromEnv    = "env"
	FromDaemon = "daemon"
	FromPass   = "pass"
)

// Lookup finds a value for it on this machine, trying sources in order: the
// process env (never a gh login the CLI filled), daemon.env, and `pass show`
// of the path [secrets.pass] names for it or <passPrefix>/<Secret>. It
// returns the value, where it came from, and notes on what it skipped. The
// value is for `gh secret set` on stdin only.
func Lookup(ctx context.Context, cfg *config.File, workspace string, it Item, sources []string, passPrefix string) (value, from string, notes []string, err error) {
	for _, src := range sources {
		switch src {
		case FromEnv:
			for _, n := range localNames(it) {
				v := strings.TrimSpace(os.Getenv(n))
				if v == "" {
					continue
				}
				if auth.FilledFromGH(n) {
					notes = append(notes, n+" in the env is your own gh login (gh auth token), which reaches every repo you can; not pushed")
					continue
				}
				if dv := daemon.EnvFileValue(workspace, n); dv != "" && dv == v {
					return v, "daemon.env", notes, nil
				}
				return v, "env", notes, nil
			}
		case FromDaemon:
			for _, n := range localNames(it) {
				if v := strings.TrimSpace(daemon.EnvFileValue(workspace, n)); v != "" {
					return v, "daemon.env", notes, nil
				}
			}
		case FromPass:
			path := PassPath(cfg, it, passPrefix)
			if path == "" {
				continue
			}
			v, err := PassShow(ctx, path)
			if errors.Is(err, ErrNotInPass) || errors.Is(err, errNoPass) {
				continue
			}
			if err != nil {
				return "", "", notes, err
			}
			if v != "" {
				return v, "pass " + path, notes, nil
			}
		}
	}
	return "", "", notes, nil
}

// PassPath is the `pass` entry for it: [secrets.pass] by repo secret name,
// then by env name, then <prefix>/<Secret>, where prefix "" is the
// instance's [secrets] pass_prefix. "" when there is none.
func PassPath(cfg *config.File, it Item, prefix string) string {
	if cfg != nil {
		names := []string{it.Secret, it.Name}
		if it.Secret == CrossRepoSecret {
			names = localNames(it)
		}
		for _, n := range names {
			if p := strings.TrimSpace(cfg.Secrets.Pass[n]); p != "" {
				return p
			}
		}
	}
	prefix = strings.Trim(strings.TrimSpace(prefix), "/")
	if prefix == "" {
		prefix = Prefix(cfg)
	}
	if prefix == "" {
		return ""
	}
	return prefix + "/" + it.Secret
}

// PassShow returns the first line of `pass show path` (pass keeps the secret
// on the first line). The value is never printed; pass's own error text is.
func PassShow(ctx context.Context, path string) (string, error) {
	if !config.PassPathOK(path) {
		return "", fmt.Errorf("pass path %q is not valid", path)
	}
	bin, err := exec.LookPath("pass")
	if err != nil {
		return "", errNoPass
	}
	cmd := exec.CommandContext(ctx, bin, "show", path)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if strings.Contains(stderr.String(), "is not in the password store") {
			return "", fmt.Errorf("pass show %s: %w", path, ErrNotInPass)
		}
		return "", fmt.Errorf("pass show %s: %s", path, firstLine(stderr.String(), err))
	}
	v, _, _ := strings.Cut(stdout.String(), "\n")
	return strings.TrimSpace(v), nil
}
