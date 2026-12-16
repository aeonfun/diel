package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/diel/internal/channels"
	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/gitpub"
	"github.com/aeonfun/diel/internal/langfuse"
	"github.com/aeonfun/diel/internal/ledger"
	"github.com/aeonfun/diel/internal/scope"
	"github.com/aeonfun/diel/internal/statesync"
	"github.com/aeonfun/diel/internal/update"
)

// UnpublishedPrefix names the artifact an Actions tick uploads when it could
// not push its commits: unpublished-<run id>, holding UnpublishedBundle (the
// commits, `git bundle create ... HEAD --not @{u}`) and a plain copy of
// memory/ and output/ for a person to read.
const (
	UnpublishedPrefix = "unpublished-"
	UnpublishedBundle = "unpublished.bundle"
)

// ingestedFile records the unpublished artifacts already applied, so one
// whose delete was refused (github.token has no actions: write) is not
// applied again every tick until it expires, and those that would not apply,
// so a tick neither retries nor re-alerts them.
var ingestedFile = filepath.Join("memory", "unpublished-ingested.json")

// ingestedKeep is how long an artifact's name is remembered: past the
// artifact's own retention.
const ingestedKeep = 30 * 24 * time.Hour

type ingestState struct {
	Applied map[string]time.Time `json:"applied"`
	Failed  map[string]time.Time `json:"failed,omitempty"`
}

// ArtifactClient reads and removes a repository's Actions artifacts.
// gitpub.Git implements it over the REST API.
type ArtifactClient interface {
	ListArtifacts(ctx context.Context, repo, name string) ([]gitpub.Artifact, error)
	DownloadArtifact(ctx context.Context, repo string, id int64) ([]byte, error)
	ArtifactRun(ctx context.Context, repo string, runID int64) (gitpub.RunProvenance, error)
	DefaultBranch(ctx context.Context, repo string) (string, error)
	DeleteArtifact(ctx context.Context, repo string, id int64) error
}

// BundleApplier replays a bundle's commits onto the checkout (gitpub.Git).
type BundleApplier interface {
	ApplyBundle(workspace, bundle string, resolve gitpub.ConflictResolver, check gitpub.BundleCheck) (gitpub.BundleResult, error)
}

// IngestResult is what one IngestUnpublished pass did.
type IngestResult struct {
	Applied []string // artifacts whose commits now are on this branch
	Commits int
	Failed  []string // artifacts whose commits would not apply
	Refused []string // applied artifacts with commits a check refused and dropped
	Skipped []string // artifacts with nothing to apply (no bundle: an older workflow)
	Pushed  bool
}

