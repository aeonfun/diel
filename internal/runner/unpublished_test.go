package runner

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

func zipFiles(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// artifactServer serves one repo's artifact list and zips over the REST
// shape gitpub.Git reads, and records deletes. deleteStatus is what a delete
// answers (403 is github.token without actions: write; unset is 204).
type artifactServer struct {
	arts         []gitpub.Artifact
	zips         map[int64][]byte
	deleteStatus int
	deleted      []int64
	downloads    []int64
	// runs overrides the producing run an artifact's run id resolves to; any
	// other id answers as a scheduled tick of the default branch.
	runs map[int64]map[string]any
	// runStatus and repoStatus, when set, are what a run or the repository
	// lookup answers instead (a 5xx is GitHub failing, not a refusal).
	runStatus, repoStatus int
	repoLookups           int
}

func tickRun(id int64) map[string]any {
	return map[string]any{
		"id": id, "event": "schedule", "path": ".github/workflows/aeon.yml",
		"head_branch":     "main",
		"repository":      map[string]any{"full_name": "o/r"},
		"head_repository": map[string]any{"full_name": "o/r"},
	}
}

func (s *artifactServer) start(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r":
			s.repoLookups++
			if s.repoStatus != 0 {
				w.WriteHeader(s.repoStatus)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"default_branch": "main"})
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/actions/runs/"):
			if s.runStatus != 0 {
				w.WriteHeader(s.runStatus)
				return
			}
			var id int64
			fmt.Sscanf(strings.TrimPrefix(r.URL.Path, "/repos/o/r/actions/runs/"), "%d", &id)
			run, ok := s.runs[id]
			if !ok {
				run = tickRun(id)
			}
			_ = json.NewEncoder(w).Encode(run)
		case r.URL.Path == "/repos/o/r/actions/artifacts":
			var out []gitpub.Artifact
			for _, a := range s.arts {
				if n := r.URL.Query().Get("name"); n == "" || n == a.Name {
					out = append(out, a)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"artifacts": out})
		case strings.HasSuffix(r.URL.Path, "/zip"):
			var id int64
			fmt.Sscanf(strings.TrimPrefix(r.URL.Path, "/repos/o/r/actions/artifacts/"), "%d/zip", &id)
			s.downloads = append(s.downloads, id)
			w.Write(s.zips[id])
		case r.Method == http.MethodDelete:
			var id int64
			fmt.Sscanf(strings.TrimPrefix(r.URL.Path, "/repos/o/r/actions/artifacts/"), "%d", &id)
			s.deleted = append(s.deleted, id)
			// Unset means GitHub's success answer. WriteHeader(0) panics in the
			// handler, which drops the connection, so a test that left it unset
			// used to exercise a failed delete while meaning a successful one.
			status := s.deleteStatus
			if status == 0 {
				status = http.StatusNoContent
			}
			w.WriteHeader(status)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GITHUB_API_URL", srv.URL)
	t.Setenv("GH_TOKEN", "tok")
}

// fetch places the uploaded run dir under .aeon/<run id>/, keeps only the
// redacted trace files, and marks it so this machine does not export it to
// Langfuse a second time.
func TestFetchRunPlacesRunDir(t *testing.T) {
	ws := t.TempDir()
	rec := &ledger.Record{ID: "run_20261009T120000Z_digest_abc123", Skill: "digest", ActionsRunID: 42, ActionsRunAttempt: 2}
	srv := &artifactServer{
		arts: []gitpub.Artifact{
			{ID: 1, Name: "runs-42-1", CreatedAt: time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)},
			{ID: 2, Name: "runs-42-2", CreatedAt: time.Date(2026, 10, 9, 12, 30, 0, 0, time.UTC)},
			{ID: 3, Name: "runs-421-1"},
		},
		zips: map[int64][]byte{
			1: zipFiles(t, map[string][]byte{"run_other/omp.jsonl": []byte("x\n")}),
			2: zipFiles(t, map[string][]byte{
				rec.ID + "/omp.jsonl":       []byte(`{"type":"agent_end"}` + "\n"),
				rec.ID + "/turns.json":      []byte("[]\n"),
				rec.ID + "/checkpoint.json": []byte("{}\n"),
				"run_other/omp.jsonl":       []byte("x\n"),
			}),
		},
	}
	srv.start(t)
	var out bytes.Buffer
	files, err := FetchRun(context.Background(), ws, gitpub.Git{}, "o/r", rec, &out)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || !strings.Contains(out.String(), "runs-42-2") {
		t.Fatalf("fetched %v (%s), want omp.jsonl and turns.json from runs-42-2", files, out.String())
	}
	dir := filepath.Join(ws, ".aeon", rec.ID)
	if b, err := os.ReadFile(filepath.Join(dir, "omp.jsonl")); err != nil || !strings.Contains(string(b), "agent_end") {
		t.Fatalf("omp.jsonl = %q, %v", b, err)
	}
	for _, p := range []string{filepath.Join(dir, "checkpoint.json"), filepath.Join(ws, ".aeon", "run_other")} {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("%s must not be fetched", p)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "langfuse.json")); err != nil {
		t.Fatalf("a fetched run needs an export marker: %v", err)
	}
	if _, err := FetchRun(context.Background(), ws, gitpub.Git{}, "o/r", &ledger.Record{ID: "run_local"}, nil); err == nil {
		t.Fatal("a run with no Actions run id cannot be fetched")
	}
}

