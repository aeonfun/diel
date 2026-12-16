package runner

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/gitpub"
	"github.com/aeonfun/diel/internal/ledger"
)

// prOpener is a PROpener that records what it would push and open.
type prOpener struct {
	gateGit
	props   []gitpub.Proposal
	staged  map[string]string // path -> bytes in the checkout when Propose ran
	def     string
	url     string
	sha     string
	propErr error
	// found is an open pull request FindOpenPR reports; matchErr what
	// BranchMatches says about it.
	found    *gitpub.OpenPR
	matchErr error
}

func (o *prOpener) Propose(ws string, p gitpub.Proposal) (string, error) {
	o.props = append(o.props, p)
	o.staged = map[string]string{}
	for _, path := range p.Paths {
		b, _ := os.ReadFile(filepath.Join(ws, filepath.FromSlash(path)))
		o.staged[path] = string(b)
	}
	return o.url, o.propErr
}
func (o *prOpener) BranchSHA(string, string) (string, error) { return o.sha, nil }
func (o *prOpener) DefaultBranch(context.Context, string) (string, error) {
	return o.def, nil
}
func (o *prOpener) FindOpenPR(context.Context, string, string) (gitpub.OpenPR, bool, error) {
	if o.found == nil {
		return gitpub.OpenPR{}, false, nil
	}
	return *o.found, true, nil
}
func (o *prOpener) BranchMatches(string, string, string, map[string][]byte) error { return o.matchErr }