// IngestUnpublished applies the commits earlier Actions ticks of repo could
// not push (their unpublished-* artifacts), oldest first, onto this checkout,
// settling conflicts with the statesync.Resolver a sync uses, then pushes and deletes
// the applied artifacts. A bundle that will not apply is alerted once (Error)
// and left for a person; a tick does not try it again, retry (`diel fetch
// --unpublished`) does. A download that fails is tried again next time.
// Artifacts of the current Actions run are never read.
func IngestUnpublished(ctx context.Context, cfg *config.File, deps Deps, client ArtifactClient, repo string, retry bool, logf func(string, ...any)) (IngestResult, error) {
	deps = deps.withDefaults().withChannels(cfg)
	if logf == nil {
		logf = func(string, ...any) {}
	}
	var res IngestResult
	applier, ok := deps.Git.(BundleApplier)
	if !ok {
		return res, nil
	}
	arts, err := client.ListArtifacts(ctx, repo, UnpublishedPrefix+"*")
	if err != nil {
		return res, err
	}
	sort.Slice(arts, func(i, j int) bool { return arts[i].CreatedAt.Before(arts[j].CreatedAt) })
	self, _ := actionsRun()
	st, err := loadIngested(cfg.WorkspaceDir)
	if err != nil {
		return res, err
	}
	changed := false
	var applied []gitpub.Artifact
	var errs []error
	// The default branch is looked up once per pass, on the first artifact
	// that needs it; a failed lookup leaves every artifact for the next pass.
	var defaultBranch string
	var branchErr error
	branchLooked := false
	for _, a := range arts {
		if self != 0 && a.WorkflowRun.ID == self {
			continue
		}
		if _, seen := st.Applied[a.Name]; seen {
			_ = client.DeleteArtifact(ctx, repo, a.ID)
			continue
		}
		if _, failed := st.Failed[a.Name]; failed && !retry {
			continue
		}
		if !branchLooked {
			branchLooked = true
			defaultBranch, branchErr = client.DefaultBranch(ctx, repo)
		}
		var err error
		if branchErr != nil {
			err = &lookupError{branchErr}
		} else {
			err = refusedUnlessTick(ctx, client, repo, defaultBranch, a)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.Name, err))
			var lookup *lookupError
			if !errors.As(err, &lookup) {
				res.Failed = append(res.Failed, a.Name)
				changed = recordIngestFailure(ctx, cfg, deps, &st, a, err) || changed
			}
			continue
		}
		bundle, cleanup, err := downloadBundle(ctx, client, repo, a)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.Name, err))
			continue
		}
		if bundle == "" {
			res.Skipped = append(res.Skipped, a.Name)
			logf("unpublished: %s holds no bundle (made by an older workflow); its files stay in the artifact", a.Name)
			continue
		}
		// The same resolver as `diel sync`: derived rollups rebuilt, JSON
		// state merged, anything else kept as main's version with the
		// bundle's side saved under memory/conflicts/, so one file both sides
		// changed (an output/<skill>/latest.md) never fails the bundle.
		r := &statesync.Resolver{Now: deps.Now}
		br, err := applier.ApplyBundle(cfg.WorkspaceDir, bundle, r.Resolve, tickMayPublish(cfg))
		cleanup()
		settleSyncConflicts(ctx, cfg, deps, r, "ingest of "+a.Name)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.Name, err))
			res.Failed = append(res.Failed, a.Name)
			changed = recordIngestFailure(ctx, cfg, deps, &st, a, err) || changed
			continue
		}
		n := br.Applied
		if rerr := br.RefusedError(); rerr != nil {
			// The refused commits are dropped and alerted once; the rest of
			// the artifact landed, so it counts as applied and is not retried.
			errs = append(errs, fmt.Errorf("%s: %w", a.Name, rerr))
			res.Refused = append(res.Refused, a.Name)
			alertIngest(ctx, cfg, deps, a, &refusedError{rerr.Error()})
		}
		logf("unpublished: applied %s (%d commit(s))", a.Name, n)
		delete(st.Failed, a.Name)
		st.Applied[a.Name] = deps.Now()
		changed = true
		res.Applied = append(res.Applied, a.Name)
		res.Commits += n
		applied = append(applied, a)
	}
	if !changed {
		return res, errors.Join(errs...)
	}
	msg := "diel: ingest " + strings.Join(res.Applied, ", ")
	if len(res.Applied) == 0 {
		msg = "diel: unpublished " + strings.Join(res.Failed, ", ") + " did not apply"
	}
	if err := saveIngested(cfg.WorkspaceDir, st, deps.Now()); err != nil {
		return res, errors.Join(append(errs, err)...)
	}
	if _, err := deps.Git.Commit(cfg.WorkspaceDir, []string{ingestedFile}, msg); err != nil {
		return res, errors.Join(append(errs, err)...)
	}
	if len(applied) == 0 || !canPush(deps.Git, cfg.WorkspaceDir) {
		return res, errors.Join(errs...)
	}
	if err := publishPush(ctx, cfg, deps); err != nil {
		// The applied commits stay on this checkout; an Actions tick bundles
		// them again with its own.
		return res, errors.Join(append(errs, fmt.Errorf("push: %w", err))...)
	}
	res.Pushed = true
	for _, a := range applied {
		if err := client.DeleteArtifact(ctx, repo, a.ID); err != nil {
			logf("unpublished: %s applied but not deleted (%v); it is skipped from now on and expires on its own", a.Name, err)
		}
	}
	return res, errors.Join(errs...)
}

