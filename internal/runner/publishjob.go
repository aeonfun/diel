package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/gitpub"
	"github.com/aeonfun/diel/internal/gitsafe"
	"github.com/aeonfun/diel/internal/outbound"
	"github.com/aeonfun/diel/internal/providerpause"
	"github.com/aeonfun/diel/internal/statesync"
)

// PublishEnv set to PublishDefer on Actions makes the engine commit and never
// push. The workflow sets it in the job where skills run, whose token can only
// read: the commits leave that job as a git bundle, and the publish job, which
// runs no skill, vets and pushes them (PublishBundle).
const (
	PublishEnv   = "DIEL_PUBLISH"
	PublishDefer = "defer"
)

// ErrPublishDeferred is what a push returns in a deferred publish.
var ErrPublishDeferred = errors.New("push deferred to the workflow's publish job")

// PublishDeferred reports whether this process leaves its pushes to the
// publish job: on Actions with DIEL_PUBLISH=defer.
func PublishDeferred() bool {
	return onActions() && strings.TrimSpace(os.Getenv(PublishEnv)) == PublishDefer
}

// MaxPublishBundle is the largest bundle PublishBundle takes. A tick commits
// memory and output files; a bundle past this is not one.
const MaxPublishBundle = 256 << 20

// runJobMayPublish vets the paths of the run job's bundle: what a tick
// publishes (tickMayPublish), plus the engine's own bookkeeping in the run job
// (outbound decisions from card taps, sync conflict backups). Never diel.toml,
// skills/, scripts/, soul/, the instructions, .github/, a path outside the
// workspace, a symlink or a submodule.
func runJobMayPublish(cfg *config.File) gitpub.BundleCheck {
	return mayPublish(cfg, append(outbound.Paths(), "memory/conflicts"))
}

// PublishBundle is the publish job's half of a deferred tick: it replays the
// commits of the run job's bundle onto this checkout, dropping each commit
// that changes a path the run job may not publish (runJobMayPublish), puts
// back the engine-owned state a skill could have edited (keepEngineState),
// then pushes and settles the published records. It returns how many commits
// landed, and an error naming the refused commits after pushing the rest, so
// the job still alerts. It runs no skill and executes nothing from the
// bundle; a bundle that fails as a whole leaves the branch as it was.
func PublishBundle(ctx context.Context, cfg *config.File, deps Deps, bundle string) (int, error) {
	deps = deps.withDefaults().withChannels(cfg)
	if PublishDeferred() {
		return 0, fmt.Errorf("publish: %s=%s is set, so this job cannot push", PublishEnv, PublishDefer)
	}
	fi, err := os.Lstat(bundle)
	if err != nil {
		return 0, fmt.Errorf("publish: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return 0, fmt.Errorf("publish: %s is not a regular file", bundle)
	}
	if fi.Size() > MaxPublishBundle {
		return 0, fmt.Errorf("publish: refused: the bundle is %d bytes, over the %d byte limit", fi.Size(), MaxPublishBundle)
	}
	applier, ok := deps.Git.(BundleApplier)
	if !ok {
		return 0, fmt.Errorf("publish: this publisher cannot apply a bundle")
	}
	before, _ := gitHead(cfg.WorkspaceDir)
	r := &statesync.Resolver{Now: deps.Now}
	res, err := applier.ApplyBundle(cfg.WorkspaceDir, bundle, r.Resolve, runJobMayPublish(cfg))
	settleSyncConflicts(ctx, cfg, deps, r, "publish")
	if err != nil {
		return 0, fmt.Errorf("publish: %w", err)
	}
	refused := res.RefusedError()
	if refused != nil {
		refused = fmt.Errorf("publish: %w", refused)
	}
	n := res.Applied
	if n == 0 {
		return 0, refused
	}
	if before != "" {
		if err := keepEngineState(cfg, deps, before); err != nil {
			return 0, errors.Join(fmt.Errorf("publish: keep engine state: %w", err), refused)
		}
	}
	if err := PushWorkspace(ctx, cfg, deps); err != nil {
		return n, errors.Join(fmt.Errorf("publish: push: %w", err), refused)
	}
	if _, err := SettlePushed(ctx, cfg, deps); err != nil {
		fmt.Fprintf(os.Stderr, "publish: pushed, but settling the published runs failed (the next tick retries): %v\n", err)
	}
	return n, refused
}

// keepEngineState puts back the engine-owned state files a bundle changed in
// a way the engine never would, so a skill cannot lift the limits that bind
// it by editing them: grant usage counters only go up from what the branch
// held (max_daily_actions cannot be reset), a provider pause the branch held
// stays until it expires, and cron-state.json (with the ranking derived from
// it) is rebuilt from the run records, so a failure streak, a circuit
// breaker pause or a last-run time cannot be edited by hand. The rest of the
// shared bookkeeping stays skill-writable (see docs/actions.md).
func keepEngineState(cfg *config.File, deps Deps, before string) error {
	ws := cfg.WorkspaceDir
	changed := func(rel string) bool {
		return exec.Command("git", gitsafe.With("-C", ws, "diff", "--quiet", before, "HEAD", "--", rel)...).Run() != nil
	}
	old := func(rel string) []byte {
		b, err := exec.Command("git", gitsafe.With("-C", ws, "show", before+":./"+rel)...).Output()
		if err != nil {
			return nil
		}
		return b
	}
	var paths []string
	if rel := config.GrantUsageFile; changed(rel) {
		cur, _ := os.ReadFile(filepath.Join(ws, rel))
		if err := config.MergeDailyUsage(ws, old(rel), old(rel), cur); err != nil {
			return err
		}
		paths = append(paths, rel)
	}
	if rel := providerpause.File; changed(rel) {
		cur, _ := os.ReadFile(filepath.Join(ws, rel))
		if err := providerpause.Merge(ws, cur, old(rel), deps.Now()); err != nil {
			return err
		}
		paths = append(paths, rel)
	}
	if rel := "memory/cron-state.json"; changed(rel) || changed("memory/skill-health/ranking.json") {
		if err := statesync.Resolve(ws, []string{rel}); err != nil {
			return err
		}
		paths = append(paths, rel, "memory/skill-health")
	}
	if len(paths) == 0 {
		return nil
	}
	_, err := deps.Git.Commit(ws, paths, "diel: keep engine-owned state")
	return err
}

// gitHead is the checkout's HEAD commit.
func gitHead(ws string) (string, error) {
	b, err := exec.Command("git", gitsafe.With("-C", ws, "rev-parse", "HEAD")...).Output()
	return strings.TrimSpace(string(b)), err
}