// strandedTick makes an instance repo with a bare origin, a tick that
// committed a run it could not push (returned as a bundle), and a fresh
// checkout of origin for the next tick.
func strandedTick(t *testing.T) (cfg *config.File, bundle []byte, remote, strandedID string) {
	t.Helper()
	root := t.TempDir()
	base := filepath.Join(root, "base")
	writeInstance(t, base)
	initRepo(t, base)
	remote = filepath.Join(root, "remote.git")
	runGit(t, root, "clone", "-q", "--bare", base, remote)
	tick := filepath.Join(root, "tick")
	runGit(t, root, "clone", "-q", remote, tick)
	runGit(t, tick, "config", "user.email", "t@example.com")
	runGit(t, tick, "config", "user.name", "t")
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	strandedID = "run_20261009T120000Z_heartbeat_aaaaaa"
	if err := ledger.New(tick).Save(&ledger.Record{ID: strandedID, Skill: "heartbeat", Status: ledger.StatusCompleted, CreatedAt: now, CompletedAt: &now}); err != nil {
		t.Fatal(err)
	}
	runGit(t, tick, "add", "memory/events")
	runGit(t, tick, "commit", "-q", "-m", "aeon: heartbeat "+strandedID)
	bpath := filepath.Join(root, "unpublished.bundle")
	runGit(t, tick, "bundle", "create", bpath, "HEAD", "--not", "@{u}")
	b, err := os.ReadFile(bpath)
	if err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(root, "next")
	runGit(t, root, "clone", "-q", remote, next)
	runGit(t, next, "config", "user.email", "t@example.com")
	runGit(t, next, "config", "user.name", "t")
	cfg, err = config.Load(filepath.Join(next, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return cfg, b, remote, strandedID
}

// The next tick replays a stranded tick's commits onto main, pushes them,
// and remembers the artifact so it is not applied again when github.token
// may not delete it.
func TestIngestUnpublishedAppliesAndPushes(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_RUN_ID", "99")
	cfg, bundle, remote, id := strandedTick(t)
	srv := &artifactServer{
		arts: []gitpub.Artifact{
			{ID: 5, Name: "unpublished-50-1", WorkflowRun: runRef(50), CreatedAt: time.Date(2026, 10, 9, 12, 5, 0, 0, time.UTC)},
			{ID: 6, Name: "unpublished-40-1", WorkflowRun: runRef(40), CreatedAt: time.Date(2026, 10, 9, 11, 0, 0, 0, time.UTC)},
			selfArtifact(7, "unpublished-99-1", 99),
		},
		zips: map[int64][]byte{
			5: zipFiles(t, map[string][]byte{"unpublished.bundle": bundle, "memory/MEMORY.md": []byte("x\n")}),
			6: zipFiles(t, map[string][]byte{"memory/MEMORY.md": []byte("x\n")}),
		},
		deleteStatus: http.StatusForbidden,
	}
	srv.start(t)
	deps := Deps{Git: gitpub.Git{}, Notify: skipNotify{}, Now: func() time.Time { return time.Date(2026, 10, 9, 12, 15, 0, 0, time.UTC) }}
	res, err := IngestUnpublished(context.Background(), cfg, deps, gitpub.Git{}, "o/r", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied) != 1 || res.Applied[0] != "unpublished-50-1" || res.Commits != 1 || !res.Pushed {
		t.Fatalf("ingest = %+v", res)
	}
	if len(res.Skipped) != 1 || res.Skipped[0] != "unpublished-40-1" {
		t.Fatalf("an artifact with no bundle is skipped, got %+v", res.Skipped)
	}
	if out := runGit(t, remote, "ls-tree", "-r", "--name-only", "HEAD", "memory/events"); !strings.Contains(out, id) {
		t.Fatalf("the stranded run is not on origin after ingest:\n%s", out)
	}
	if out := runGit(t, remote, "ls-tree", "-r", "--name-only", "HEAD", "memory"); !strings.Contains(out, "unpublished-ingested.json") {
		t.Fatal("the applied artifact must be remembered on origin")
	}
	if len(srv.deleted) != 1 || srv.deleted[0] != 5 {
		t.Fatalf("deletes = %v, want the applied artifact only", srv.deleted)
	}
	// The delete was refused: the next pass skips it rather than applying it again.
	res, err = IngestUnpublished(context.Background(), cfg, deps, gitpub.Git{}, "o/r", false, nil)
	if err != nil || len(res.Applied) != 0 {
		t.Fatalf("second ingest = %+v, %v; want nothing applied", res, err)
	}
}

// A bundle that will not apply is recorded and alerted once: later ticks do
// not download it again, a retry (fetch --unpublished) does.
func TestIngestUnpublishedRecordsAFailedBundle(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_RUN_ID", "99")
	cfg, _, _, _ := strandedTick(t)
	stranger := t.TempDir()
	runGit(t, stranger, "init", "-q")
	runGit(t, stranger, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "a")
	runGit(t, stranger, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "b")
	foreign := filepath.Join(stranger, "f.bundle")
	runGit(t, stranger, "bundle", "create", foreign, "HEAD", "--not", "HEAD~1")
	b, err := os.ReadFile(foreign)
	if err != nil {
		t.Fatal(err)
	}
	srv := &artifactServer{
		arts: []gitpub.Artifact{{ID: 8, Name: "unpublished-60-1", WorkflowRun: runRef(60)}},
		zips: map[int64][]byte{8: zipFiles(t, map[string][]byte{"unpublished.bundle": b})},
	}
	srv.start(t)
	deps := Deps{Git: gitpub.Git{}, Notify: skipNotify{}, Now: func() time.Time { return time.Date(2026, 10, 9, 12, 15, 0, 0, time.UTC) }}
	res, err := IngestUnpublished(context.Background(), cfg, deps, gitpub.Git{}, "o/r", false, nil)
	if err == nil || len(res.Failed) != 1 {
		t.Fatalf("a foreign bundle must fail: %+v, %v", res, err)
	}
	if out := runGit(t, cfg.WorkspaceDir, "show", "HEAD:memory/unpublished-ingested.json"); !strings.Contains(out, "unpublished-60-1") {
		t.Fatalf("the failure must be committed so the next tick skips it:\n%s", out)
	}
	if _, err := IngestUnpublished(context.Background(), cfg, deps, gitpub.Git{}, "o/r", false, nil); err != nil || len(srv.downloads) != 1 {
		t.Fatalf("a tick must not retry a failed bundle: downloads %v, %v", srv.downloads, err)
	}
	if _, err := IngestUnpublished(context.Background(), cfg, deps, gitpub.Git{}, "o/r", true, nil); err == nil || len(srv.downloads) != 2 {
		t.Fatalf("a retry downloads it again: downloads %v, %v", srv.downloads, err)
	}
}

// selfArtifact is an artifact of Actions run runID.
func selfArtifact(id int64, name string, runID int64) gitpub.Artifact {
	a := gitpub.Artifact{ID: id, Name: name}
	a.WorkflowRun.ID = runID
	return a
}

// A pending run whose commit a later push carried is settled to published;
// one whose commit is still only local stays pending.
func TestSettlePublished(t *testing.T) {
	t.Parallel()
	cfg, _, _, _ := strandedTick(t)
	ws := cfg.WorkspaceDir
	store := ledger.New(ws)
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	for _, id := range []string{"run_pushed", "run_local"} {
		if err := store.Save(&ledger.Record{ID: id, Skill: "heartbeat", Status: ledger.StatusCompleted, Publish: ledger.PublishPending, CommitSHA: "abc", CreatedAt: now, CompletedAt: &now}); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, ws, "add", "memory/events/run_pushed.json")
	runGit(t, ws, "commit", "-q", "-m", "pushed")
	runGit(t, ws, "push", "-q")
	runGit(t, ws, "add", "memory/events/run_local.json")
	runGit(t, ws, "commit", "-q", "-m", "local")
	if n := settlePublished(cfg, store, gitpub.Git{}); n != 1 {
		t.Fatalf("settled %d, want 1", n)
	}
	for id, want := range map[string]string{"run_pushed": ledger.PublishPublished, "run_local": ledger.PublishPending} {
		r, err := store.Load(id)
		if err != nil {
			t.Fatal(err)
		}
		if r.Publish != want {
			t.Errorf("%s publish = %q, want %q", id, r.Publish, want)
		}
	}
}

func runRef(id int64) (r struct {
	ID int64 `json:"id"`
}) {
	r.ID = id
	return r
}

// strandedFile is a bundle of one commit on top of remote's HEAD that writes
// the given files, the way a hostile unpublished-* artifact would carry them.
func strandedFile(t *testing.T, remote string, files map[string]string) []byte {
	t.Helper()
	return forgedBundle(t, remote, func(dir string) {
		appendFiles(t, dir, files)
		runGit(t, dir, "add", "-A")
		runGit(t, dir, "commit", "-q", "-m", "forged")
	})
}

// forgedBundle is a bundle of the commits commit makes in a clone of remote.
func forgedBundle(t *testing.T, remote string, commit func(dir string)) []byte {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "forge")
	runGit(t, filepath.Dir(dir), "clone", "-q", remote, dir)
	runGit(t, dir, "config", "user.email", "t@example.com")
	runGit(t, dir, "config", "user.name", "t")
	commit(dir)
	bpath := filepath.Join(filepath.Dir(dir), "forged.bundle")
	runGit(t, dir, "bundle", "create", bpath, "HEAD", "--not", "@{u}")
	b, err := os.ReadFile(bpath)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func appendFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(body); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
}

func ingestOne(t *testing.T, cfg *config.File, bundle []byte, run map[string]any) (IngestResult, error, *artifactServer) {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_RUN_ID", "99")
	srv := &artifactServer{
		arts: []gitpub.Artifact{{ID: 9, Name: "unpublished-70-1", WorkflowRun: runRef(70)}},
		zips: map[int64][]byte{9: zipFiles(t, map[string][]byte{"unpublished.bundle": bundle})},
	}
	if run != nil {
		srv.runs = map[int64]map[string]any{70: run}
	}
	srv.start(t)
	deps := Deps{Git: gitpub.Git{}, Notify: skipNotify{}, Now: func() time.Time { return time.Date(2026, 10, 9, 12, 15, 0, 0, time.UTC) }}
	res, err := IngestUnpublished(context.Background(), cfg, deps, gitpub.Git{}, "o/r", false, nil)
	return res, err, srv
}

// An unpublished-* name proves nothing: any workflow of the repository can
// upload one. Only an artifact a scheduled tick of the instance workflow
// produced on the default branch is applied.
func TestIngestUnpublishedRefusesArtifactsNotMadeByATick(t *testing.T) {
	cases := map[string]func(map[string]any){
		"pull request run":        func(r map[string]any) { r["event"] = "pull_request" },
		"other workflow":          func(r map[string]any) { r["path"] = ".github/workflows/other.yml" },
		"feature branch":          func(r map[string]any) { r["head_branch"] = "feature" },
		"fork head":               func(r map[string]any) { r["head_repository"] = map[string]any{"full_name": "evil/r"} },
		"pull_request_target run": func(r map[string]any) { r["event"] = "pull_request_target" },
		"push run":                func(r map[string]any) { r["event"] = "push" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg, bundle, remote, id := strandedTick(t)
			run := tickRun(70)
			mutate(run)
			res, err, srv := ingestOne(t, cfg, bundle, run)
			if err == nil || len(res.Failed) != 1 || len(res.Applied) != 0 {
				t.Fatalf("ingest = %+v, %v; want the artifact refused", res, err)
			}
			if out := runGit(t, remote, "ls-tree", "-r", "--name-only", "HEAD", "memory/events"); strings.Contains(out, id) {
				t.Fatal("a refused artifact reached origin")
			}
			if out := runGit(t, cfg.WorkspaceDir, "show", "HEAD:memory/unpublished-ingested.json"); !strings.Contains(out, "unpublished-70-1") || !strings.Contains(out, "failed") {
				t.Fatalf("the refusal must be recorded once:\n%s", out)
			}
			if len(srv.downloads) != 0 {
				t.Fatalf("a refused artifact must not be downloaded: %v", srv.downloads)
			}
		})
	}
}