// recordIngestFailure remembers a failed artifact and alerts it, once. It
// reports whether the state changed.
func recordIngestFailure(ctx context.Context, cfg *config.File, deps Deps, st *ingestState, a gitpub.Artifact, err error) bool {
	if _, failed := st.Failed[a.Name]; failed {
		return false
	}
	alertIngest(ctx, cfg, deps, a, err)
	st.Failed[a.Name] = deps.Now()
	return true
}

// refusedError is an unpublished artifact Diel will not apply because of
// where it came from or what it changes, not because it failed to replay.
type refusedError struct{ reason string }

func (e *refusedError) Error() string { return "refused: " + e.reason }

// lookupError is a provenance lookup that did not answer; the artifact is
// judged on the next pass, not recorded as refused.
type lookupError struct{ err error }

func (e *lookupError) Error() string { return e.err.Error() }
func (e *lookupError) Unwrap() error { return e.err }

// instanceWorkflow is the workflow file that uploads unpublished-* artifacts.
const instanceWorkflow = ".github/workflows/diel.yml"

// tickEvents are the events whose runs of instanceWorkflow tick the
// scheduler. The issue events are reactive runs: they run the default
// branch's workflow and publish like a tick, and the branch, path and repo
// checks pin them as tightly. A pull request run (pull_request or
// pull_request_target) can upload an artifact by the same name but runs code
// the instance did not publish, so it is never one.
var tickEvents = map[string]bool{
	"schedule": true, "workflow_dispatch": true, "repository_dispatch": true,
	"issues": true, "issue_comment": true,
}

// refusedUnlessTick checks that artifact a was uploaded by a tick of the
// instance workflow: on defaultBranch of repo, not a fork, from a scheduler
// event. It returns a *refusedError for an artifact that was not, a
// *lookupError when the producing run could not be read, and nil otherwise.
func refusedUnlessTick(ctx context.Context, client ArtifactClient, repo, defaultBranch string, a gitpub.Artifact) error {
	if a.WorkflowRun.ID == 0 {
		return &refusedError{"the artifact names no workflow run that made it"}
	}
	p, err := client.ArtifactRun(ctx, repo, a.WorkflowRun.ID)
	if err != nil {
		return &lookupError{err}
	}
	path, _, _ := strings.Cut(p.Path, "@")
	switch {
	case path != instanceWorkflow:
		return &refusedError{fmt.Sprintf("made by workflow %q, not %s", p.Path, instanceWorkflow)}
	case !tickEvents[p.Event]:
		return &refusedError{fmt.Sprintf("made by a %q run, not a tick", p.Event)}
	case defaultBranch == "" || p.HeadBranch != defaultBranch:
		return &refusedError{fmt.Sprintf("made on branch %q, not the default branch %q", p.HeadBranch, defaultBranch)}
	case !strings.EqualFold(p.HeadRepo, repo) || !strings.EqualFold(p.Repo, repo):
		return &refusedError{fmt.Sprintf("made by a run of %q from %q, not %s", p.Repo, p.HeadRepo, repo)}
	}
	return nil
}

// tickMayPublish vets each commit of an unpublished bundle against what a
// tick publishes (mayPublish).
func tickMayPublish(cfg *config.File) gitpub.BundleCheck {
	return mayPublish(cfg, nil)
}

