package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/skill"
	"github.com/pelletier/go-toml/v2"
)

type contradictoryScannerOMP struct{ t *testing.T }

func (f *contradictoryScannerOMP) Fake() {}

func (f *contradictoryScannerOMP) Run(_ context.Context, req omp.Request) (omp.Result, error) {
	f.t.Helper()
	runID := fakeRunID(f.t, req)
	mustWrite(f.t, filepath.Join(req.Workspace, "memory/vuln-scanned.json"), `[
  {"repo":"example/cli","run_id":"`+runID+`","head_sha":"abc123","findings":0,"channel":"clean"}
]`)
	mustWrite(f.t, filepath.Join(req.Workspace, "memory/coverage/example-cli-2026-09-30.json"), `{
  "repo":"example/cli","run_id":"`+runID+`","head_sha":"abc123",
  "hunters":"task","verifier":"task","findings":{"confirmed":0,"needs_validation":0}
}`)
	mustWrite(f.t, filepath.Join(req.Workspace, "memory/pvr-log.json"), `[{"repo":"example/cli","run_id":"`+runID+`","advisory":"GHSA-test"}]`)
	return omp.Result{Text: "clean audit"}, nil
}

func runContradictoryScanner(t *testing.T) (string, *ledger.Record, error) {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.vuln-scanner]
enabled = true
write_scope = "shared-memory"
model = "small"
[skills.vuln-scanner.permissions]
write = ["memory/vuln-scanned.json", "memory/coverage", "memory/pending-disclosures", "memory/findings-ledger.json", "memory/pvr-log.json"]
`,
		"skills/vuln-scanner/skill.toml": `name = "vuln-scanner"
entrypoint = "SKILL.md"
write_scope = "shared-memory"
model = "small"
post_run_checks = ["vulnerability-state-v1"]
`,
		"skills/vuln-scanner/SKILL.md": "# scanner\n",
		"AGENTS.md":                    "Aeon Next\n",
		"STRATEGY.md":                  "defaults\n",
		"memory/MEMORY.md":             "index\n",
		"memory/pending-disclosures/example-cli.md": `---
