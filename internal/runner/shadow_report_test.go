package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/postrun"
	"github.com/aeonfun/aeon-next/internal/skill"
)

func shadowGit(t *testing.T, dir string, args ...string) error {
	t.Helper()
	return exec.Command("git", append([]string{"-C", dir}, args...)...).Run()
}

func TestExcludeShadowReportsKeepsOnlyTheReportOut(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	if err := shadowGit(t, ws, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := excludeShadowReports(ws, "vuln-scanner"); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(ws, ".git", "info", "exclude"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), shadowReportPattern("vuln-scanner")); n != 1 {
		t.Fatalf("exclude file has %d shadow patterns, want 1 (idempotent):\n%s", n, raw)
	}
	outDir := filepath.Join(ws, "output", "vuln-scanner")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"shadow-run.md", "latest.md"} {
		if err := os.WriteFile(filepath.Join(outDir, name), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := shadowGit(t, ws, "check-ignore", "-q", "output/vuln-scanner/shadow-run.md"); err != nil {
		t.Fatalf("the shadow report is not ignored: %v", err)
	}
	if err := shadowGit(t, ws, "check-ignore", "-q", "output/vuln-scanner/latest.md"); err == nil {
		t.Fatal("a real run's latest.md is ignored; only shadow reports should be")
	}
}

func TestExcludeShadowReportsFromBelowTheRepoRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := shadowGit(t, root, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(root, "instance")
	if err := os.MkdirAll(filepath.Join(ws, "output", "vuln-scanner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := excludeShadowReports(ws, "vuln-scanner"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "output", "vuln-scanner", "shadow-run.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := shadowGit(t, root, "check-ignore", "-q", "instance/output/vuln-scanner/shadow-run.md"); err != nil {
		t.Fatalf("the pattern is not anchored to the workspace below the repo root: %v", err)
	}
}

// A failed run is the one that files a note, so the shadow run here fails on
// purpose: an inbox write that the shadow gate skips is then visible.
func TestShadowRunFilesNoImproveInboxNote(t *testing.T) {
	cfg := shadowTestConfig(t)
	fake := &fakeOMP{err: errors.New("shadow model unavailable")}
	rec, _ := Run(context.Background(), cfg, Options{
		Skill: "vuln-scanner", Var: "shadow:owner/repo", VarSet: true, NoScore: true,
	}, Deps{
		OMP: fake, Git: &countingGit{}, Notify: &countingNotify{},
		Now: func() time.Time { return time.Date(2026, 11, 1, 2, 0, 0, 0, time.UTC) },
	})
	if rec == nil || rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("the shadow run must fail to file a note: record=%+v", rec)
	}
	entries, err := os.ReadDir(filepath.Join(cfg.WorkspaceDir, ImproveInboxDir))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), rec.ID) {
			t.Fatalf("a shadow run filed an improve-inbox note: %s", e.Name())
		}
	}
}

