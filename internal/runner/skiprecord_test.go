package runner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// A run a gate refuses before omp starts (here a runtime = "local" skill
// dispatched on Actions, and a scheduled critical skill) commits and pushes its
// record and cron entry: on an ephemeral runner they were left untracked and
// died with the checkout, so origin never showed the skip and the next tick
// met the same slot again. A scheduled critical skill is a policy skip, not a
// failure: it moves no failure streak.
func TestPreRunSkipCommitsItsRecordOnActions(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	for _, c := range []struct {
		name, toml string
		opts       Options
		want       string
	}{
		{"local-only", "name = \"brew\"\nruntime = \"local\"\nwrite_scope = \"own-memory\"\n", Options{}, "runtime: skill is local-only"},
		{"critical scheduled", "name = \"brew\"\nruntime = \"any\"\nrisk = \"critical\"\nwrite_scope = \"own-memory\"\n", Options{Scheduled: true}, "critical skill never runs unattended"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeInstance(t, root)
			mustWrite(t, filepath.Join(root, "skills", "brew", "skill.toml"), c.toml)
			mustWrite(t, filepath.Join(root, "skills", "brew", "SKILL.md"), "# brew\nSay hi.\n")
			initRepo(t, root)
			addOrigin(t, root)
			cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
			if err != nil {
				t.Fatal(err)
			}
			opts := c.opts
			opts.Skill, opts.NoScore, opts.NoNotify = "brew", true, true
			fake := &fakeOMP{text: "no"}
			rec, err := Run(context.Background(), cfg, opts, Deps{
				OMP:    fake,
				Git:    gitpub.Git{},
				Notify: skipNotify{},
				Now:    func() time.Time { return time.Date(2026, 12, 9, 3, 20, 0, 0, time.UTC) },
			})
			if err != nil {
				t.Fatalf("a policy skip must not return an error: %v", err)
			}
			if rec == nil || fake.calls != 0 || !strings.HasPrefix(rec.Error, c.want) {
				t.Fatalf("record = %+v, want a skip %q", rec, c.want)
			}
			if !ledger.IsPolicySkip(rec.Error) {
				t.Fatalf("%q must be a policy skip", rec.Error)
			}
			for _, p := range []string{"memory/events/" + rec.ID + ".json", "memory/cron-state.json"} {
				if out := runGit(t, root, "ls-tree", "-r", "--name-only", "HEAD", "--", p); strings.TrimSpace(out) != p {
					t.Errorf("%s is not committed at HEAD", p)
				}
			}
			if head, up := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD")), strings.TrimSpace(runGit(t, root, "rev-parse", "@{u}")); head != up {
				t.Errorf("the skip record was not pushed: HEAD=%s upstream=%s", head, up)
			}
			cron, err := ledger.New(root).LoadCron()
			if err != nil {
				t.Fatal(err)
			}
			if e := cron["brew"]; e.ConsecutiveFails != 0 {
				t.Errorf("a policy skip moved the failure streak: %+v", e)
			}
		})
	}
}

// Off Actions a pre-run skip makes no commit: the record and cron entry stay
// on disk (the slot is used up all the same), and a laptop daemon refused on
// every slot does not commit and push once per slot.
func TestPreRunSkipNoCommitOffActions(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "brew", "skill.toml"), "name = \"brew\"\nruntime = \"any\"\nrisk = \"critical\"\nwrite_scope = \"own-memory\"\n")
	mustWrite(t, filepath.Join(root, "skills", "brew", "SKILL.md"), "# brew\nSay hi.\n")
	initRepo(t, root)
	addOrigin(t, root)
	before := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "no"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "brew", Scheduled: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    gitpub.Git{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 12, 9, 3, 20, 0, 0, time.UTC) },
	})
	if err != nil || rec == nil || fake.calls != 0 || !ledger.IsPolicySkip(rec.Error) {
		t.Fatalf("want a policy skip, got %+v, %v", rec, err)
	}
	if after := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD")); after != before {
		t.Fatalf("a skip off Actions committed: HEAD %s -> %s", before, after)
	}
	cron, err := ledger.New(root).LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := cron["brew"]; !ok || e.LastPolicySkip == nil {
		t.Fatalf("the skip must still use up the slot on disk: %+v", e)
	}
}

// A critical skill run by hand without --confirm is refused before omp starts.
// It still returns an error, but cron-state records it like the other pre-run
// skips: no run, no failure, and a skipped display status.
func TestCriticalWithoutConfirmIsASkip(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "brew", "skill.toml"), "name = \"brew\"\nruntime = \"any\"\nrisk = \"critical\"\nwrite_scope = \"own-memory\"\n")
	mustWrite(t, filepath.Join(root, "skills", "brew", "SKILL.md"), "# brew\nSay hi.\n")
	initRepo(t, root)
	addOrigin(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "no"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "brew", NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    gitpub.Git{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 12, 9, 3, 20, 0, 0, time.UTC) },
	})
	if err == nil || rec == nil || fake.calls != 0 || rec.Error != criticalConfirmSkip {
		t.Fatalf("want a refused run with an error, got %+v, %v", rec, err)
	}
	if !ledger.IsPolicySkip(rec.Error) {
		t.Fatalf("%q must be a policy skip", rec.Error)
	}
	if got := ledger.DisplayStatus(rec); got != ledger.StatusSkipped {
		t.Errorf("display status = %q, want %q", got, ledger.StatusSkipped)
	}
	cron, err := ledger.New(root).LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	if e := cron["brew"]; e.TotalRuns != 0 || e.TotalFailures != 0 || e.ConsecutiveFails != 0 || e.LastStatus != "" {
		t.Errorf("a refused run was counted in cron-state: %+v", e)
	}
}
