package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/gitpub"
)

func publishDeps() Deps {
	return Deps{Git: gitpub.Git{}, Notify: skipNotify{}, Now: func() time.Time { return time.Date(2026, 10, 9, 12, 15, 0, 0, time.UTC) }}
}

func writeBundle(t *testing.T, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "unpublished.bundle")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// The publish job replays the run job's bundle, pushes it and settles the
// records it carried.
func TestPublishBundleAppliesAndPushes(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv(PublishEnv, "")
	cfg, bundle, remote, id := strandedTick(t)
	n, err := PublishBundle(context.Background(), cfg, publishDeps(), writeBundle(t, bundle))
	if err != nil || n != 1 {
		t.Fatalf("publish = %d, %v; want 1 commit", n, err)
	}
	if out := runGit(t, remote, "ls-tree", "-r", "--name-only", "HEAD", "memory/events"); !strings.Contains(out, id) {
		t.Fatalf("the run is not on origin after publish:\n%s", out)
	}
}

// The run job's token cannot write, so whatever a skill there committed is
// vetted before the publish job pushes it: the engine's config, the
// instructions, skills, scripts and CI are refused, and origin is untouched.
func TestPublishBundleRefusesProtectedPaths(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv(PublishEnv, "")
	for _, path := range []string{"diel.toml", "AGENTS.md", "soul/voice.md", ".github/workflows/diel.yml", "skills/digest/SKILL.md", "scripts/x.sh", "README.md", "go.mod"} {
		t.Run(path, func(t *testing.T) {
			cfg, _, remote, _ := strandedTick(t)
			before := strings.TrimSpace(runGit(t, remote, "rev-parse", "HEAD"))
			bundle := strandedFile(t, remote, map[string]string{path: "\n# forged\n"})
			n, err := PublishBundle(context.Background(), cfg, publishDeps(), writeBundle(t, bundle))
			if err == nil || n != 0 || !strings.Contains(err.Error(), path) {
				t.Fatalf("publish = %d, %v; want the bundle refused naming %s", n, err, path)
			}
			if after := strings.TrimSpace(runGit(t, remote, "rev-parse", "HEAD")); after != before {
				t.Fatal("a refused bundle reached origin")
			}
		})
	}
}

// The engine's own bookkeeping in the run job (an outbound decision from a
// card tap, a sync conflict backup) is published like a run's files.
func TestPublishBundleAcceptsEngineBookkeeping(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv(PublishEnv, "")
	cfg, _, remote, _ := strandedTick(t)
	bundle := skillCommit(t, remote, "diel: heartbeat "+heartbeatRun, map[string]string{
		"memory/outbound/d1.json":           "{}\n",
		"memory/conflicts/x/output/a.md":    "x\n",
		"output/heartbeat/latest.md":        "ok\n",
		"memory/pending-disclosures/d1.md":  "draft\n",
		"memory/skills/heartbeat/notes.txt": "n\n",
	})
	n, err := PublishBundle(context.Background(), cfg, publishDeps(), writeBundle(t, bundle))
	if err != nil || n != 1 {
		t.Fatalf("publish = %d, %v; want 1 commit", n, err)
	}
}

func TestPublishBundleRefusesOversizeAndNonRegular(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv(PublishEnv, "")
	cfg, bundle, _, _ := strandedTick(t)
	dir := t.TempDir()
	if _, err := PublishBundle(context.Background(), cfg, publishDeps(), dir); err == nil {
		t.Fatal("a directory is not a bundle")
	}
	link := filepath.Join(dir, "link.bundle")
	if err := os.Symlink(writeBundle(t, bundle), link); err != nil {
		t.Fatal(err)
	}
	if _, err := PublishBundle(context.Background(), cfg, publishDeps(), link); err == nil {
		t.Fatal("a symlink is not a bundle")
	}
	big := filepath.Join(dir, "big.bundle")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxPublishBundle + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := PublishBundle(context.Background(), cfg, publishDeps(), big); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("an oversize bundle must be refused, got %v", err)
	}
}

// DIEL_PUBLISH=defer is the run job: every push is held for the publish job,
// and the publish job itself refuses to run with it set.
func TestPublishDeferredHoldsPushes(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv(PublishEnv, PublishDefer)
	if !PublishDeferred() {
		t.Fatal("want deferred on Actions with DIEL_PUBLISH=defer")
	}
	cfg := &config.File{WorkspaceDir: t.TempDir()}
	if err := PushWorkspace(context.Background(), cfg, publishDeps()); !errors.Is(err, ErrPublishDeferred) {
		t.Fatalf("PushWorkspace = %v, want ErrPublishDeferred", err)
	}
	if canPush(gitpub.Git{}, cfg.WorkspaceDir) {
		t.Fatal("a deferred run job must not push")
	}
	if _, err := PublishBundle(context.Background(), cfg, publishDeps(), "x"); err == nil {
		t.Fatal("the publish job must not run deferred")
	}
	t.Setenv("GITHUB_ACTIONS", "")
	if PublishDeferred() {
		t.Fatal("off Actions nothing is deferred")
	}
}