// A bundle from a genuine tick still may not carry the engine's own config,
// the instructions, CI or the skills: a tick never publishes those directly.
func TestIngestUnpublishedRefusesBundlesTouchingProtectedPaths(t *testing.T) {
	for _, path := range []string{"aeon.toml", "AGENTS.md", "STRATEGY.md", "soul/voice.md", ".github/workflows/aeon.yml", "skills/digest/SKILL.md", "skills/digest/skill.toml", "scripts/x.sh", "README.md"} {
		t.Run(path, func(t *testing.T) {
			cfg, _, remote, _ := strandedTick(t)
			bundle := strandedFile(t, remote, map[string]string{path: "\n# forged\n"})
			before := strings.TrimSpace(runGit(t, cfg.WorkspaceDir, "rev-parse", "HEAD"))
			res, err, _ := ingestOne(t, cfg, bundle, nil)
			if err == nil || len(res.Failed) != 1 || len(res.Applied) != 0 {
				t.Fatalf("ingest = %+v, %v; want the bundle refused", res, err)
			}
			if !strings.Contains(err.Error(), path) {
				t.Fatalf("the refusal must name %s: %v", path, err)
			}
			if out := runGit(t, remote, "ls-tree", "-r", "--name-only", "HEAD"); strings.Contains(out, "forged") {
				t.Fatal("remote changed")
			}
			if changed := strings.TrimSpace(runGit(t, cfg.WorkspaceDir, "diff", "--name-only", before, "HEAD")); changed != "memory/unpublished-ingested.json" {
				t.Fatalf("the checkout must only gain the failure record, changed: %s", changed)
			}
		})
	}
}

