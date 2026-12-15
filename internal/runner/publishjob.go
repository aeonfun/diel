package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/gitpub"
	"github.com/aeonfun/diel/internal/outbound"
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
// commits of the run job's bundle onto this checkout, refusing the whole
// bundle when any commit changes a path the run job may not publish
// (runJobMayPublish), then pushes and settles the published records. It
// returns how many commits landed. It runs no skill and executes nothing from
// the bundle; a refused bundle leaves the branch as it was.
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
	r := &statesync.Resolver{Now: deps.Now}
	n, err := applier.ApplyBundle(cfg.WorkspaceDir, bundle, r.Resolve, runJobMayPublish(cfg))
	settleSyncConflicts(ctx, cfg, deps, r, "publish")
	if err != nil {
		return 0, fmt.Errorf("publish: %w", err)
	}
	if n == 0 {
		return 0, nil
	}
	if err := PushWorkspace(ctx, cfg, deps); err != nil {
		return n, fmt.Errorf("publish: push: %w", err)
	}
	if _, err := SettlePushed(ctx, cfg, deps); err != nil {
		fmt.Fprintf(os.Stderr, "publish: pushed, but settling the published runs failed (the next tick retries): %v\n", err)
	}
	return n, nil
}
