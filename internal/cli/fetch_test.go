package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/runner"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// Past the Actions job deadline a tick starts no skill: each due one is
// recorded as a policy-skip deferral, and the tick is not a failure.
func TestRunSkillsDefersPastTheJobDeadline(t *testing.T) {
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	t.Setenv(runner.JobDeadlineEnv, time.Now().Add(time.Minute).UTC().Format(time.RFC3339))
	code := runSkills(context.Background(), cfg, []string{"digest", "heartbeat"}, runner.Options{Scheduled: true, NoGit: true}, runner.Deps{}, "due")
	if code != 0 {
		t.Fatalf("a deferred tick exits %d, want 0", code)
	}
	recs, err := ledger.New(ws).List()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("want a deferral record per skill, got %d", len(recs))
	}
	for _, r := range recs {
		if !ledger.IsTickDeferral(r) || !ledger.IsPolicySkip(r.Error) {
			t.Fatalf("record %s error %q is not a tick deferral", r.ID, r.Error)
		}
	}
}

func TestRunDirHint(t *testing.T) {
	ws := t.TempDir()
	rec := &ledger.Record{ID: "run_x", ActionsRunID: 7}
	if h := runDirHint(ws, rec); !strings.Contains(h, "aeon fetch run_x") {
		t.Fatalf("an Actions run with no run dir here gets the fetch hint, got %q", h)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".aeon", "run_x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if h := runDirHint(ws, rec); h != "" {
		t.Fatalf("a fetched run needs no hint, got %q", h)
	}
	if h := runDirHint(ws, &ledger.Record{ID: "run_local"}); h != "" {
		t.Fatalf("a local run needs no hint, got %q", h)
	}
}

func TestFetchUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"run_x", "--unpublished"}, {"--bogus"}} {
		if code := cmdFetch(args); code != 2 {
			t.Fatalf("fetch %v = %d, want usage error 2", args, code)
		}
	}
}

// A workspace whose origin is not on GitHub gets the plain reason, not a
// complaint that a local path is not owner/name.
func TestFetchNonGitHubOrigin(t *testing.T) {
	ws := t.TempDir()
	if err := scaffold.MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", filepath.Join(t.TempDir(), "remote")}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	t.Chdir(ws)
	t.Setenv("GITHUB_ACTIONS", "")
	code, stderr := captureStderr(t, func() int { return cmdFetch([]string{"run_x"}) })
	if code != 1 || !strings.Contains(stderr, "no origin remote on GitHub") {
		t.Fatalf("fetch with a local origin: exit %d, %q", code, stderr)
	}
}