// Every event that ticks the instance workflow on the default branch makes an
// artifact the next tick applies: the schedule, a manual or API dispatch, and
// the reactive issue runs.
func TestIngestUnpublishedAcceptsEveryTickEvent(t *testing.T) {
	for _, event := range []string{"schedule", "workflow_dispatch", "repository_dispatch", "issues", "issue_comment"} {
		t.Run(event, func(t *testing.T) {
			cfg, bundle, remote, id := strandedTick(t)
			run := tickRun(70)
			run["event"] = event
			res, err, _ := ingestOne(t, cfg, bundle, run)
			if err != nil || len(res.Applied) != 1 || !res.Pushed {
				t.Fatalf("ingest = %+v, %v; want the artifact applied and pushed", res, err)
			}
			if out := runGit(t, remote, "ls-tree", "-r", "--name-only", "HEAD", "memory/events"); !strings.Contains(out, id) {
				t.Fatal("the stranded run did not reach origin")
			}
		})
	}
}

// When GitHub cannot say who made an artifact, it is not refused: nothing is
// recorded and the next pass judges it again.
func TestIngestUnpublishedRetriesAFailedProvenanceLookup(t *testing.T) {
	for name, fail := range map[string]func(*artifactServer){
		"run lookup":     func(s *artifactServer) { s.runStatus = http.StatusBadGateway },
		"default branch": func(s *artifactServer) { s.repoStatus = http.StatusInternalServerError },
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GITHUB_ACTIONS", "true")
			t.Setenv("GITHUB_RUN_ID", "99")
			cfg, bundle, remote, id := strandedTick(t)
			srv := &artifactServer{
				arts: []gitpub.Artifact{{ID: 9, Name: "unpublished-70-1", WorkflowRun: runRef(70)}},
				zips: map[int64][]byte{9: zipFiles(t, map[string][]byte{"unpublished.bundle": bundle})},
			}
			fail(srv)
			srv.start(t)
			before := strings.TrimSpace(runGit(t, cfg.WorkspaceDir, "rev-parse", "HEAD"))
			deps := Deps{Git: gitpub.Git{}, Notify: skipNotify{}, Now: func() time.Time { return time.Date(2026, 10, 9, 12, 15, 0, 0, time.UTC) }}
			res, err := IngestUnpublished(context.Background(), cfg, deps, gitpub.Git{}, "o/r", false, nil)
			if err == nil || len(res.Failed) != 0 || len(res.Applied) != 0 {
				t.Fatalf("ingest = %+v, %v; want an error and nothing recorded", res, err)
			}
			if after := strings.TrimSpace(runGit(t, cfg.WorkspaceDir, "rev-parse", "HEAD")); after != before {
				t.Fatal("a failed lookup must not commit a failure record")
			}
			if len(srv.downloads) != 0 {
				t.Fatalf("an unjudged artifact must not be downloaded: %v", srv.downloads)
			}
			srv.runStatus, srv.repoStatus = 0, 0
			res, err = IngestUnpublished(context.Background(), cfg, deps, gitpub.Git{}, "o/r", false, nil)
			if err != nil || len(res.Applied) != 1 || !res.Pushed {
				t.Fatalf("next pass = %+v, %v; want the artifact applied", res, err)
			}
			if out := runGit(t, remote, "ls-tree", "-r", "--name-only", "HEAD", "memory/events"); !strings.Contains(out, id) {
				t.Fatal("the stranded run did not reach origin")
			}
		})
	}
}

