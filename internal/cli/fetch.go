package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/runner"
	"github.com/aeonfun/aeon-next/internal/setup"
	"github.com/aeonfun/aeon-next/internal/skill"
	"github.com/aeonfun/aeon-next/internal/toolchain"
)

// artifactClient is the Actions artifact API fetch and the unpublished
// re-ingest use; a test seam.
var artifactClient runner.ArtifactClient = gitpub.Git{}

// fetchRepo is the GitHub repository whose Actions artifacts belong to this
// workspace: the job's own on Actions, else the origin remote's.
func fetchRepo(workspace string) string {
	if r := strings.TrimSpace(os.Getenv("GITHUB_REPOSITORY")); r != "" && os.Getenv("GITHUB_ACTIONS") == "true" {
		return r
	}
	if r := gitpub.OriginRepo(workspace); setup.ValidRepoSlug(r) && strings.Contains(gitpub.OriginURL(workspace), "github.com") {
		return r
	}
	return ""
}

func cmdFetch(args []string) int {
	unpublished, id := false, ""
	for _, a := range args {
		switch {
		case a == "--unpublished":
			unpublished = true
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(os.Stderr, "unknown flag %s\n", a)
			return 2
		case id != "":
			fmt.Fprintf(os.Stderr, "unexpected argument %s\nusage: aeon fetch <run-id> | --unpublished\n", a)
			return 2
		default:
			id = a
		}
	}
	if unpublished == (id != "") {
		fmt.Fprintln(os.Stderr, "usage: aeon fetch <run-id> | --unpublished")
		return 2
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	repo := fetchRepo(cfg.WorkspaceDir)
	if repo == "" {
		fmt.Fprintln(os.Stderr, "fetch: no GitHub repository: this workspace has no origin remote on GitHub")
		return 1
	}
	if unpublished {
		return underRunLock(cfg.WorkspaceDir, "fetch", 1, func() int {
			ctx, stop := interruptible()
			defer stop()
			deps := runner.Defaults()
			if !pullBeforeRun(cfg, deps, "fetch") {
				return 1
			}
			ok := ingestUnpublished(ctx, cfg, deps, repo, true)
			// The ingested runs (and any an earlier failed push left pending)
			// are on origin now: settle them rather than wait for a reconcile.
			if _, err := runner.SettlePushed(ctx, cfg, deps); err != nil {
				fmt.Fprintf(os.Stderr, "unpublished: settle published runs: %v\n", err)
				ok = false
			}
			if !ok {
				return 1
			}
			return 0
		})
	}
	rec, err := ledger.New(cfg.WorkspaceDir).Resolve(id)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if _, err := runner.FetchRun(ctx, cfg.WorkspaceDir, artifactClient, repo, rec, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "fetch: %v\n", err)
		return 1
	}
	return 0
}

// ingestUnpublished applies the commits earlier Actions ticks could not push
// (runner.IngestUnpublished) and reports what it did. A failure never stops
// the tick; ok is false when anything failed.
func ingestUnpublished(ctx context.Context, cfg *config.File, deps runner.Deps, repo string, retry bool) (ok bool) {
	if repo == "" {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	logf := func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }
	res, err := runner.IngestUnpublished(ctx, cfg, deps, artifactClient, repo, retry, logf)
	if len(res.Applied) > 0 {
		state := "pushed"
		if !res.Pushed {
			state = "not pushed yet"
		}
		fmt.Fprintf(os.Stderr, "unpublished: applied %d commit(s) from %s, %s\n", res.Commits, strings.Join(res.Applied, ", "), state)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "unpublished: %v\n", err)
		return false
	}
	return true
}

// runDirHint is what logs and trace print when a run's dir is not on this
// machine: one that ran on Actions can be fetched.
func runDirHint(workspace string, rec *ledger.Record) string {
	if rec == nil || rec.ActionsRunID == 0 {
		return ""
	}
	if fi, err := os.Stat(filepath.Join(workspace, ".aeon", rec.ID)); err == nil && fi.IsDir() {
		return ""
	}
	return fmt.Sprintf("this run ran on GitHub Actions (run %d); get its trace and transcript with: aeon fetch %s", rec.ActionsRunID, rec.ID)
}

// cmdToolchain is what the Actions workflow calls around its toolchain
// cache: `key` prints the cache key for the tools the enabled skills declare
// ("" when none does), `stage` installs them into .aeon/toolchain before
// any skill runs, so the cache is saved from a toolchain no skill touched.
func cmdToolchain(args []string) int {
	if len(args) != 1 || (args[0] != "key" && args[0] != "stage") {
		fmt.Fprintln(os.Stderr, "usage: aeon toolchain key|stage")
		return 2
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	names, err := toolchainNames(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if args[0] == "key" {
		fmt.Println(toolchain.Key(names))
		return 0
	}
	if len(names) == 0 {
		fmt.Println("no enabled skill declares a toolchain")
		return 0
	}
	ctx, stop := interruptible()
	defer stop()
	res := toolchain.EnsureNamed(ctx, names, filepath.Join(cfg.WorkspaceDir, ".aeon", "toolchain", "bin"),
		func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) })
	fmt.Println(toolchain.Describe(res))
	return 0
}

// toolchainNames is every tool the enabled skills that can run here declare.
func toolchainNames(cfg *config.File) ([]string, error) {
	list, err := skill.List(cfg.WorkspaceDir, cfg)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, s := range list {
		if !s.Enabled || (s.Runtime == "local" && runner.Executor() == "actions") || (s.Runtime == "actions" && runner.Executor() == "local") {
			continue
		}
		names = append(names, s.Manifest.Toolchain...)
	}
	return names, nil
}
