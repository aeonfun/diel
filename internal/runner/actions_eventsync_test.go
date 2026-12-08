package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// Issue #384: on Actions the run's only publish commit lands before the
// registered-PR (and self-evolution) approval is recorded, and the workflow's
// "Push publication" step (aeon sync) only rebases and pushes - it never
// commits. So the settled event file with proposal_url and the pending approval
// was saved to disk but never committed, and died with the ephemeral runner.
// These tests run with GITHUB_ACTIONS=true against the real gitpub.Git on a real
// repo and read the event file back from HEAD, the only copy that survives.

// initRepo commits the fixture as the starting tree, like a fresh checkout.
func initRepo(t *testing.T, root string) {
	t.Helper()
	mustWrite(t, filepath.Join(root, ".gitignore"), ".aeon/\n")
	runGit(t, root, "init", "-q")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "test")
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-q", "-m", "init")
}

// addOrigin gives the repo at root a bare origin its branch tracks, as an
// Actions checkout has, and returns the bare repo's path.
func addOrigin(t *testing.T, root string) string {
	t.Helper()
	bare := t.TempDir()
	initBare(t, bare)
	runGit(t, root, "remote", "add", "origin", bare)
	runGit(t, root, "push", "-q", "-u", "origin", "HEAD")
	return bare
}

// committedEvent reads the run's event file as committed at HEAD.
func committedEvent(t *testing.T, root, id string) ledger.Record {
	t.Helper()
	raw := runGit(t, root, "show", "HEAD:memory/events/"+id+".json")
	var r ledger.Record
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatalf("committed event file is not a record: %v\n%s", err, raw)
	}
	return r
}

// dirtyOutside returns the porcelain status lines not under any of the given
// workspace-relative prefixes.
func dirtyOutside(t *testing.T, root string, ignore ...string) []string {
	t.Helper()
	var dirty []string
	for _, line := range strings.Split(strings.TrimSpace(runGit(t, root, "status", "--porcelain", "-uall")), "\n") {
		if line == "" {
			continue
		}
		skip := false
		for _, p := range ignore {
			if strings.Contains(line, p) {
				skip = true
			}
		}
		if !skip {
			dirty = append(dirty, line)
		}
	}
	return dirty
}

func runBuilderOnActions(t *testing.T, body string) (string, *ledger.Record) {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "builder", "skill.toml"),
		"name = \"builder\"\nruntime = \"any\"\nwrite_scope = \"own-memory\"\ncapabilities = [\"repository_write\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "builder", "SKILL.md"), "# builder\nOpen a pull request.\n")
	initRepo(t, root)
	addOrigin(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["builder"] = config.SkillConfig{Enabled: true, Runtime: "any", WriteScope: "own-memory"}
	cfg.Grants = map[string]config.Grant{
		"repo-write": {Capabilities: []string{"repository_write"}, Targets: []string{"example-org/example-repo"}},
	}
	rec, err := Run(context.Background(), cfg, Options{Skill: "builder", NoScore: true, NoNotify: true}, Deps{
		OMP:    registeringOMP{workspace: root, skill: "builder", body: body},
		Git:    gitpub.Git{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC) },
	})
	if rec == nil {
		t.Fatalf("no record: %v", err)
	}
	return root, rec
}

// A registered pull request's approval must reach the committed event file on
// Actions, and the checkout must be left clean for the workflow's sync step.
func TestRegisteredPRApprovalCommittedOnActions(t *testing.T) {
	const url = "https://github.com/example-org/example-repo/pull/96"
	root, rec := runBuilderOnActions(t, validBody(url))
	if rec.Approval == nil || rec.ProposalURL != url {
		t.Fatalf("fixture broken: approval=%v url=%q err=%q", rec.Approval, rec.ProposalURL, rec.Error)
	}

	got := committedEvent(t, root, rec.ID)
	if got.ProposalURL != url {
		t.Errorf("committed proposal_url = %q, want %q (issue #384: settled state never committed on Actions)", got.ProposalURL, url)
	}
	if got.ProposalSHA != testSHA {
		t.Errorf("committed proposal_sha = %q, want %q", got.ProposalSHA, testSHA)
	}
	if got.Approval == nil || got.Approval.State != ledger.ApprovalPending || got.Approval.Ref != url {
		t.Errorf("committed approval = %+v, want pending on %s", got.Approval, url)
	}
	if got.Publish != ledger.PublishPublished {
		t.Errorf("committed publish = %q, want published", got.Publish)
	}
	if dirty := dirtyOutside(t, root); len(dirty) > 0 {
		t.Fatalf("working tree dirty after an Actions run:\n%s", strings.Join(dirty, "\n"))
	}
}