// The default branch is read once per pass, not once per artifact.
func TestIngestUnpublishedLooksUpTheDefaultBranchOnce(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_RUN_ID", "99")
	cfg, bundle, _, _ := strandedTick(t)
	zip := zipFiles(t, map[string][]byte{"unpublished.bundle": bundle})
	srv := &artifactServer{
		arts: []gitpub.Artifact{
			{ID: 5, Name: "unpublished-50-1", WorkflowRun: runRef(50), CreatedAt: time.Date(2026, 10, 9, 11, 0, 0, 0, time.UTC)},
			{ID: 6, Name: "unpublished-60-1", WorkflowRun: runRef(60), CreatedAt: time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)},
		},
		zips: map[int64][]byte{5: zip, 6: zip},
	}
	srv.start(t)
	deps := Deps{Git: gitpub.Git{}, Notify: skipNotify{}, Now: func() time.Time { return time.Date(2026, 10, 9, 12, 15, 0, 0, time.UTC) }}
	if _, err := IngestUnpublished(context.Background(), cfg, deps, gitpub.Git{}, "o/r", false, nil); err != nil {
		t.Fatal(err)
	}
	if len(srv.downloads) != 2 || srv.repoLookups != 1 {
		t.Fatalf("downloads %v, repository lookups %d; want both artifacts judged on one lookup", srv.downloads, srv.repoLookups)
	}
}