// commitStaged commits a run's staged proposal under subject, the way the
// engine's commit for that run (or a skill's forged one) carries it.
func commitStaged(t *testing.T, ws, subject string) {
	t.Helper()
	for _, args := range [][]string{{"add", "-A", "memory/proposals"}, {"commit", "-q", "-m", subject}} {
		if out, err := exec.Command("git", append([]string{"-C", ws}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
}

// inspectMerger is a fakeMerger that also answers InspectPR.
type inspectMerger struct {
	fakeMerger
	info gitpub.PRInfo
}

func (m *inspectMerger) InspectPR(string, string) (gitpub.PRInfo, error) { return m.info, nil }

func gitInit(t *testing.T, root string) {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.email", "d@users.noreply.github.com"},
		{"config", "user.name", "d"},
		{"add", "-A"},
		{"commit", "-q", "-m", "seed"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
}

// stagedEvolve runs evolve in a deferred publish (the Actions run job): the
// proposal is staged as a request, no pull request is opened.
func stagedEvolve(t *testing.T) (*config.File, string) {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv(PublishEnv, PublishDefer)
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "evolve", "skill.toml"), "name = \"evolve\"\nwrite_scope = \"skills\"\nrole = \"thinker\"\nmerge_method = \"rebase\"\n")
	mustWrite(t, filepath.Join(root, "skills", "evolve", "SKILL.md"), "# evolve\n")
	gitInit(t, root)
	cfg, err := config.Load(filepath.Join(root, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Maintenance.AllowPRs = true
	cfg.Skills["evolve"] = config.SkillConfig{Enabled: true, WriteScope: "skills", Role: "thinker"}
	git := &gateGit{}
	fake := &fakeOMP{writeOK: filepath.Join(root, "skills", "heartbeat", "SKILL.md"), text: "EVOLVE_OK"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "evolve", NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: git, Notify: skipNotify{},
		Now: func() time.Time { return time.Date(2026, 8, 31, 18, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if git.proposals != 0 {
		t.Fatal("the run job must not push or open a pull request in a deferred publish")
	}
	commitStaged(t, root, "diel: evolve "+rec.ID)
	if rec.Approval != nil || !strings.HasPrefix(rec.ProposalURL, "memory/proposals/") {
		t.Fatalf("a staged proposal has no approval yet: url=%q approval=%+v err=%q", rec.ProposalURL, rec.Approval, rec.Error)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "skills", "heartbeat", "SKILL.md")); string(b) == "HEARTBEAT_OK\n" {
		t.Fatal("the checkout must be restored after staging")
	}
	return cfg, rec.ID
}

func TestStagedPullRequestRoundTrip(t *testing.T) {
	cfg, run := stagedEvolve(t)
	ws := cfg.WorkspaceDir
	raw, err := os.ReadFile(filepath.Join(proposalDir(ws, run), PRRequestFile))
	if err != nil {
		t.Fatal(err)
	}
	var req PRRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	if req.Branch != "diel/evolve-"+run || req.Base != "main" || req.Skill != "evolve" || len(req.Files) != 1 || req.Files[0].Path != "skills/heartbeat/SKILL.md" {
		t.Fatalf("request = %+v", req)
	}
	if staged, _, _ := StagedPRs(ws); len(staged) != 1 || staged[0] != run {
		t.Fatalf("StagedPRs = %v", staged)
	}

	sha := strings.Repeat("a", 40)
	op := &prOpener{def: "main", url: "https://github.com/me/inst/pull/9", sha: sha}
	n, problems, err := OpenStagedPRs(context.Background(), cfg, Deps{Git: op, Notify: skipNotify{}}, op, "me/inst")
	if err != nil || n != 1 || len(problems) != 0 {
		t.Fatalf("open: n=%d problems=%v err=%v", n, problems, err)
	}
	if len(op.props) != 1 || op.props[0].Branch != "diel/evolve-"+run || op.props[0].Title != "diel: evolve "+run {
		t.Fatalf("proposal = %+v", op.props)
	}
	if op.staged["skills/heartbeat/SKILL.md"] != "HEARTBEAT_OK\n" {
		t.Fatalf("Propose must see the staged bytes in the checkout: %q", op.staged)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "skills", "heartbeat", "SKILL.md")); string(b) == "HEARTBEAT_OK\n" {
		t.Fatal("the checkout must be restored after Propose")
	}
	rec, err := ledger.New(ws).Load(run)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Approval == nil || rec.Approval.State != ledger.ApprovalPending || rec.Approval.Ref != op.url || rec.ProposalSHA != sha || rec.Approval.MergeMethod != "rebase" {
		t.Fatalf("record not pending on the opened PR: %+v sha=%q", rec.Approval, rec.ProposalSHA)
	}
	opened, _ := LoadOpenedPRs(ws)
	if opened[run].URL != op.url || opened[run].HeadSHA != sha {
		t.Fatalf("opened = %+v", opened)
	}
	if staged, _, _ := StagedPRs(ws); len(staged) != 0 {
		t.Fatalf("an opened request must not be opened again: %v", staged)
	}

	// The approval merges it, pinned to the pushed head, after GitHub
	// shows the same branch, head and base.
	good := gitpub.PRInfo{State: "open", HeadRef: "diel/evolve-" + run, HeadRepo: "me/inst", HeadSHA: sha, BaseRef: "main", BaseRepo: "me/inst"}
	m := &inspectMerger{fakeMerger: fakeMerger{mergeSHA: "m1"}, info: good}
	moved := good
	moved.HeadSHA = strings.Repeat("b", 40)
	m2 := &inspectMerger{info: moved}
	if _, err := ApproveOpened(context.Background(), cfg, run, "approve", "op", time.Now(), m2, nil, "me/inst", "main"); err == nil || len(m2.merged) != 0 {
		t.Fatal("a moved head must not merge")
	}
	fork := good
	fork.HeadRepo = "evil/inst"
	m3 := &inspectMerger{info: fork}
	if _, err := ApproveOpened(context.Background(), cfg, run, "approve", "op", time.Now(), m3, nil, "me/inst", "main"); err == nil || len(m3.merged) != 0 {
		t.Fatal("a head from another repository must not merge")
	}
	rec2, err := ApproveOpened(context.Background(), cfg, run, "approve", "op", time.Now(), m, nil, "me/inst", "main")
	if err != nil || len(m.merged) != 1 || m.lastSHA != sha || rec2.Approval.State != ledger.ApprovalApproved {
		t.Fatalf("approve: err=%v merged=%v sha=%q", err, m.merged, m.lastSHA)
	}
}

// A pull request the engine did not open (a record a skill edited to point at
// another PR) is never merged by the prs job; a reject is still recorded,
// without closing anything.
func TestApproveOpenedRefusesOtherPullRequests(t *testing.T) {
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	store := ledger.New(root)
	sha := strings.Repeat("c", 40)
	rec := &ledger.Record{ID: "run_20260831T180000Z_heartbeat_abcdef", Skill: "heartbeat", ProposalSHA: sha,
		Approval: &ledger.Approval{State: ledger.ApprovalPending, Kind: ledger.ApprovalProposal, Ref: "https://github.com/me/inst/pull/3", PinHead: true}}
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	info := gitpub.PRInfo{State: "open", HeadRef: "diel/evolve-" + rec.ID, HeadRepo: "me/inst", HeadSHA: sha, BaseRef: "main", BaseRepo: "me/inst"}
	m := &inspectMerger{info: info}
	if _, err := ApproveOpened(context.Background(), cfg, rec.ID, "approve", "op", time.Now(), m, nil, "me/inst", "main"); err == nil || !strings.Contains(err.Error(), "did not open") || len(m.merged) != 0 {
		t.Fatalf("approve of a PR not in %s: err=%v merged=%v", OpenedPRsFile, err, m.merged)
	}
	// Listed, but the record points at another pull request.
	if err := saveOpenedPRs(root, map[string]OpenedPR{rec.ID: {URL: "https://github.com/me/inst/pull/4", Branch: "diel/evolve-" + rec.ID, HeadSHA: sha}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ApproveOpened(context.Background(), cfg, rec.ID, "approve", "op", time.Now(), m, nil, "me/inst", "main"); err == nil || len(m.merged) != 0 {
		t.Fatal("a record that does not match the opened PR must not merge")
	}
	got, err := ApproveOpened(context.Background(), cfg, rec.ID, "reject", "op", time.Now(), m, nil, "me/inst", "main")
	if err != nil || got.Approval.State != ledger.ApprovalRejected || len(m.closed) != 0 {
		t.Fatalf("reject: err=%v closed=%v", err, m.closed)
	}
}

func TestValidatePRRequest(t *testing.T) {
	root := t.TempDir()
	writeInstance(t, root)
	if err := os.Symlink(filepath.Join(root, "memory"), filepath.Join(root, "skills", "linked")); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(root, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Maintenance.AllowPRs = true
	run := "run_20260831T180000Z_evolve_abcdef"
	dir := proposalDir(root, run)
	body := []byte("# heartbeat\nbetter\n")
	mustWrite(t, filepath.Join(dir, "skills", "heartbeat", "SKILL.md"), string(body))
	good := func() PRRequest {
		return PRRequest{Version: 1, Run: run, Skill: "evolve", Branch: "diel/evolve-" + run, Base: "main",
			Files: []PRFile{{Path: "skills/heartbeat/SKILL.md", Kind: "modified", SHA256: sha256Hex(body)}}}
	}
	if _, err := ValidatePRRequest(cfg, dir, good(), "main"); err != nil {
		t.Fatalf("a good request was refused: %v", err)
	}
	cases := map[string]func(*PRRequest){
		"other branch":     func(r *PRRequest) { r.Branch = "main" },
		"other base":       func(r *PRRequest) { r.Base = "dev" },
		"other skill":      func(r *PRRequest) { r.Skill = "heartbeat" },
		"workflow":         func(r *PRRequest) { r.Files[0].Path = ".github/workflows/diel.yml" },
		"gitattributes":    func(r *PRRequest) { r.Files[0].Path = "skills/heartbeat/.gitattributes" },
		"memory":           func(r *PRRequest) { r.Files[0].Path = "memory/MEMORY.md" },
		"climb":            func(r *PRRequest) { r.Files[0].Path = "skills/../memory/x" },
		"absolute":         func(r *PRRequest) { r.Files[0].Path = "/etc/passwd" },
		"through symlink":  func(r *PRRequest) { r.Files[0].Path = "skills/linked/x.md" },
		"hash":             func(r *PRRequest) { r.Files[0].SHA256 = sha256Hex([]byte("other")) },
		"kind":             func(r *PRRequest) { r.Files[0].Kind = "renamed" },
		"no files":         func(r *PRRequest) { r.Files = nil },
		"twice":            func(r *PRRequest) { r.Files = append(r.Files, r.Files[0]) },
		"body too big":     func(r *PRRequest) { r.Body = strings.Repeat("x", maxPRBody+1) },
		"missing staged":   func(r *PRRequest) { r.Files[0].Path = "skills/heartbeat/other.md" },
		"version":          func(r *PRRequest) { r.Version = 2 },
		"run in other dir": func(r *PRRequest) { r.Run = "run_20260831T180000Z_evolve_000000"; r.Branch = "diel/evolve-" + r.Run },
	}
	for name, mut := range cases {
		r := good()
		mut(&r)
		if _, err := ValidatePRRequest(cfg, dir, r, "main"); err == nil {
			t.Errorf("%s: refused nothing", name)
		}
	}
	cfg.Maintenance.AllowPRs = false
	if _, err := ValidatePRRequest(cfg, dir, good(), "main"); err == nil {
		t.Error("allow_prs off must refuse")
	}
}

// A run job bundle cannot add a pull request to the list the prs job keeps.
func TestRunJobMayNotWriteOpenedPRs(t *testing.T) {
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "diel.toml"))
	if err != nil {
		t.Fatal(err)
	}
	check := runJobMayPublish(cfg)
	if err := check(gitpub.BundleCommit{Subject: "diel: sync", Changes: []gitpub.BundleChange{{Path: OpenedPRsFile}}}); err == nil {
		t.Fatal("a run job commit wrote " + OpenedPRsFile)
	}
	run := "run_20260831T180000Z_evolve_abcdef"
	if err := check(gitpub.BundleCommit{Subject: "diel: evolve " + run, Changes: []gitpub.BundleChange{{Path: "memory/proposals/" + run + "/" + PRRequestFile}}}); err != nil {
		t.Fatalf("a staged request must publish: %v", err)
	}
	// Another run's commit (a skill's forged one) cannot stage it.
	other := "run_20260831T180000Z_heartbeat_123456"
	if err := check(gitpub.BundleCommit{Subject: "diel: heartbeat " + other, Changes: []gitpub.BundleChange{{Path: "memory/proposals/" + run + "/" + PRRequestFile}}}); err == nil {
		t.Fatal("a commit of another run staged a request")
	}
	if err := check(gitpub.BundleCommit{Subject: "diel: sync", Changes: []gitpub.BundleChange{{Path: "memory/proposals/" + run + "/" + PRRequestFile}}}); err == nil {
		t.Fatal("a commit naming no run staged a request")
	}
}