// A real shadow run declares the full post_run_checks (state-v1 + evidence-v1).
// Its comparison report must survive the postrun checks, its narration must not
// overwrite the prior accepted latest.md, and its result file carries the
// shadow- prefix so a later real run never commits it.
func TestShadowRunKeepsItsReportUnderRealPostRunChecks(t *testing.T) {
	cfg := shadowTestConfig(t, realVulnScannerChecks(t)...)
	cfg.Skills = map[string]config.SkillConfig{"vuln-scanner": {Permissions: config.SkillPermissions{
		Write: []string{"memory/vuln-scanned.json", "memory/coverage", "memory/findings-ledger.json", "memory/pending-disclosures", "memory/threat-models"},
	}}}
	outDir := filepath.Join(cfg.WorkspaceDir, "output", "vuln-scanner")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	latest := filepath.Join(outDir, "latest.md")
	if err := os.WriteFile(latest, []byte("PRIOR REAL RESULT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(outDir, "shadow-owner-repo-2026-11-01.md")
	fake := &fakeOMP{writeOK: report, text: "shadow narration"}
	rec, err := Run(context.Background(), cfg, Options{
		Skill: "vuln-scanner", Var: "shadow:owner/repo", VarSet: true, NoScore: true,
	}, Deps{
		OMP: fake, Git: &countingGit{}, Notify: &countingNotify{},
		Now: func() time.Time { return time.Date(2026, 11, 1, 2, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(report); err != nil {
		t.Fatalf("the shadow comparison report was reverted: %v", err)
	}
	if b, _ := os.ReadFile(latest); string(b) != "PRIOR REAL RESULT\n" {
		t.Fatalf("latest.md was overwritten in shadow mode: %q", b)
	}
	if _, err := os.Stat(filepath.Join(outDir, "shadow-"+rec.ID+".md")); err != nil {
		t.Fatalf("the engine did not write shadow-<id>.md: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, rec.ID+".md")); err == nil {
		t.Fatal("the engine wrote <id>.md in shadow mode; it should carry the shadow- prefix")
	}
}

// realVulnScannerChecks is the post_run_checks set a repository scanner
// declares for the vulnerability contract, so these tests run the checks
// together.
func realVulnScannerChecks(t *testing.T) []string {
	t.Helper()
	return []string{postrun.VulnerabilityStateV1, postrun.VulnerabilityEvidenceV1, postrun.PatternOutcomesV1}
}

func runIDOf(req omp.Request) string {
	for _, kv := range req.ExtraEnv {
		if v, ok := strings.CutPrefix(kv, RunIDEnv+"="); ok {
			return v
		}
	}
	return ""
}

func TestExcludeShadowRunKeepsOnlyThatRunsOutputs(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	if err := shadowGit(t, ws, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := excludeShadowRun(ws, "vuln-scanner", "run_a"); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(ws, ".git", "info", "exclude"))
	if n := strings.Count(string(raw), "output/vuln-scanner/evidence/run_a/"); n != 1 {
		t.Fatalf("exclude file has %d evidence patterns, want 1 (idempotent):\n%s", n, raw)
	}
	for _, p := range []string{
		"output/vuln-scanner/evidence/run_a/notes.json",
		"output/vuln-scanner/run_a.score.json",
		"output/vuln-scanner/security-patterns/run_a/outcomes.jsonl",
	} {
		if err := shadowGit(t, ws, "check-ignore", "-q", p); err != nil {
			t.Errorf("%s is not ignored: %v", p, err)
		}
	}
	for _, p := range []string{
		"output/vuln-scanner/evidence/run_b/notes.json",
		"output/vuln-scanner/run_b.score.json",
		"output/vuln-scanner/latest.md",
	} {
		if err := shadowGit(t, ws, "check-ignore", "-q", p); err == nil {
			t.Errorf("%s is ignored; only the shadow run's own outputs should be", p)
		}
	}
}

// A shadow run left evidence/<id>/, <id>.score.json and
// security-patterns/<id>/ that the next real run would stage. The run here uses
// the real post_run_checks and no NoScore, and writes all three.
func TestShadowRunLeavesNothingALaterRealRunWouldStage(t *testing.T) {
	cfg := shadowTestConfig(t, realVulnScannerChecks(t)...)
	cfg.Skills = map[string]config.SkillConfig{"vuln-scanner": {Permissions: config.SkillPermissions{
		Write: []string{"memory/vuln-scanned.json", "memory/coverage", "memory/findings-ledger.json", "memory/pending-disclosures", "memory/threat-models"},
	}}}
	if err := shadowGit(t, cfg.WorkspaceDir, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(cfg.WorkspaceDir, "output", "vuln-scanner")
	fake := &fakeOMP{text: "shadow narration", scoreJSON: `{"score":5,"flags":[]}`}
	fake.inspect = func(req omp.Request) error {
		id := runIDOf(req)
		if id == "" {
			return errors.New("the run id did not reach the model process")
		}
		for name, body := range map[string]string{
			filepath.Join("evidence", id, "notes.json"):              "{}\n",
			filepath.Join("security-patterns", id, "outcomes.jsonl"): "not a valid outcome line\n",
			"shadow-owner-repo-2026-11-01.md":                        "report\n",
		} {
			p := filepath.Join(outDir, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				return err
			}
		}
		return nil
	}
	rec, err := Run(context.Background(), cfg, Options{Skill: "vuln-scanner", Var: "shadow:owner/repo", VarSet: true}, Deps{
		OMP: fake, Git: &countingGit{}, Notify: &countingNotify{},
		Now: func() time.Time { return time.Date(2026, 11, 1, 2, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.ScoreStatus == "scored" || rec.Score != nil {
		t.Fatalf("a shadow run was scored: status %q score %v", rec.ScoreStatus, rec.Score)
	}
	if _, err := os.Stat(filepath.Join(outDir, rec.ID+".score.json")); err == nil {
		t.Fatal("a shadow run wrote a score file")
	}
	out, _ := exec.Command("git", "-C", cfg.WorkspaceDir, "add", "--dry-run", "--", "output/vuln-scanner").CombinedOutput()
	for _, leak := range []string{"evidence/" + rec.ID, rec.ID + ".score", "security-patterns/" + rec.ID, "latest.md"} {
		if strings.Contains(string(out), leak) {
			t.Errorf("a later real run would stage %s:\n%s", leak, out)
		}
	}
	if _, err := os.Stat(filepath.Join(outDir, "shadow-"+rec.ID+".md")); err != nil {
		t.Fatalf("the shadow result file is gone: %v", err)
	}
}

// A post-run check that fails on a shadow run must not
// move the shadow report into .aeon/<id>/reverted.
func TestShadowRunKeepsItsReportWhenAPostRunCheckFails(t *testing.T) {
	cfg := shadowTestConfig(t, realVulnScannerChecks(t)...)
	cfg.Skills = map[string]config.SkillConfig{"vuln-scanner": {Permissions: config.SkillPermissions{
		Write: []string{"memory/vuln-scanned.json", "memory/coverage", "memory/findings-ledger.json", "memory/pending-disclosures", "memory/threat-models"},
	}}}
	outDir := filepath.Join(cfg.WorkspaceDir, "output", "vuln-scanner")
	fake := &fakeOMP{text: "narration"}
	fake.inspect = func(req omp.Request) error {
		id := runIDOf(req)
		for name, body := range map[string]string{
			filepath.Join("security-patterns", id, "outcomes.jsonl"): "bad line\n",
			"shadow-owner-repo-2026-11-01.md":                        "report\n",
		} {
			p := filepath.Join(outDir, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				return err
			}
		}
		// the state check refuses a shadow run that stages a disclosure draft
		draft := filepath.Join(req.Workspace, "memory", "pending-disclosures", "draft.json")
		if err := os.MkdirAll(filepath.Dir(draft), 0o755); err != nil {
			return err
		}
		return os.WriteFile(draft, []byte("{}\n"), 0o644)
	}
	rec, _ := Run(context.Background(), cfg, Options{Skill: "vuln-scanner", Var: "shadow:owner/repo", VarSet: true}, Deps{
		OMP: fake, Git: &countingGit{}, Notify: &countingNotify{},
		Now: func() time.Time { return time.Date(2026, 11, 1, 2, 0, 0, 0, time.UTC) },
	})
	if rec == nil {
		t.Fatal("no record")
	}
	if _, err := os.Stat(filepath.Join(outDir, "shadow-owner-repo-2026-11-01.md")); err != nil {
		t.Fatalf("the shadow report was reverted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "security-patterns", rec.ID, "outcomes.jsonl")); err == nil {
		t.Fatal("a shadow run's pattern outcome log was kept; it has no ledger to back it")
	}
	if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, "memory", "pending-disclosures", "draft.json")); err == nil {
		t.Fatal("a staged disclosure draft survived a shadow run")
	}
}

// A shadow run writes output/vuln-scanner/card.md like any run (the skill does it
// every time), and only latest.md was put back afterwards, so a shadow card stayed
// on disk for a later real run to commit.
func shadowCardRun(t *testing.T, prior string, shadow bool) (cardPath string, rec *ledger.Record, cfg *config.File) {
	t.Helper()
	cfg = shadowTestConfig(t)
	if !shadow {
		// The real run here checks only the card, not the scanner's state contract.
		m := filepath.Join(cfg.WorkspaceDir, "skills", "vuln-scanner", "skill.toml")
		b, err := os.ReadFile(m)
		if err != nil {
			t.Fatal(err)
		}
		mustWrite(t, m, strings.Replace(string(b), "post_run_checks = [\""+postrun.VulnerabilityStateV1+"\"]\n", "", 1))
	}
	outDir := filepath.Join(cfg.WorkspaceDir, "output", "vuln-scanner")
	cardPath = filepath.Join(outDir, "card.md")
	if prior != "" {
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cardPath, []byte(prior), 0o644); err != nil {
			t.Fatal(err)
		}
		old := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
		if err := os.Chtimes(cardPath, old, old); err != nil {
			t.Fatal(err)
		}
	}
	fake := &fakeOMP{text: "narration"}
	fake.inspect = func(req omp.Request) error {
		p := filepath.Join(req.Workspace, "output", "vuln-scanner", "card.md")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		return os.WriteFile(p, []byte("THIS RUN'S CARD\n"), 0o644)
	}
	v := "owner/repo"
	if shadow {
		v = "shadow:owner/repo"
	}
	rec, err := Run(context.Background(), cfg, Options{Skill: "vuln-scanner", Var: v, VarSet: true, NoGit: true, NoNotify: true, NoScore: true}, Deps{
		OMP: fake, Git: &countingGit{}, Notify: &countingNotify{},
		Now: func() time.Time { return time.Date(2026, 11, 6, 2, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	return cardPath, rec, cfg
}

func TestShadowRunPutsThePriorCardBack(t *testing.T) {
	cardPath, _, _ := shadowCardRun(t, "PRIOR REAL CARD\n", true)
	b, err := os.ReadFile(cardPath)
	if err != nil || string(b) != "PRIOR REAL CARD\n" {
		t.Fatalf("card.md = %q (%v), want the prior accepted card back", b, err)
	}
	fi, _ := os.Stat(cardPath)
	if !fi.ModTime().Equal(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("the restored card has mtime %s: it must not look fresh to the notify step", fi.ModTime())
	}
}

func TestShadowRunWithNoPriorCardLeavesNone(t *testing.T) {
	cardPath, _, _ := shadowCardRun(t, "", true)
	if _, err := os.Stat(cardPath); !os.IsNotExist(err) {
		t.Fatalf("a shadow card stayed on disk with nothing to restore: %v", err)
	}
}

func TestARealRunKeepsTheCardItWrote(t *testing.T) {
	cardPath, _, _ := shadowCardRun(t, "PRIOR REAL CARD\n", false)
	b, err := os.ReadFile(cardPath)
	if err != nil || string(b) != "THIS RUN'S CARD\n" {
		t.Fatalf("a real run's card = %q (%v), want the card the run wrote", b, err)
	}
}

// Shadow mode follows the declared vulnerability-state check, not a skill name:
// any repository scanner skill that declares it gets it, and no other skill does.
func TestScannerShadowModeNeedsTheStateCheck(t *testing.T) {
	t.Parallel()
	declares := &skill.Skill{Name: "repo-scanner", Manifest: skill.Manifest{PostRunChecks: []string{postrun.VulnerabilityStateV1}}}
	plain := &skill.Skill{Name: "vuln-scanner"}
	if !scannerShadowMode(declares, " shadow:owner/repo") {
		t.Fatal("a skill declaring vulnerability-state-v1 did not get shadow mode")
	}
	if scannerShadowMode(declares, "owner/repo") {
		t.Fatal("a plain target turned on shadow mode")
	}
	if scannerShadowMode(plain, "shadow:owner/repo") {
		t.Fatal("a skill without the state check got shadow mode from its var")
	}
	if got := shadowRunPatterns("repo-scanner", "run_a")[0]; got != "output/repo-scanner/evidence/run_a/" {
		t.Fatalf("shadow patterns are not under the skill's own output: %q", got)
	}
}
