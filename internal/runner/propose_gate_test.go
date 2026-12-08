package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
)

// gateGit records proposals and the body of the last one, for asserting the
// verify-as-subprocess gate opened (or held) a PR.
type gateGit struct {
	proposals int
	lastBody  string
}

func (g *gateGit) Commit(string, []string, string) (bool, error) { return true, nil }
func (g *gateGit) Propose(_ string, p gitpub.Proposal) (string, error) {
	g.proposals++
	g.lastBody = p.Body
	return "test://pr", nil
}

func runEvolveWithGate(t *testing.T, gateCmd string) (*gateGit, string, string) {
	t.Helper()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "evolve", "skill.toml"), "name = \"evolve\"\nwrite_scope = \"skills\"\nrole = \"thinker\"\n")
	mustWrite(t, filepath.Join(root, "skills", "evolve", "SKILL.md"), "# evolve\n")
	hb := filepath.Join(root, "skills", "heartbeat", "SKILL.md")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Maintenance.AllowPRs = true
	cfg.Maintenance.Gate = gateCmd
	cfg.Skills["evolve"] = config.SkillConfig{Enabled: true, WriteScope: "skills", Role: "thinker"}
	git := &gateGit{}
	fake := &fakeOMP{writeOK: hb, text: "EVOLVE_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "evolve", NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    git,
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 18, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	return git, rec.ProposalURL, rec.Error
}

// TestProposeGatePassOpensPR: a proposal whose subprocess gate passes is opened
// as a PR and its body records that the real gate ran.
func TestProposeGatePassOpensPR(t *testing.T) {
	t.Parallel()
	git, url, runErr := runEvolveWithGate(t, "true")
	if git.proposals != 1 {
		t.Fatalf("passing gate should open exactly one PR, got %d (err=%q)", git.proposals, runErr)
	}
	if url != "test://pr" {
		t.Fatalf("proposal url = %q", url)
	}
	if !strings.Contains(git.lastBody, "Gate: passed") {
		t.Fatalf("PR body should note the gate passed: %q", git.lastBody)
	}
}

// TestProposeGateFailHoldsPR: a proposal whose subprocess gate fails is held -
// no PR is opened - exactly as a red human PR would be blocked.
func TestProposeGateFailHoldsPR(t *testing.T) {
	t.Parallel()
	git, url, runErr := runEvolveWithGate(t, "exit 1")
	if git.proposals != 0 {
		t.Fatalf("failing gate must not open a PR, opened %d", git.proposals)
	}
	if !strings.Contains(url, "memory/proposals/") {
		t.Fatalf("held proposal should point at the saved proposal dir, got %q", url)
	}
	if !strings.Contains(runErr, "gate failed") {
		t.Fatalf("run error should record the gate failure: %q", runErr)
	}
}

// TestProposeGateRecordWritten: the gate outcome is persisted alongside the
// proposal for the operator to inspect.
func TestProposeGateRecordWritten(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "evolve", "skill.toml"), "name = \"evolve\"\nwrite_scope = \"skills\"\nrole = \"thinker\"\n")
	mustWrite(t, filepath.Join(root, "skills", "evolve", "SKILL.md"), "# evolve\n")
	hb := filepath.Join(root, "skills", "heartbeat", "SKILL.md")
	cfg, _ := config.Load(filepath.Join(root, "aeon.toml"))
	cfg.Maintenance.AllowPRs = true
	cfg.Maintenance.Gate = "true"
	cfg.Skills["evolve"] = config.SkillConfig{Enabled: true, WriteScope: "skills", Role: "thinker"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "evolve", NoScore: true, NoNotify: true}, Deps{
		OMP:    &fakeOMP{writeOK: hb, text: "EVOLVE_OK"},
		Git:    &gateGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 18, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	gatePath := filepath.Join(root, "memory", "proposals", rec.ID, "gate.json")
	b, err := os.ReadFile(gatePath)
	if err != nil {
		t.Fatalf("gate record not written: %v", err)
	}
	if !strings.Contains(string(b), "\"passed\": true") {
		t.Fatalf("gate record should show the pass: %s", b)
	}
}

// LD-3: the gate runs files the proposal just wrote (a test it collects, a
// Makefile), so it must not inherit the engine's tokens or the daemon.env keys
// the LaunchAgent exports.
func TestProposeGateGetsNoEngineSecrets(t *testing.T) {
	t.Setenv("GH_TOKEN", "ghs_enginetoken1234")
	t.Setenv("GH_GLOBAL", "ghp_fleettoken1234")
	t.Setenv("RESEND_API_KEY", "re_key1234567")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-key1234567")
	git, _, runErr := runEvolveWithGate(t, `test -z "$GH_TOKEN$GH_GLOBAL$RESEND_API_KEY$ANTHROPIC_API_KEY" && test -n "$PATH"`)
	if git.proposals != 1 {
		t.Fatalf("the gate saw an engine secret (or no PATH): err=%q", runErr)
	}
}

// LD-3: on macOS the gate also runs under the local run's sandbox, so code a
// proposal planted cannot read the operator's credential stores.
func TestProposeGateRunsSandboxed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if prof, cleanup := gateSandbox(t.TempDir()); prof == "" {
		t.Skip("sandbox-exec does not apply here")
	} else {
		cleanup()
	}
	mustWrite(t, filepath.Join(home, ".ssh", "id_ed25519"), "secret key\n")
	git, _, runErr := runEvolveWithGate(t, `! cat "$HOME/.ssh/id_ed25519"`)
	if git.proposals != 1 {
		t.Fatalf("the gate could read ~/.ssh: err=%q", runErr)
	}
}