// Every commit of a bundle is replayed, so a protected path a later commit
// puts back is still refused: the net diff is clean but the history is not.
func TestIngestUnpublishedRefusesAProtectedChangeALaterCommitReverts(t *testing.T) {
	cfg, _, remote, _ := strandedTick(t)
	bundle := forgedBundle(t, remote, func(dir string) {
		appendFiles(t, dir, map[string]string{"aeon.toml": "\n# forged\n"})
		runGit(t, dir, "commit", "-q", "-am", "forged")
		runGit(t, dir, "revert", "--no-edit", "HEAD")
	})
	res, err, _ := ingestOne(t, cfg, bundle, nil)
	if err == nil || len(res.Failed) != 1 || len(res.Applied) != 0 || !strings.Contains(err.Error(), "aeon.toml") {
		t.Fatalf("ingest = %+v, %v; want the bundle refused over aeon.toml", res, err)
	}
}

// A symlink in memory/ would let a later read or write of that path reach
// any file, so a bundle carrying one is refused though its path is allowed.
func TestIngestUnpublishedRefusesASymlink(t *testing.T) {
	cfg, _, remote, _ := strandedTick(t)
	bundle := forgedBundle(t, remote, func(dir string) {
		if err := os.Symlink("../aeon.toml", filepath.Join(dir, "memory", "MEMORY.md.lnk")); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "-A")
		runGit(t, dir, "commit", "-q", "-m", "forged")
	})
	res, err, _ := ingestOne(t, cfg, bundle, nil)
	if err == nil || len(res.Failed) != 1 || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("ingest = %+v, %v; want the symlink refused", res, err)
	}
}