repo: example/cli
head_sha: abc123
fingerprint: example/cli|client-side|search.go|fetch|terminal
status: recheck-needed
---
held finding
`,
	}
	for rel, body := range files {
		mustWrite(t, filepath.Join(root, rel), body)
	}
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := skill.Load(root, "vuln-scanner", cfg.Skill("vuln-scanner"))
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Manifest.PostRunChecks) != 1 {
		t.Fatalf("post-run checks = %v, want vulnerability-state-v1", loaded.Manifest.PostRunChecks)
	}

	rec, err := Run(context.Background(), cfg, Options{
		Skill: "vuln-scanner", Var: "example/cli", VarSet: true, NoGit: true, NoScore: true, NoNotify: true,
	}, Deps{
		OMP: &contradictoryScannerOMP{t: t}, Git: noopGit{}, Notify: skipNotify{},
		Now: func() time.Time { return time.Date(2026, 9, 30, 18, 0, 0, 0, time.UTC) },
	})
	return root, rec, err
}

func TestPostRunCheckRejectsAndRollsBackContradictoryScannerState(t *testing.T) {
	t.Parallel()
	root, rec, err := runContradictoryScanner(t)
	if err == nil || !strings.Contains(err.Error(), "unresolved recheck-needed") {
		t.Fatalf("Run error = %v, want post-run reconciliation failure", err)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("skill_success = %v, want false", rec.SkillSuccess)
	}
	if rec.ScoreStatus != ledger.ScoreSkipped || rec.ResultPath != "" {
		t.Fatalf("failed result was accepted: score=%q result=%q", rec.ScoreStatus, rec.ResultPath)
	}
	if _, err := os.Stat(filepath.Join(root, "memory/vuln-scanned.json")); !os.IsNotExist(err) {
		t.Fatalf("contradictory scan history survived rollback: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "memory/coverage/example-cli-2026-09-30.json")); !os.IsNotExist(err) {
		t.Fatalf("contradictory coverage survived rollback: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "memory/pending-disclosures/example-cli.md")); err != nil || !strings.Contains(string(b), "recheck-needed") {
		t.Fatalf("pre-existing held draft was not preserved: %q err=%v", b, err)
	}
}

func TestPostRunCheckFailureKeepsReceiptsAndQuarantinesRollback(t *testing.T) {
	t.Parallel()
	root, rec, err := runContradictoryScanner(t)
	if err == nil || !strings.Contains(err.Error(), "post-run check") {
		t.Fatalf("Run error = %v, want post-run check failure", err)
	}
	b, err := os.ReadFile(filepath.Join(root, "memory/pvr-log.json"))
	if err != nil || !strings.Contains(string(b), "GHSA-test") {
		t.Fatalf("filed-report receipt did not survive the failed check: %q err=%v", b, err)
	}
	quarantined := filepath.Join(root, ".aeon", rec.ID, "reverted", "memory/vuln-scanned.json")
	if b, err := os.ReadFile(quarantined); err != nil || !strings.Contains(string(b), rec.ID) {
		t.Fatalf("rolled back history was not quarantined: %q err=%v", b, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".aeon", rec.ID, "reverted", "memory/pvr-log.json")); !os.IsNotExist(err) {
		t.Fatalf("kept receipt was quarantined as reverted: %v", err)
	}
}

type scriptedScannerOMP struct {
	t     *testing.T
	agent func(workspace, runID string) (omp.Result, error)
}

func (f *scriptedScannerOMP) Fake() {}

func (f *scriptedScannerOMP) Run(_ context.Context, req omp.Request) (omp.Result, error) {
	f.t.Helper()
	return f.agent(req.Workspace, fakeRunID(f.t, req))
}

// fakeRunID reads the run id the way a skill's shell does, from RunIDEnv in
// the omp child's environment (the system prompt only names the variable).
func fakeRunID(t *testing.T, req omp.Request) string {
	t.Helper()
	for _, entry := range req.ExtraEnv {
		if id, ok := strings.CutPrefix(entry, RunIDEnv+"="); ok && id != "" {
			return id
		}
	}
	t.Fatalf("run id missing from omp env: %v", req.ExtraEnv)
	return ""
}

// runScripted runs the scanner skill against a seeded workspace with the given
// var and a scripted agent.
func runScripted(t *testing.T, scannerVar string, seed map[string]string, agent func(workspace, runID string) (omp.Result, error)) (string, *ledger.Record, error) {
	t.Helper()
	return runScriptedGit(t, nil, scannerVar, seed, agent)
}

// runScriptedGit is runScripted with publishing on through git; a nil git
// keeps it off.
func runScriptedGit(t *testing.T, git gitpub.Publisher, scannerVar string, seed map[string]string, agent func(workspace, runID string) (omp.Result, error)) (string, *ledger.Record, error) {
	t.Helper()
	return runScriptedSkill(t, git, "vuln-scanner", []string{"vulnerability-state-v1"}, scannerVar, seed, agent)
}

// runScriptedSkill runs a scripted audit skill named name that declares the
// given post-run checks, with the audit state paths granted.
func runScriptedSkill(t *testing.T, git gitpub.Publisher, name string, checks []string, scannerVar string, seed map[string]string, agent func(workspace, runID string) (omp.Result, error)) (string, *ledger.Record, error) {
	t.Helper()
	root := t.TempDir()
	quoted := make([]string, len(checks))
	for i, c := range checks {
		quoted[i] = strconv.Quote(c)
	}
	files := map[string]string{
		"aeon.toml": `version = 1
[omp]
binary = "omp"
[skills.` + name + `]
enabled = true
write_scope = "shared-memory"
model = "small"
[skills.` + name + `.permissions]
write = ["memory/vuln-scanned.json", "memory/coverage", "memory/pending-disclosures", "memory/findings-ledger.json", "memory/pvr-log.json"]
`,
		"skills/" + name + "/skill.toml": `name = "` + name + `"
