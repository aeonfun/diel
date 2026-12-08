package runner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// nonFakeOMP is deliberately not a fakeMarker, so the runner's real-credential
// pre-flight checks (auth, and the GitHub-token guard) are exercised. It records
// whether omp was reached.
type nonFakeOMP struct{ calls int }

func (n *nonFakeOMP) Run(_ context.Context, _ omp.Request) (omp.Result, error) {
	n.calls++
	return omp.Result{Text: "GITHUB_MONITOR_OK"}, nil
}

// TestRepoGrantWithoutTokenSkipsBeforeOMP: a skill with a repository grant but
// no GH_TOKEN/GITHUB_TOKEN/GH_GLOBAL in the environment must be skipped before
// omp is invoked - the grant forwards a token, it does not create one, so the
// run would otherwise reach omp with no GitHub access and degrade to a no-op.
func TestRepoGrantWithoutTokenSkipsBeforeOMP(t *testing.T) {
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "github-monitor", "skill.toml"),
		"name = \"github-monitor\"\ncapabilities = [\"repository_read\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "github-monitor", "SKILL.md"), "# github-monitor\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Grants = map[string]config.Grant{"github": {Capabilities: []string{"repository_read"}}}
	t.Setenv("OPENROUTER_API_KEY", "or-key")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_GLOBAL", "")
	at := func() time.Time { return time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC) }
	opts := Options{Skill: "github-monitor", NoGit: true, NoScore: true, NoNotify: true}

	noTok := &nonFakeOMP{}
	rec, err := Run(context.Background(), cfg, opts,
		Deps{OMP: noTok, Git: noopGit{}, Notify: skipNotify{}, Now: at})
	if noTok.calls != 0 {
		t.Fatal("granted repo skill with no GitHub token must skip before invoking omp")
	}
	if err == nil || !strings.Contains(err.Error(), "no GitHub token") {
		t.Fatalf("want a GitHub-token failure, got err=%v", err)
	}
	if rec == nil || !strings.Contains(rec.Error, "no GitHub token") {
		t.Fatalf("skip reason not recorded on the ledger: rec=%v", rec)
	}
	// The pre-flight uses the pure githubGrantName, so a skipped run must not
	// consume any of the grant's daily budget.
	if used := config.DailyUsed(cfg.WorkspaceDir, "github", at()); used != 0 {
		t.Fatalf("skipped run charged the grant daily budget: got %d, want 0", used)
	}

	t.Setenv("GH_TOKEN", "secret-gh")
	haveTok := &nonFakeOMP{}
	if _, err := Run(context.Background(), cfg, opts,
		Deps{OMP: haveTok, Git: noopGit{}, Notify: skipNotify{}, Now: at}); err != nil {
		t.Fatal(err)
	}
	if haveTok.calls == 0 {
		t.Fatal("with GH_TOKEN set the granted run should reach omp")
	}
	// The grant is counted once (at EnvSpec build), not twice: the pre-flight
	// resolves the grant name via the pure helper and never calls IncrDaily.
	if used := config.DailyUsed(cfg.WorkspaceDir, "github", at()); used != 1 {
		t.Fatalf("grant daily usage double-counted: got %d, want 1", used)
	}
}