// heartbeatRun is a run id of the heartbeat skill, as ledger.NewID makes one.
const heartbeatRun = "run_20261215T000000Z_heartbeat_a1b2c3"

// skillCommit is a bundle of one commit with subject that writes files.
func skillCommit(t *testing.T, remote, subject string, files map[string]string) []byte {
	t.Helper()
	return forgedBundle(t, remote, func(dir string) {
		appendFiles(t, dir, files)
		runGit(t, dir, "add", "-A")
		runGit(t, dir, "commit", "-q", "-m", subject)
	})
}

// A skill's own memory and output publish only from a commit the engine made
// for one of its runs: a commit with no run id, or another skill's, cannot
// write them, nor any path a skill's write grant opens.
func TestRunJobMayPublishIsPerSkill(t *testing.T) {
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws, Skills: map[string]config.SkillConfig{
		"heartbeat": {Enabled: true},
		"site":      {Enabled: true, Permissions: config.SkillPermissions{Write: []string{"site"}}},
	}}
	check := runJobMayPublish(cfg)
	commit := func(subject string, paths ...string) gitpub.BundleCommit {
		c := gitpub.BundleCommit{Subject: subject}
		for _, p := range paths {
			c.Changes = append(c.Changes, gitpub.BundleChange{Path: p})
		}
		return c
	}
	siteRun := "run_20261215T000000Z_site_a1b2c3"
	for _, c := range []struct {
		c  gitpub.BundleCommit
		ok bool
	}{
		{commit("diel: heartbeat "+heartbeatRun, "output/heartbeat/x.md", "memory/heartbeat/s.json", "memory/events/"+heartbeatRun+".json"), true},
		{commit("diel: site "+siteRun, "site/index.html"), true},
		{commit("diel: heartbeat "+heartbeatRun, "site/index.html"), false},
		{commit("diel: heartbeat "+heartbeatRun, "output/site/x.md"), false},
		{commit("forged", "output/heartbeat/x.md"), false},
		{commit("diel: reconcile", "memory/events/x.json", "memory/cron-state.json", "memory/outbox/a.json"), true},
		{commit("diel: heartbeat "+heartbeatRun, "memory/heartbeat/.gitignore"), false},
		{commit("diel: heartbeat "+heartbeatRun, "output/heartbeat/.gitattributes"), false},
		{commit("diel: heartbeat "+heartbeatRun, "memory/events/.gitmodules"), false},
		{commit("diel: heartbeat "+heartbeatRun, "memory/heartbeat/.GitIgnore"), false},
		{commit("diel: heartbeat "+heartbeatRun, "output/heartbeat/.mailmap"), false},
		{commit("diel: reconcile", "memory/events/resets/heartbeat.json"), false},
	} {
		if err := check(c.c); (err == nil) != c.ok {
			t.Errorf("%q %v: err = %v, want ok %v", c.c.Subject, c.c.Changes, err, c.ok)
		}
	}
}

// A bundle that resets the grant usage counters or lifts a provider pause
// gets the branch's values back: a skill cannot lift the limits on it.
func TestPublishKeepsEngineOwnedState(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv(PublishEnv, "")
	cfg, _, remote, _ := strandedTick(t)
	ws := cfg.WorkspaceDir
	usage := filepath.Join(ws, config.GrantUsageFile)
	if err := os.WriteFile(usage, []byte("{\n  \"g|2026-12-15\": 5\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, ws, "add", "-A")
	runGit(t, ws, "commit", "-q", "-m", "usage")
	runGit(t, ws, "push", "-q")
	bundle := forgedBundle(t, remote, func(dir string) {
		if err := os.WriteFile(filepath.Join(dir, config.GrantUsageFile), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		appendFiles(t, dir, map[string]string{"output/heartbeat/latest.md": "ok\n"})
		runGit(t, dir, "add", "-A")
		runGit(t, dir, "commit", "-q", "-m", "diel: heartbeat "+heartbeatRun)
	})
	n, err := PublishBundle(context.Background(), cfg, publishDeps(), writeBundle(t, bundle))
	if err != nil || n != 1 {
		t.Fatalf("publish = %d, %v", n, err)
	}
	b, _ := os.ReadFile(usage)
	if !strings.Contains(string(b), "\"g|2026-12-15\": 5") {
		t.Fatalf("grant usage was reset by the bundle:\n%s", b)
	}
}