entrypoint = "SKILL.md"
write_scope = "shared-memory"
model = "small"
post_run_checks = [` + strings.Join(quoted, ", ") + `]
`,
		"skills/" + name + "/SKILL.md": "# scanner\n",
		"AGENTS.md":                    "Aeon Next\n",
		"STRATEGY.md":                  "defaults\n",
		"memory/MEMORY.md":             "index\n",
	}
	for rel, body := range seed {
		files[rel] = body
	}
	for rel, body := range files {
		mustWrite(t, filepath.Join(root, rel), body)
	}
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	noGit := git == nil
	if noGit {
		git = noopGit{}
	}
	rec, err := Run(context.Background(), cfg, Options{
		Skill: name, Var: scannerVar, VarSet: scannerVar != "", NoGit: noGit, NoScore: true, NoNotify: true,
	}, Deps{
		OMP: &scriptedScannerOMP{t: t, agent: agent}, Git: git, Notify: skipNotify{},
		Now: func() time.Time { return time.Date(2026, 9, 30, 18, 0, 0, 0, time.UTC) },
	})
	return root, rec, err
}

const unbackedDraft = `---
repo: example/cli
fingerprint: example/cli|client-side|search.go|fetch|terminal
status: pending-operator-send
---
sendable finding
`

func TestPostRunCheckCoversAutoSelectedRun(t *testing.T) {
	t.Parallel()
	root, rec, err := runScripted(t, "", nil, func(ws, runID string) (omp.Result, error) {
		mustWrite(t, filepath.Join(ws, "memory/vuln-scanned.json"), `[{"repo":"example/cli","run_id":"`+runID+`","head_sha":"abc123","findings":0,"channel":"clean"}]`)
		mustWrite(t, filepath.Join(ws, "memory/coverage/example-cli-2026-09-30.json"), `{"repo":"example/cli","run_id":"`+runID+`","head_sha":"abc123","hunters":"task","verifier":"task","findings":{"confirmed":0,"needs_validation":0}}`)
		mustWrite(t, filepath.Join(ws, "memory/pending-disclosures/example-cli.md"), unbackedDraft)
		return omp.Result{Text: "clean audit"}, nil
	})
	if err == nil || !strings.Contains(err.Error(), "no current-head ledger row") {
		t.Fatalf("Run error = %v, want the unbacked draft rejected for an auto-selected run", err)
	}
	if strings.Contains(err.Error(), "quarantined") {
		t.Fatalf("Run error = %v, the failed-run check ran after the success-path check failed", err)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("skill_success = %v, want false", rec.SkillSuccess)
	}
	if _, err := os.Stat(filepath.Join(root, "memory/pending-disclosures/example-cli.md")); !os.IsNotExist(err) {
		t.Fatalf("unbacked draft survived rollback: %v", err)
	}
}

func TestPostRunCheckPassesAutoSelectedRunWithNoWrites(t *testing.T) {
	t.Parallel()
	_, _, err := runScripted(t, "", nil, func(string, string) (omp.Result, error) {
		return omp.Result{Text: "nothing worth scanning"}, nil
	})
	if err != nil {
		t.Fatalf("Run error = %v, want a no-hunt run to pass", err)
	}
}

const inProgressManifest = `{"repo":"example/cli","run_id":"RUN","head_sha":"abc123","status":"in-progress"}`

var errTimedOut = errors.New("omp timed out")

func TestPostRunCheckQuarantinesOnlyUnbackedDraftOfFailedRun(t *testing.T) {
	t.Parallel()
	root, rec, err := runScripted(t, "", nil, func(ws, runID string) (omp.Result, error) {
		mustWrite(t, filepath.Join(ws, "memory/coverage/example-cli-2026-09-30.json"), strings.Replace(inProgressManifest, "RUN", runID, 1))
		mustWrite(t, filepath.Join(ws, "memory/pvr-log.json"), `[{"repo":"example/cli","run_id":"`+runID+`","advisory":"GHSA-test"}]`)
		mustWrite(t, filepath.Join(ws, "memory/pending-disclosures/example-cli.md"), unbackedDraft)
		return omp.Result{}, errTimedOut
	})
	if err == nil || !strings.Contains(err.Error(), errTimedOut.Error()) || !strings.Contains(err.Error(), "quarantined 1 disclosure draft") {
		t.Fatalf("Run error = %v, want the timeout and the quarantined draft", err)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("skill_success = %v, want false", rec.SkillSuccess)
	}
	if _, err := os.Stat(filepath.Join(root, "memory/pending-disclosures/example-cli.md")); !os.IsNotExist(err) {
		t.Fatalf("unbacked draft stayed in place: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(root, ".aeon", rec.ID, "reverted", "memory/pending-disclosures/example-cli.md")); err != nil || !strings.Contains(string(b), "pending-operator-send") {
		t.Fatalf("unbacked draft was not quarantined: %q err=%v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "memory/coverage/example-cli-2026-09-30.json")); err != nil || !strings.Contains(string(b), `"status": "interrupted"`) {
		t.Fatalf("the failed run's manifest did not survive as interrupted: %q err=%v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "memory/pvr-log.json")); err != nil || !strings.Contains(string(b), "GHSA-test") {
		t.Fatalf("pvr-log did not survive: %q err=%v", b, err)
	}
}

// A timed-out run's scan-history row with no completed manifest behind it is
// pulled back, so the repo is not skipped as recently scanned; the rows from
// earlier runs come back with the file, and the message names the history
// rather than a draft.
func TestPostRunCheckQuarantinesUnbackedScanHistoryOfFailedRun(t *testing.T) {
	t.Parallel()
	const prior = `[{"repo":"old/repo","run_id":"run_old","head_sha":"def456","scanned_at":"2026-10-01","findings":0,"channel":"clean"}]`
	root, rec, err := runScripted(t, "", map[string]string{"memory/vuln-scanned.json": prior}, func(ws, runID string) (omp.Result, error) {
		mustWrite(t, filepath.Join(ws, "memory/coverage/example-cli-2026-09-30.json"), strings.Replace(inProgressManifest, "RUN", runID, 1))
		mustWrite(t, filepath.Join(ws, "memory/vuln-scanned.json"), strings.TrimSuffix(prior, "]")+`,{"repo":"example/cli","run_id":"`+runID+`","head_sha":"abc123","scanned_at":"2026-10-21","findings":0,"channel":"clean"}]`)
		return omp.Result{}, errTimedOut
	})
	if err == nil || !strings.Contains(err.Error(), errTimedOut.Error()) || !strings.Contains(err.Error(), "quarantined memory/vuln-scanned.json") || strings.Contains(err.Error(), "disclosure draft") {
		t.Fatalf("Run error = %v, want the timeout and the quarantined scan history", err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "memory/vuln-scanned.json")); err != nil || string(b) != prior {
		t.Fatalf("scan history = %q err=%v, want the pre-run rows only", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(root, ".aeon", rec.ID, "reverted", "memory/vuln-scanned.json")); err != nil || !strings.Contains(string(b), rec.ID) {
		t.Fatalf("unbacked scan history was not quarantined: %q err=%v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "memory/coverage/example-cli-2026-09-30.json")); err != nil || !strings.Contains(string(b), `"status": "interrupted"`) {
		t.Fatalf("the failed run's manifest did not survive as interrupted: %q err=%v", b, err)
	}
}

// The failed-run check can itself report a problem (here a ledger the timeout
// cut off mid-write). That note must ride along with the run's real error, not
// replace it: the record keeps the timeout and its deadline hint, a provider
// limit keeps its classification, and the unbacked draft is still quarantined.
func TestPostRunCheckFailedRunKeepsTheRealError(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, omp, prefix, hint string
	}{
		{"timeout", "omp: context deadline exceeded", "omp: context deadline exceeded", "the run hit its"},
		{"rate limit", "omp: 429 rate limit", "provider limited: omp: 429 rate limit", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			root, rec, err := runScripted(t, "", nil, func(ws, runID string) (omp.Result, error) {
				mustWrite(t, filepath.Join(ws, "memory/findings-ledger.json"), `[{"repo":"example/cli","fingerp`)
				mustWrite(t, filepath.Join(ws, "memory/pending-disclosures/example-cli.md"), unbackedDraft)
				return omp.Result{}, errors.New(c.omp)
			})
			if err == nil {
				t.Fatal("expected the run to fail")
			}
			if !strings.HasPrefix(rec.Error, c.prefix) {
				t.Fatalf("record error = %q, want it to open with %q", rec.Error, c.prefix)
			}
			if c.hint != "" && !strings.Contains(rec.Error, c.hint) {
				t.Fatalf("record error = %q, lost the deadline hint", rec.Error)
			}
			if !strings.Contains(rec.Error, "failed-run state check") || !strings.Contains(rec.Error, "quarantined 1 disclosure draft") {
				t.Fatalf("record error = %q, want the draft check noted", rec.Error)
			}
			if c.name == "rate limit" && !ledger.IsPolicySkip(rec.Error) {
				t.Fatalf("record error = %q, a provider limit was counted as a skill failure", rec.Error)
			}
			if _, err := os.Stat(filepath.Join(root, "memory/pending-disclosures/example-cli.md")); !os.IsNotExist(err) {
				t.Fatalf("unbacked draft stayed in place beside a damaged ledger: %v", err)
			}
		})
	}
}