// mayPublish vets each commit of a bundle against what the engine commits on
// a tick, with extra paths allowed besides. Every commit may change the
// engine's shared bookkeeping (sharedPublishPaths: event records, logs, the
// outbox, cron and usage state, ...). Only a commit the engine made for a run
// (its subject names the run id, as "diel: <skill> <run id>" does) may change
// that skill's own memory, output and permissions.write paths, and only that
// skill's: one skill's commit cannot write another skill's files, nor any
// path another skill's write grant opens. Never diel.toml, the instructions,
// soul/, skills/, scripts/ (scope.IsMutation), CI, a .git* control file
// (.gitignore, .gitattributes, .gitmodules, ... at any depth) or .mailmap, a
// path outside the workspace, a symlink or a submodule: a tick commits plain
// files.
func mayPublish(cfg *config.File, extra []string) gitpub.BundleCheck {
	names := map[string]bool{}
	for name := range cfg.Skills {
		names[name] = true
	}
	if ents, err := os.ReadDir(filepath.Join(cfg.WorkspaceDir, "skills")); err == nil {
		for _, e := range ents {
			if e.IsDir() {
				names[e.Name()] = true
			}
		}
	}
	shared := append([]string{ingestedFile, update.NoticeFile, "memory/events", ImproveInboxDir}, extra...)
	for _, p := range sharedPublishPaths("") {
		if filepath.Base(p) == ".json" {
			continue // the per-run event file; memory/events as a whole is allowed above
		}
		shared = append(shared, filepath.ToSlash(p))
	}
	return func(c gitpub.BundleCommit) error {
		allowed := shared
		for _, sk := range commitSkills(c.Subject) {
			if names[sk] {
				for _, p := range skillOwnPaths(cfg, sk) {
					allowed = append(allowed, filepath.ToSlash(p))
				}
			}
		}
		var bad []string
		for _, ch := range c.Changes {
			p := ch.Path
			switch {
			case ch.Outside:
				bad = append(bad, fmt.Sprintf("%q (outside the workspace)", p))
			case ch.Link:
				bad = append(bad, fmt.Sprintf("%q (a symlink or submodule)", p))
			case gitControlPath(p):
				bad = append(bad, fmt.Sprintf("%q (a git control file)", p))
			case scope.Covers(p, []string{circuitResetsDir}):
				bad = append(bad, fmt.Sprintf("%q (a circuit reset, which only the operator records)", p))
			case p == OpenedPRsFile:
				bad = append(bad, fmt.Sprintf("%q (the pull requests the prs job opened, which only that job records)", p))
			case proposalRun(p) != "" && !slices.Contains(commitRuns(c.Subject), proposalRun(p)):
				bad = append(bad, fmt.Sprintf("%q (the pull request request of a run this commit does not name)", p))
			case scope.IsMutation(p) || !scope.Covers(p, allowed):
				bad = append(bad, strconv.Quote(p))
			}
		}
		if len(bad) > 0 {
			return &refusedError{"changes " + strings.Join(bad, ", ") + ", which a tick does not publish from this commit"}
		}
		return nil
	}
}

// circuitResetsDir holds the circuit breaker resets `diel circuit reset`
// records (ledger.Store.ResetsDir); only the operator writes them, never a
// tick.
const circuitResetsDir = "memory/events/resets"