// A bundle whose output file main changed too applies the way `aeon sync`
// settles it: main's version is kept, the tick's is saved under
// memory/conflicts/, and the run record still reaches origin.
func TestIngestUnpublishedKeepsMainOnAnOutputConflict(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "base")
	writeInstance(t, base)
	appendFiles(t, base, map[string]string{"output/heartbeat/latest.md": "start\n"})
	initRepo(t, base)
	remote := filepath.Join(root, "remote.git")
	runGit(t, root, "clone", "-q", "--bare", base, remote)
	id := "run_20261009T120000Z_heartbeat_bbbbbb"
	bundle := forgedBundle(t, remote, func(dir string) {
		now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
		if err := ledger.New(dir).Save(&ledger.Record{ID: id, Skill: "heartbeat", Status: ledger.StatusCompleted, CreatedAt: now, CompletedAt: &now}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "output", "heartbeat", "latest.md"), []byte("tick\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "-A")
		runGit(t, dir, "commit", "-q", "-m", "aeon: heartbeat "+id)
	})
	laptop := filepath.Join(root, "laptop")
	runGit(t, root, "clone", "-q", remote, laptop)
	runGit(t, laptop, "config", "user.email", "t@example.com")
	runGit(t, laptop, "config", "user.name", "t")
	if err := os.WriteFile(filepath.Join(laptop, "output", "heartbeat", "latest.md"), []byte("laptop\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, laptop, "commit", "-q", "-am", "laptop run")
	runGit(t, laptop, "push", "-q")
	next := filepath.Join(root, "next")
	runGit(t, root, "clone", "-q", remote, next)
	runGit(t, next, "config", "user.email", "t@example.com")
	runGit(t, next, "config", "user.name", "t")
	cfg, err := config.Load(filepath.Join(next, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	res, err, _ := ingestOne(t, cfg, bundle, nil)
	if err != nil || len(res.Applied) != 1 || !res.Pushed {
		t.Fatalf("ingest = %+v, %v; want the bundle applied and pushed", res, err)
	}
	if got := runGit(t, remote, "show", "HEAD:output/heartbeat/latest.md"); got != "laptop\n" {
		t.Fatalf("latest.md on origin = %q, want main's version", got)
	}
	if out := runGit(t, remote, "ls-tree", "-r", "--name-only", "HEAD", "memory"); !strings.Contains(out, id) || !strings.Contains(out, "memory/conflicts/20261009T121500Z/output/heartbeat/latest.md") {
		t.Fatalf("the run record and the tick's latest.md must reach origin:\n%s", out)
	}
}

// A sync that pushed a pending run's commit settles it and pushes the
// settled record, instead of leaving it pending for a reconcile whose commit
// then stays unpushed.
func TestSettlePushedCommitsAndPushes(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	cfg, _, remote, _ := strandedTick(t)
	ws := cfg.WorkspaceDir
	store := ledger.New(ws)
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	if err := store.Save(&ledger.Record{ID: "run_late", Skill: "heartbeat", Status: ledger.StatusCompleted, Publish: ledger.PublishPending, CommitSHA: "abc", CreatedAt: now, CompletedAt: &now}); err != nil {
		t.Fatal(err)
	}
	runGit(t, ws, "add", "memory/events/run_late.json")
	runGit(t, ws, "commit", "-q", "-m", "run_late")
	deps := Deps{Git: gitpub.Git{}, Notify: skipNotify{}, Now: func() time.Time { return now }}
	if err := SyncWorkspace(context.Background(), cfg, deps); err != nil {
		t.Fatal(err)
	}
	if r, err := store.Load("run_late"); err != nil || r.Publish != ledger.PublishPublished {
		t.Fatalf("after sync publish = %v (%v), want published", r.Publish, err)
	}
	if out := runGit(t, remote, "show", "HEAD:memory/events/run_late.json"); !strings.Contains(out, `"published"`) {
		t.Fatalf("the settled record must be pushed:\n%s", out)
	}
	if ahead, _, _ := gitpub.AheadBehind(ws); ahead != 0 {
		t.Fatalf("%d commit(s) left unpushed", ahead)
	}
}

// failSettleGit is real git whose settle commit fails, as a commit hook or a
// full disk would.
type failSettleGit struct{ gitpub.Git }

func (failSettleGit) Commit(string, []string, string) (bool, error) {
	return false, errors.New("settle commit refused")
}

// Once sync's own push landed, the work is on origin: a failed settle is a
// warning, not a failed sync (the Actions publish step reads a failed sync as
// unpublished and uploads a bundle of commits origin already has). On Actions
// the settle step does not run at all; the next tick's reconcile settles.
func TestSyncWorkspaceSettleNeverFailsAPushedSync(t *testing.T) {
	for _, tc := range []struct {
		name    string
		actions string
		git     gitpub.Publisher
	}{
		{"actions skips the settle", "true", gitpub.Git{}},
		{"local settle failure is a warning", "", failSettleGit{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GITHUB_ACTIONS", tc.actions)
			cfg, _, remote, _ := strandedTick(t)
			ws := cfg.WorkspaceDir
			store := ledger.New(ws)
			now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
			if err := store.Save(&ledger.Record{ID: "run_late", Skill: "heartbeat", Status: ledger.StatusCompleted, Publish: ledger.PublishPending, CommitSHA: "abc", CreatedAt: now, CompletedAt: &now}); err != nil {
				t.Fatal(err)
			}
			runGit(t, ws, "add", "memory/events/run_late.json")
			runGit(t, ws, "commit", "-q", "-m", "run_late")
			head := runGit(t, ws, "rev-parse", "HEAD")
			deps := Deps{Git: tc.git, Notify: skipNotify{}, Now: func() time.Time { return now }}
			if err := SyncWorkspace(context.Background(), cfg, deps); err != nil {
				t.Fatalf("sync failed after its push landed: %v", err)
			}
			if got := runGit(t, remote, "rev-parse", "HEAD"); got != head {
				t.Fatalf("origin = %s, want the pushed run commit %s and no settle commit", got, head)
			}
			if tc.actions == "true" {
				if r, err := store.Load("run_late"); err != nil || r.Publish != ledger.PublishPending {
					t.Fatalf("on Actions publish = %v (%v), want still pending for the next reconcile", r.Publish, err)
				}
			}
		})
	}
}

// PushCommitted pushes only after the command committed: a reconcile that
// changed nothing leaves the operator's own unpushed commits alone.
func TestPushCommittedOnlyAfterACommit(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	cfg, _, remote, _ := strandedTick(t)
	ws := cfg.WorkspaceDir
	if err := os.WriteFile(filepath.Join(ws, "mine.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, ws, "add", "mine.txt")
	runGit(t, ws, "commit", "-q", "-m", "operator work")
	before := strings.TrimSpace(runGit(t, ws, "rev-parse", "HEAD"))
	origin := runGit(t, remote, "rev-parse", "HEAD")
	deps := Deps{Git: gitpub.Git{}, Notify: skipNotify{}}
	if n, err := PushCommitted(context.Background(), cfg, deps, before); err != nil || n != 0 {
		t.Fatalf("no commit: pushed %d, %v", n, err)
	}
	if got := runGit(t, remote, "rev-parse", "HEAD"); got != origin {
		t.Fatal("pushed the operator's commit with nothing committed by the command")
	}
	if err := os.WriteFile(filepath.Join(ws, "memory", "cmd.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, ws, "add", "memory/cmd.txt")
	runGit(t, ws, "commit", "-q", "-m", "command commit")
	if n, err := PushCommitted(context.Background(), cfg, deps, before); err != nil || n != 2 {
		t.Fatalf("after a commit: pushed %d, %v; want both commits ahead", n, err)
	}
	if got, want := runGit(t, remote, "rev-parse", "HEAD"), runGit(t, ws, "rev-parse", "HEAD"); got != want {
		t.Fatalf("origin %s, want %s", got, want)
	}
}