// A refused registration's error is part of the settled record too: on Actions
// it must be committed, not left as a dirty event file on the runner.
func TestRefusedRegistrationErrorCommittedOnActions(t *testing.T) {
	root, rec := runBuilderOnActions(t, validBody("https://github.com/someone-else/other-repo/pull/7"))
	if !strings.Contains(rec.Error, "register pull request") {
		t.Fatalf("fixture broken: error = %q", rec.Error)
	}
	if got := committedEvent(t, root, rec.ID); !strings.Contains(got.Error, "register pull request") {
		t.Errorf("committed error = %q, want the refused registration recorded", got.Error)
	}
	if dirty := dirtyOutside(t, root); len(dirty) > 0 {
		t.Fatalf("working tree dirty after an Actions run:\n%s", strings.Join(dirty, "\n"))
	}
}

// openedPRGit is the real gitpub.Git, except Propose reports an opened PR
// instead of pushing a branch and calling gh.
type openedPRGit struct{ gitpub.Git }

func (openedPRGit) Propose(string, gitpub.Proposal) (string, error) {
	return "https://github.com/example-org/instance/pull/12", nil
}

// The self-evolution approval has the same shape: it is recorded after the
// publish commit, so on Actions it must be committed by the sync as well.
func TestSelfEvolutionApprovalCommittedOnActions(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "evolve", "skill.toml"), "name = \"evolve\"\nwrite_scope = \"skills\"\nrole = \"thinker\"\n")
	mustWrite(t, filepath.Join(root, "skills", "evolve", "SKILL.md"), "# evolve\n")
	initRepo(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Maintenance.AllowPRs = true
	cfg.Skills["evolve"] = config.SkillConfig{Enabled: true, WriteScope: "skills", Role: "thinker"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "evolve", NoScore: true, NoNotify: true}, Deps{
		OMP:    &fakeOMP{writeOK: filepath.Join(root, "skills", "evolve", "SKILL.md"), text: "EVOLVE_OK"},
		Git:    openedPRGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 18, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	const url = "https://github.com/example-org/instance/pull/12"
	if rec.Approval == nil || rec.ProposalURL != url {
		t.Fatalf("fixture broken: approval=%v url=%q err=%q", rec.Approval, rec.ProposalURL, rec.Error)
	}

	got := committedEvent(t, root, rec.ID)
	if got.ProposalURL != url {
		t.Errorf("committed proposal_url = %q, want %q", got.ProposalURL, url)
	}
	if got.Approval == nil || got.Approval.State != ledger.ApprovalPending || got.Approval.Ref != url {
		t.Errorf("committed approval = %+v, want pending on %s", got.Approval, url)
	}
	// memory/proposals/<id>/gate.json is written after the publish commit and
	// committed by the sync with the settled event.
	if dirty := dirtyOutside(t, root); len(dirty) > 0 {
		t.Fatalf("working tree dirty after an Actions run:\n%s", strings.Join(dirty, "\n"))
	}
}

// countingThreadNotify writes the thread state a real delivered send leaves,
// with a new message id on every send, as Telegram does.
type countingThreadNotify struct {
	workspace string
	sent      *int
}

func (n countingThreadNotify) Send(_ context.Context, m channels.Message) channels.Result {
	*n.sent++
	path := filepath.Join(n.workspace, "memory", "threads", "telegram_"+m.ThreadKey+".json")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	b, _ := json.Marshal(map[string]int{"last_message_id": 100 + *n.sent})
	_ = os.WriteFile(path, b, 0o644)
	return channels.Result{Status: "delivered", ThreadKey: m.ThreadKey, Receipts: map[string]string{"telegram": "ok"}}
}

// TestEvolveCommitsGateRecordAndCardThread: the proposal's gate record and the
// approval card's thread state are written after the publish commit. They
// used to be left uncommitted and swept into the next unrelated run's commit;
// the proposal sync commit now carries them, so nothing is left dirty.
func TestEvolveCommitsGateRecordAndCardThread(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "evolve", "skill.toml"), "name = \"evolve\"\nwrite_scope = \"skills\"\nrole = \"thinker\"\n")
	mustWrite(t, filepath.Join(root, "skills", "evolve", "SKILL.md"), "# evolve\n")
	initRepo(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Maintenance.AllowPRs = true
	cfg.Channels.Telegram.Enabled = true
	cfg.Grants = map[string]config.Grant{"notify": {Capabilities: []string{"sends_notifications"}}}
	cfg.Skills["evolve"] = config.SkillConfig{Enabled: true, WriteScope: "skills", Role: "thinker"}
	sent := 0
	rec, err := Run(context.Background(), cfg, Options{Skill: "evolve", NoScore: true}, Deps{
		OMP:    &fakeOMP{writeOK: filepath.Join(root, "skills", "evolve", "SKILL.md"), text: "EVOLVE_OK"},
		Git:    openedPRGit{},
		Notify: countingThreadNotify{workspace: root, sent: &sent},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 18, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Approval == nil || sent != 2 {
		t.Fatalf("fixture broken: approval=%v sends=%d err=%q", rec.Approval, sent, rec.Error)
	}
	if got := runGit(t, root, "ls-files", "memory/proposals/"+rec.ID+"/gate.json"); strings.TrimSpace(got) == "" {
		t.Error("gate.json was not committed")
	}
	if dirty := dirtyOutside(t, root); len(dirty) > 0 {
		t.Fatalf("working tree dirty after the evolve run:\n%s", strings.Join(dirty, "\n"))
	}
}

// failedPRGit pushes the proposal branch but cannot open the pull request, as
// the real Propose reports it: the branch URL together with an error.
type failedPRGit struct{ gitpub.Git }

func (failedPRGit) Propose(string, gitpub.Proposal) (string, error) {
	return "https://github.com/example-org/instance/tree/aeon/evolve-x",
		fmt.Errorf("pushed branch aeon/evolve-x and left it on origin (https://github.com/example-org/instance/tree/aeon/evolve-x), but opening the pull request failed: gh pr create: HTTP 403; open the pull request by hand or delete the branch")
}

// A proposal whose pull request could not be opened has nothing to merge, so it
// must not queue an approval or send an Approve button that can never work; the
// run records why, and keeps the branch so the operator can open it by hand.
func TestProposalWithoutAPullRequestQueuesNoApproval(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "evolve", "skill.toml"), "name = \"evolve\"\nwrite_scope = \"skills\"\nrole = \"thinker\"\n")
	mustWrite(t, filepath.Join(root, "skills", "evolve", "SKILL.md"), "# evolve\n")
	initRepo(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Maintenance.AllowPRs = true
	cfg.Skills["evolve"] = config.SkillConfig{Enabled: true, WriteScope: "skills", Role: "thinker"}
	rec, _ := Run(context.Background(), cfg, Options{Skill: "evolve", NoScore: true, NoNotify: true}, Deps{
		OMP:    &fakeOMP{writeOK: filepath.Join(root, "skills", "evolve", "SKILL.md"), text: "EVOLVE_OK"},
		Git:    failedPRGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 18, 0, 0, 0, time.UTC) },
	})
	if rec == nil {
		t.Fatal("no record")
	}
	if rec.Approval != nil {
		t.Fatalf("an approval was queued for a pull request that does not exist: %+v", rec.Approval)
	}
	if !strings.Contains(rec.Error, "opening the pull request failed") || !strings.Contains(rec.Error, "HTTP 403") || strings.Contains(rec.Error, "propose: propose:") {
		t.Fatalf("the cause is missing from the record: %q", rec.Error)
	}
	if !strings.HasSuffix(rec.ProposalURL, "/tree/aeon/evolve-x") {
		t.Fatalf("the pushed branch is not recorded: %q", rec.ProposalURL)
	}
}