func TestPostRunCheckLeavesBackedDraftOfFailedRun(t *testing.T) {
	t.Parallel()
	root, rec, err := runScripted(t, "", nil, func(ws, runID string) (omp.Result, error) {
		mustWrite(t, filepath.Join(ws, "memory/findings-ledger.json"), `[{"repo":"example/cli","head_sha":"abc123","fingerprint":"example/cli|client-side|search.go|fetch|terminal","verdict":"confirmed"}]`)
		mustWrite(t, filepath.Join(ws, "memory/pending-disclosures/example-cli.md"), unbackedDraft)
		return omp.Result{}, errTimedOut
	})
	if err == nil || strings.Contains(err.Error(), "quarantined") {
		t.Fatalf("Run error = %v, want the plain timeout", err)
	}
	if _, err := os.Stat(filepath.Join(root, "memory/pending-disclosures/example-cli.md")); err != nil {
		t.Fatalf("backed draft was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".aeon", rec.ID, "reverted")); !os.IsNotExist(err) {
		t.Fatalf("something was quarantined: %v", err)
	}
}

func TestPostRunCheckFailedRunWithoutDraftsChangesNothing(t *testing.T) {
	t.Parallel()
	root, rec, err := runScripted(t, "", nil, func(ws, runID string) (omp.Result, error) {
		mustWrite(t, filepath.Join(ws, "memory/coverage/example-cli-2026-09-30.json"), strings.Replace(inProgressManifest, "RUN", runID, 1))
		return omp.Result{}, errTimedOut
	})
	if err == nil || err.Error() != errTimedOut.Error() {
		t.Fatalf("Run error = %v, want the plain timeout", err)
	}
	if _, err := os.Stat(filepath.Join(root, "memory/coverage/example-cli-2026-09-30.json")); err != nil {
		t.Fatalf("in-progress manifest was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".aeon", rec.ID, "reverted")); !os.IsNotExist(err) {
		t.Fatalf("something was quarantined: %v", err)
	}
}

// A failed run's "in-progress" manifest is marked interrupted and partial,
// then committed like the rest of its state: the engine's rewrite is not a
// late write.
func TestFailedRunManifestPublishedAsInterrupted(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	g := &pathCaptureGit{}
	root, rec, err := runScriptedGit(t, g, "", nil, func(ws, runID string) (omp.Result, error) {
		mustWrite(t, filepath.Join(ws, "memory/coverage/example-cli-2026-09-30.json"), strings.Replace(inProgressManifest, "RUN", runID, 1))
		return omp.Result{}, errTimedOut
	})
	if err == nil {
		t.Fatal("expected the run to fail")
	}
	b, rerr := os.ReadFile(filepath.Join(root, "memory/coverage/example-cli-2026-09-30.json"))
	if rerr != nil || !strings.Contains(string(b), `"status": "interrupted"`) || !strings.Contains(string(b), `"coverage_confidence": "partial"`) || !strings.Contains(string(b), `"head_sha": "abc123"`) || !strings.Contains(string(b), `"skill": "vuln-scanner"`) {
		t.Fatalf("manifest = %q err=%v, want it interrupted and owned by vuln-scanner", b, rerr)
	}
	if len(rec.ScopeViolations) != 0 || !slices.Contains(g.paths, "memory/coverage") {
		t.Fatalf("violations %v, committed %v; want the manifest committed with no violation", rec.ScopeViolations, g.paths)
	}
}

// shippedChecks reads the post-run checks a shipped skill declares, so a test
// runs under the contract the skill really ships with.
func shippedChecks(t *testing.T, rel string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		PostRunChecks []string `toml:"post_run_checks"`
	}
	if err := toml.Unmarshal(b, &m); err != nil || len(m.PostRunChecks) == 0 {
		t.Fatalf("%s post_run_checks = %v, err %v", rel, m.PostRunChecks, err)
	}
	return m.PostRunChecks
}

const (
	scAuditFingerprint = "acme/vault-contracts|access-control|src/Vault.sol|withdraw|missing-owner-check"
	scAuditManifest    = "memory/coverage/acme-vault-contracts-2026-10-21.json"
	scAuditBacked      = "memory/pending-disclosures/acme-vault-contracts-backed.md"
	scAuditUnbacked    = "memory/pending-disclosures/acme-vault-contracts-unbacked.md"
)

// writeSCAuditState writes the state sc-audit keeps as it goes: its coverage
// manifest at status, a confirmed ledger row, the draft that row backs, and
// its scan-history row.
func writeSCAuditState(t *testing.T, ws, runID, status string) {
	t.Helper()
	mustWrite(t, filepath.Join(ws, scAuditManifest), `{"repo":"acme/vault-contracts","run_id":"`+runID+`","status":"`+status+`","hunters":"task","verifier":"task","entrypoints_reviewed":0,"entrypoints_total":41}`)
	mustWrite(t, filepath.Join(ws, "memory/findings-ledger.json"), `[{"fingerprint":"`+scAuditFingerprint+`","repo":"acme/vault-contracts","verdict":"confirmed","head_sha":"abc123"}]`)
	mustWrite(t, filepath.Join(ws, scAuditBacked), "---\nchannel: pvr\nrepo: acme/vault-contracts\nfingerprint: "+scAuditFingerprint+"\nstatus: pending-operator-send\n---\nbacked finding\n")
	mustWrite(t, filepath.Join(ws, "memory/vuln-scanned.json"), `[{"repo":"acme/vault-contracts","run_id":"`+runID+`","scanned_at":"2026-10-21","findings":1,"channel":"pending-disclosure"}]`)
}

// A timed-out sc-audit run, shaped like a real one,
// under the checks the skill ships with: the draft it staged with no ledger
// row is quarantined, the backed one stays, and the manifest it left
// in-progress is published as interrupted.
func TestFailedSCAuditRunQuarantinesUnbackedDraftAndInterruptsManifest(t *testing.T) {
	t.Parallel()
	checks := shippedChecks(t, "examples/crypto/skills/sc-audit/skill.toml")
	root, rec, err := runScriptedSkill(t, nil, "sc-audit", checks, "", nil, func(ws, runID string) (omp.Result, error) {
		writeSCAuditState(t, ws, runID, "in-progress")
		mustWrite(t, filepath.Join(ws, scAuditUnbacked), "---\nchannel: pvr\nrepo: acme/vault-contracts\nfingerprint: acme/vault-contracts|oracle|src/Market.sol|liquidate|stale-price\nstatus: pending-operator-send\n---\nunbacked finding\n")
		return omp.Result{}, errTimedOut
	})
	if err == nil || !strings.Contains(err.Error(), errTimedOut.Error()) || !strings.Contains(err.Error(), "quarantined 1 disclosure draft") {
		t.Fatalf("Run error = %v, want the timeout and the quarantined draft", err)
	}
	if _, err := os.Stat(filepath.Join(root, scAuditUnbacked)); !os.IsNotExist(err) {
		t.Fatalf("unbacked draft stayed in place: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(root, ".aeon", rec.ID, "reverted", scAuditUnbacked)); err != nil || !strings.Contains(string(b), "stale-price") {
		t.Fatalf("unbacked draft was not quarantined: %q err=%v", b, err)
	}
	if _, err := os.Stat(filepath.Join(root, scAuditBacked)); err != nil {
		t.Fatalf("backed draft was removed: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(root, scAuditManifest))
	// It is named as sc-audit's, so vuln-scanner never resumes it as its own
	// pass over the same repo.
	if err != nil || !strings.Contains(string(b), `"status": "interrupted"`) || !strings.Contains(string(b), `"run_id": "`+rec.ID+`"`) || !strings.Contains(string(b), `"entrypoints_total": 41`) || !strings.Contains(string(b), `"skill": "sc-audit"`) {
		t.Fatalf("manifest = %q err=%v, want it kept, marked interrupted and owned by sc-audit", b, err)
	}
}

// A completed sc-audit run is held only to its independent-review check: its
// backed draft, ledger, history and complete manifest all stay as written.
func TestCompletedSCAuditRunStateIsLeftAlone(t *testing.T) {
	t.Parallel()
	checks := shippedChecks(t, "examples/crypto/skills/sc-audit/skill.toml")
	var want string
	root, rec, err := runScriptedSkill(t, nil, "sc-audit", checks, "", nil, func(ws, runID string) (omp.Result, error) {
		writeSCAuditState(t, ws, runID, "complete")
		b, err := os.ReadFile(filepath.Join(ws, scAuditManifest))
		want = string(b)
		return omp.Result{Text: "sc-audit: 1 confirmed", RawJSONL: []byte(hunterBatch("h1") + verifierCall("v1"))}, err
	})
	if err != nil {
		t.Fatalf("Run error = %v, want a completed audit accepted", err)
	}
	if rec.SkillSuccess == nil || !*rec.SkillSuccess {
		t.Fatalf("skill_success = %v, want true", rec.SkillSuccess)
	}
	if b, err := os.ReadFile(filepath.Join(root, scAuditManifest)); err != nil || string(b) != want {
		t.Fatalf("manifest = %q err=%v, want it untouched", b, err)
	}
	for _, rel := range []string{scAuditBacked, "memory/findings-ledger.json", "memory/vuln-scanned.json"} {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Fatalf("%s was removed: %v", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".aeon", rec.ID, "reverted")); !os.IsNotExist(err) {
		t.Fatalf("something was quarantined: %v", err)
	}
}

// writeStagedFinding writes a consistent pass at abc123 that stages one
// needs_validation finding, as step 8 records it.
func writeStagedFinding(t *testing.T, ws, runID string) {
	t.Helper()
	mustWrite(t, filepath.Join(ws, "memory/vuln-scanned.json"), `[{"repo":"example/cli","run_id":"`+runID+`","head_sha":"abc123","findings":0,"channel":"clean"}]`)
	mustWrite(t, filepath.Join(ws, "memory/coverage/example-cli-2026-09-30.json"), `{"repo":"example/cli","run_id":"`+runID+`","head_sha":"abc123","hunters":"task","verifier":"task","findings":{"confirmed":0,"needs_validation":1}}`)
	mustWrite(t, filepath.Join(ws, "memory/findings-ledger.json"), `[{"repo":"example/cli","head_sha":"abc123","fingerprint":"example/cli|client-side|search.go|fetch|terminal","verdict":"needs_validation"}]`)
}

// #380: the hunter batch ran, so required_tool_work is met, but the scanner
// judged its own candidate instead of launching a verifier. The finding has no
// independent verdict behind it and must not survive as recorded state.
func TestPostRunCheckRejectsFindingWithoutVerifierCall(t *testing.T) {
	t.Parallel()
	root, rec, err := runScripted(t, "example/cli", nil, func(ws, runID string) (omp.Result, error) {
		writeStagedFinding(t, ws, runID)
		return omp.Result{Text: "1 needs_validation", RawJSONL: []byte(hunterBatch("c1"))}, nil
	})
	if err == nil || !strings.Contains(err.Error(), "needs a fresh-context verifier call") {
		t.Fatalf("Run error = %v, want the unverified finding rejected", err)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("skill_success = %v, want false", rec.SkillSuccess)
	}
	for _, rel := range []string{"memory/vuln-scanned.json", "memory/coverage/example-cli-2026-09-30.json", "memory/findings-ledger.json"} {
		if _, err := os.Stat(filepath.Join(root, rel)); !os.IsNotExist(err) {
			t.Fatalf("%s survived rollback: %v", rel, err)
		}
	}
}

func TestPostRunCheckAcceptsFindingWithVerifierCall(t *testing.T) {
	t.Parallel()
	root, rec, err := runScripted(t, "example/cli", nil, func(ws, runID string) (omp.Result, error) {
		writeStagedFinding(t, ws, runID)
		return omp.Result{Text: "1 needs_validation", RawJSONL: []byte(hunterBatch("c1") + verifierCall("c2"))}, nil
	})
	if err != nil {
		t.Fatalf("Run error = %v, want a verified finding accepted", err)
	}
	if rec.SkillSuccess == nil || !*rec.SkillSuccess {
		t.Fatalf("skill_success = %v, want true", rec.SkillSuccess)
	}
	if _, err := os.Stat(filepath.Join(root, "memory/findings-ledger.json")); err != nil {
		t.Fatalf("a verified finding's ledger row was rolled back: %v", err)
	}
}

func TestPostRunCheckRejectsSelfVerifierManifest(t *testing.T) {
	t.Parallel()
	root, _, err := runScripted(t, "example/cli", nil, func(ws, runID string) (omp.Result, error) {
		mustWrite(t, filepath.Join(ws, "memory/vuln-scanned.json"), `[{"repo":"example/cli","run_id":"`+runID+`","head_sha":"abc123","findings":0,"channel":"clean"}]`)
		mustWrite(t, filepath.Join(ws, "memory/coverage/example-cli-2026-09-30.json"), `{"repo":"example/cli","run_id":"`+runID+`","head_sha":"abc123","hunters":"task","verifier":"self","findings":{"confirmed":0,"needs_validation":0}}`)
		return omp.Result{Text: "clean audit", RawJSONL: []byte(hunterBatch("c1"))}, nil
	})
	if err == nil || !strings.Contains(err.Error(), `verifier "self"`) {
		t.Fatalf("Run error = %v, want the self verifier rejected", err)
	}
	if _, err := os.Stat(filepath.Join(root, "memory/vuln-scanned.json")); !os.IsNotExist(err) {
		t.Fatalf("the clean row survived rollback: %v", err)
	}
}

// The rollback a failed post-run check makes is the engine's own write: the
// publish re-check must not read it as a late write by a lingering process.
func TestPostRunCheckRollbackIsNotLateWrite(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	g := &pathCaptureGit{}
	_, rec, err := runScriptedGit(t, g, "", nil, func(ws, runID string) (omp.Result, error) {
		mustWrite(t, filepath.Join(ws, "memory/pending-disclosures/example-cli.md"), unbackedDraft)
		mustWrite(t, filepath.Join(ws, "memory/vuln-scanned.json"), `[{"repo":"example/cli","run_id":"`+runID+`"}]`)
		return omp.Result{Text: "done"}, nil
	})
	if err == nil || !strings.Contains(err.Error(), "post-run check") {
		t.Fatalf("Run error = %v, want a post-run check failure", err)
	}
	if strings.Contains(err.Error(), "changed after the scope check") || strings.Contains(rec.Error, "changed after the scope check") {
		t.Fatalf("rollback reported as a late write: %v", err)
	}
	for _, v := range rec.ScopeViolations {
		if strings.HasPrefix(v, "changed-after-scope:") {
			t.Fatalf("scope violations %v, want none from the rollback", rec.ScopeViolations)
		}
	}
}

// The pattern outcome check reports its note the same way: on a failed run it
// rides along with the run's real error instead of replacing it. Before, the note
// went straight into the record, so a timed-out or rate-limited run that also left
// a bad outcome line lost its error, its deadline hint and its provider-limited
// classification (and a rate limit then counted toward the circuit breaker).
func TestPatternOutcomeNoteOnAFailedRunKeepsTheRealError(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, omp, prefix, hint string
	}{
		{"timeout", "omp: context deadline exceeded", "omp: context deadline exceeded", "the run hit its"},
		{"rate limit", "omp: 429 rate limit", "provider limited: omp: 429 rate limit", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var log string
			_, rec, err := runScriptedSkill(t, nil, "vuln-scanner", []string{"pattern-outcomes-v1"}, "", nil, func(ws, runID string) (omp.Result, error) {
				log = filepath.Join(ws, "output", "vuln-scanner", "security-patterns", runID, "outcomes.jsonl")
				mustWrite(t, log, "this is not an outcome line\n")
				return omp.Result{}, errors.New(c.omp)
			})
			if err == nil {
				t.Fatal("expected the run to fail")
			}
			if !strings.HasPrefix(rec.Error, c.prefix) {
				t.Fatalf("record error = %q, want it to open with the run's real error %q", rec.Error, c.prefix)
			}
			if c.hint != "" && !strings.Contains(rec.Error, c.hint) {
				t.Fatalf("record error = %q, lost the deadline hint", rec.Error)
			}
			if !strings.Contains(rec.Error, "pattern outcomes quarantined") {
				t.Fatalf("record error = %q, want the quarantine noted too", rec.Error)
			}
			if c.name == "rate limit" && !ledger.IsPolicySkip(rec.Error) {
				t.Fatalf("record error = %q, a provider limit was counted as a skill failure", rec.Error)
			}
			if _, err := os.Stat(log); !os.IsNotExist(err) {
				t.Fatalf("the bad outcome log stayed in place: %v", err)
			}
		})
	}
}

func TestPatternOutcomeNoteOnASuccessfulRunStillLandsInTheRecord(t *testing.T) {
	t.Parallel()
	_, rec, _ := runScriptedSkill(t, nil, "vuln-scanner", []string{"pattern-outcomes-v1"}, "", nil, func(ws, runID string) (omp.Result, error) {
		mustWrite(t, filepath.Join(ws, "output", "vuln-scanner", "security-patterns", runID, "outcomes.jsonl"), "this is not an outcome line\n")
		return omp.Result{Text: "done"}, nil
	})
	if !strings.Contains(rec.Error, "pattern outcomes quarantined") {
		t.Fatalf("record error = %q, a run with no error of its own must still show the quarantine", rec.Error)
	}
}