// commitRuns are the run ids an engine commit subject names
// (ledger.NewID: run_<time>_<skill>_<hex>).
func commitRuns(subject string) []string {
	var out []string
	for _, f := range strings.Fields(subject) {
		id := strings.Trim(f, ",.;:()[]")
		if _, ok := ledger.SkillFromID(id); ok && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// proposalRun is the run a staged pull request's request file
// (memory/proposals/<run>/request.json) is for, "" for any other path. Only a
// commit naming that run may change it: the staged files beside it are bound
// to it by their sha256.
func proposalRun(p string) string {
	rest, ok := strings.CutPrefix(p, "memory/proposals/")
	if !ok {
		return ""
	}
	run, file, _ := strings.Cut(rest, "/")
	if file != PRRequestFile {
		return ""
	}
	return run
}

// commitSkills are the skills an engine commit subject names by run id
// (ledger.NewID: run_<time>_<skill>_<hex>).
func commitSkills(subject string) []string {
	var out []string
	for _, f := range strings.Fields(subject) {
		if sk, ok := ledger.SkillFromID(strings.Trim(f, ",.;:()[]")); ok && !slices.Contains(out, sk) {
			out = append(out, sk)
		}
	}
	return out
}

// gitControlPath reports whether any part of p is a file or directory git
// itself reads (.git, .gitignore, .gitattributes, .gitmodules, .github, any
// name starting .git, in any case) or .mailmap. A nested .gitignore would
// make the engine's own `git add` skip files silently; a .gitattributes can
// set filters and merge drivers on the operator's clones.
func gitControlPath(p string) bool {
	for _, part := range strings.Split(p, "/") {
		l := strings.ToLower(part)
		if strings.HasPrefix(l, ".git") || l == ".mailmap" {
			return true
		}
	}
	return false
}

// downloadBundle fetches one unpublished artifact and unpacks its bundle into
// a temp dir that cleanup removes. bundle is "" when the artifact has none.
func downloadBundle(ctx context.Context, client ArtifactClient, repo string, a gitpub.Artifact) (bundle string, cleanup func(), err error) {
	zip, err := client.DownloadArtifact(ctx, repo, a.ID)
	if err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp("", "diel-unpublished-")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { _ = os.RemoveAll(dir) }
	files, err := gitpub.ExtractZip(zip, dir, func(name string) bool { return name == UnpublishedBundle })
	if err != nil || len(files) == 0 {
		cleanup()
		return "", nil, err
	}
	return filepath.Join(dir, UnpublishedBundle), cleanup, nil
}

// alertIngest tells the operator an unpublished artifact's commits would not
// apply. Queued once per artifact, like a tick alert.
func alertIngest(ctx context.Context, cfg *config.File, deps Deps, a gitpub.Artifact, err error) {
	now := deps.Now()
	want := cfg.FindGrant(config.GrantWant{Cap: "sends_notifications", Runtime: Executor()}, now)
	tg := cfg.Channels.Telegram.Enabled && want != ""
	sl := cfg.Channels.Slack.Enabled && want != ""
	if !tg && !sl {
		return
	}
	title := "unpublished work did not apply"
	body := fmt.Sprintf("An Actions tick could not push its commits, and they did not apply on the next one: %v. The commits and a plain copy of memory/ and output/ are in the artifact %s (kept 7 days). Retry from a checkout with `diel fetch --unpublished`, or by hand: download the artifact and, in an up-to-date checkout of the default branch, run `git fetch <dir>/unpublished.bundle HEAD` then `git cherry-pick HEAD..FETCH_HEAD` (this replays the tick's commits on top, so a plain push publishes them; no force push), settle any conflict and push.", err, a.Name)
	var refused *refusedError
	if errors.As(err, &refused) {
		title = "unpublished artifact refused"
		body = fmt.Sprintf("The artifact %s was not applied (%v). Only an artifact from a tick of %s on the default branch that changes paths a tick publishes is applied. If this artifact is not from a tick of yours, someone with Actions access to this repository made it.", a.Name, err, instanceWorkflow)
	}
	queueTickAlert(ctx, cfg, deps, channels.OutboxItem{
		RunID:     "ingest-" + a.Name,
		Skill:     "scheduler",
		Title:     withInstance(cfg, title),
		Body:      body,
		Telegram:  tg,
		Slack:     sl,
		Severity:  channels.Error,
		ThreadKey: "unpublished",
	}, want, now)
}

func loadIngested(workspace string) (ingestState, error) {
	st := ingestState{Applied: map[string]time.Time{}, Failed: map[string]time.Time{}}
	raw, err := os.ReadFile(filepath.Join(workspace, ingestedFile))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, fmt.Errorf("%s: %w", ingestedFile, err)
	}
	if st.Applied == nil {
		st.Applied = map[string]time.Time{}
	}
	if st.Failed == nil {
		st.Failed = map[string]time.Time{}
	}
	return st, nil
}

func saveIngested(workspace string, st ingestState, now time.Time) error {
	for _, m := range []map[string]time.Time{st.Applied, st.Failed} {
		for k, at := range m {
			if now.Sub(at) > ingestedKeep {
				delete(m, k)
			}
		}
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return ledger.WriteFileAtomic(filepath.Join(workspace, ingestedFile), append(raw, '\n'), 0o644)
}

// canPush reports whether a publish should push. Off Actions it always
// tries (a failure is the record's push error); on Actions a checkout with no
// upstream, a pull request's detached merge ref, has nowhere to push to, and
// a deferred publish (PublishDeferred) leaves every push to the publish job.
func canPush(g gitpub.Publisher, workspace string) bool {
	if !onActions() {
		return true
	}
	if PublishDeferred() {
		return false
	}
	if u, ok := g.(gitpub.Upstream); ok {
		return u.HasUpstream(workspace)
	}
	return true
}

// settlePublished marks published a pending record whose run commit has since
// reached origin: its push failed (or was left to the workflow) but a later
// push carried it, which a pull now shows as its event file on the upstream
// branch. A result that no longer matches its hash stays pending for the
// tamper check that follows. It returns how many records it settled.
func settlePublished(cfg *config.File, store *ledger.Store, g gitpub.Publisher) int {
	u, ok := g.(gitpub.Upstream)
	if !ok {
		return 0
	}
	recs, err := store.List()
	if err != nil {
		return 0
	}
	n := 0
	for _, rec := range recs {
		if rec.Publish != ledger.PublishPending || rec.CommitSHA == "" || runInFlight(rec) {
			continue
		}
		if !u.OnUpstream(cfg.WorkspaceDir, filepath.Join("memory", "events", rec.ID+".json")) {
			continue
		}
		if verifyResult(cfg.WorkspaceDir, rec) != nil {
			continue
		}
		rec.Publish = ledger.PublishPublished
		if err := store.Save(rec); err == nil {
			n++
		}
	}
	return n
}

// runInFlight reports whether a record has not settled yet.
func runInFlight(r *ledger.Record) bool {
	switch r.Status {
	case ledger.StatusPlanned, ledger.StatusDispatched, ledger.StatusAcknowledged, ledger.StatusRunning:
		return true
	}
	return false
}

// RunsArtifact is the name of the artifact an Actions job attempt uploads its
// run dirs (.diel/<run id>/) as.
func RunsArtifact(runID int64, attempt int) string { return fmt.Sprintf("runs-%d-%d", runID, attempt) }

// FetchFiles are the run-dir files a tick uploads and `diel fetch` places
// back: the redacted omp trace, per-turn usage, the notification sent and the
// Langfuse marker. The rest (checkpoint, handoff, event input, run input,
// quarantined writes) can hold unredacted run input and stays on the runner.
var FetchFiles = []string{"omp.jsonl", "turns.json", "notify.json", "langfuse.json"}

// FetchRun downloads the run dir of a run that ran on GitHub Actions (its
// runs-<id> artifact) into this workspace's .diel/<run id>/, so logs,
// trace and the TUI read it as a local run's. It returns the files written.
func FetchRun(ctx context.Context, workspace string, client ArtifactClient, repo string, rec *ledger.Record, w io.Writer) ([]string, error) {
	if rec.ActionsRunID == 0 {
		return nil, fmt.Errorf("run %s has no Actions run id: it ran locally, or on Actions before run dirs were uploaded", rec.ID)
	}
	// Every attempt of the job uploads its own; the record's attempt is
	// tried first, then the newest.
	prefix := fmt.Sprintf("runs-%d-", rec.ActionsRunID)
	arts, err := client.ListArtifacts(ctx, repo, prefix+"*")
	if err != nil {
		return nil, err
	}
	if len(arts) == 0 {
		return nil, fmt.Errorf("no artifact %s<attempt> in %s: Actions keeps run dirs for 14 days", prefix, repo)
	}
	own := RunsArtifact(rec.ActionsRunID, rec.ActionsRunAttempt)
	sort.Slice(arts, func(i, j int) bool {
		if (arts[i].Name == own) != (arts[j].Name == own) {
			return arts[i].Name == own
		}
		return arts[i].CreatedAt.After(arts[j].CreatedAt)
	})
	allowed := map[string]bool{}
	for _, f := range FetchFiles {
		allowed[rec.ID+"/"+f] = true
	}
	dest := filepath.Join(workspace, ".diel")
	for _, a := range arts {
		zip, err := client.DownloadArtifact(ctx, repo, a.ID)
		if err != nil {
			return nil, err
		}
		files, err := gitpub.ExtractZip(zip, dest, func(n string) bool { return allowed[n] })
		if err != nil {
			return files, err
		}
		if len(files) == 0 {
			continue
		}
		langfuse.MarkFetched(workspace, rec.ID, time.Now())
		if w != nil {
			fmt.Fprintf(w, "fetched %s from %s: %s\n", rec.ID, a.Name, strings.Join(files, ", "))
		}
		return files, nil
	}
	return nil, fmt.Errorf("no run dir for %s in the artifacts of Actions run %d", rec.ID, rec.ActionsRunID)
}
