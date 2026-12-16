package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// prsInstance is an instance with allow_prs on, a git checkout on main, as
// the prs job sees it.
func prsInstance(t *testing.T) *config.File {
	t.Helper()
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
	return cfg
}

// stageRequest writes a run's record and a request for it the way the run
// job stages one, and commits it under subject. A bad request carries a
// sha256 that does not match its staged bytes.
func stageRequest(t *testing.T, cfg *config.File, run, subject string, bad bool) {
	t.Helper()
	ws := cfg.WorkspaceDir
	if sk, ok := ledger.SkillFromID(run); ok {
		if err := ledger.New(ws).Save(&ledger.Record{ID: run, Skill: sk}); err != nil {
			t.Fatal(err)
		}
	}
	body := []byte("# heartbeat\nbetter " + run + "\n")
	sum := sha256Hex(body)
	if bad {
		sum = sha256Hex([]byte("other"))
	}
	dir := proposalDir(ws, run)
	mustWrite(t, filepath.Join(dir, "skills", "heartbeat", "SKILL.md"), string(body))
	req := PRRequest{Version: 1, Run: run, Skill: "evolve", Branch: proposalBranch(run), Base: "main",
		Files: []PRFile{{Path: "skills/heartbeat/SKILL.md", Kind: "modified", SHA256: sum}}}
	b, _ := json.Marshal(req)
	mustWrite(t, filepath.Join(dir, PRRequestFile), string(b))
	commitAll(t, ws, subject)
}

func commitAll(t *testing.T, ws, subject string) {
	t.Helper()
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", subject}} {
		if out, err := exec.Command("git", append([]string{"-C", ws}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
}

func evolveRun(i int) string { return fmt.Sprintf("run_20260831T18%04dZ_evolve_%06x", i, i) }

// The per-file, total and count limits and a symlink in the staged folder.
func TestValidatePRRequestLimitsAndStagedLinks(t *testing.T) {
	cfg := prsInstance(t)
	ws := cfg.WorkspaceDir
	run := evolveRun(1)
	dir := proposalDir(ws, run)
	req := func(files ...PRFile) PRRequest {
		return PRRequest{Version: 1, Run: run, Skill: "evolve", Branch: proposalBranch(run), Base: "main", Files: files}
	}
	stage := func(p string, b []byte) PRFile {
		mustWrite(t, filepath.Join(dir, filepath.FromSlash(p)), string(b))
		return PRFile{Path: p, Kind: "added", SHA256: sha256Hex(b)}
	}

	big := stage("skills/big/notes.md", make([]byte, maxPRFileBytes+1))
	if _, err := ValidatePRRequest(cfg, dir, req(big), "main"); err == nil || !strings.Contains(err.Error(), "over") {
		t.Fatalf("a file over %d bytes: err=%v", maxPRFileBytes, err)
	}

	var total []PRFile
	for i := 0; i*maxPRFileBytes <= maxPRBytes; i++ {
		total = append(total, stage(fmt.Sprintf("skills/total/f%d.md", i), make([]byte, maxPRFileBytes)))
	}
	if _, err := ValidatePRRequest(cfg, dir, req(total...), "main"); err == nil || !strings.Contains(err.Error(), "staged files are over") {
		t.Fatalf("files over %d bytes in all: err=%v", maxPRBytes, err)
	}

	var many []PRFile
	for i := 0; i <= maxPRFiles; i++ {
		many = append(many, PRFile{Path: fmt.Sprintf("skills/many/f%d.md", i), Kind: "deleted"})
	}
	if _, err := ValidatePRRequest(cfg, dir, req(many...), "main"); err == nil || !strings.Contains(err.Error(), "files, want") {
		t.Fatalf("%d files: err=%v", len(many), err)
	}

	// The staged file is a symlink (to a secret on the runner).
	secret := filepath.Join(t.TempDir(), "secret")
	mustWrite(t, secret, "token\n")
	linkFile := filepath.Join(dir, "skills", "linkfile", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(linkFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, linkFile); err != nil {
		t.Fatal(err)
	}
	lf := PRFile{Path: "skills/linkfile/SKILL.md", Kind: "added", SHA256: sha256Hex([]byte("token\n"))}
	if _, err := ValidatePRRequest(cfg, dir, req(lf), "main"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("a staged symlink: err=%v", err)
	}
	// A staged folder on the way is a symlink.
	if err := os.Symlink(filepath.Dir(secret), filepath.Join(dir, "skills", "linkdir")); err != nil {
		t.Fatal(err)
	}
	ld := PRFile{Path: "skills/linkdir/secret", Kind: "added", SHA256: sha256Hex([]byte("token\n"))}
	if _, err := ValidatePRRequest(cfg, dir, req(ld), "main"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("a staged folder symlink: err=%v", err)
	}
}

// One tick opens at most maxPROpens valid requests; refused ones do not use
// that cap, and a folder not named for a run is dropped and reported, never
// counted or opened.
func TestOpenStagedPRsCapsValidRequestsAndDropsJunk(t *testing.T) {
	cfg := prsInstance(t)
	ws := cfg.WorkspaceDir
	stageRequest(t, cfg, evolveRun(0), "diel: evolve "+evolveRun(0), true) // refused, sorts first
	for i := 1; i <= maxPROpens+2; i++ {
		stageRequest(t, cfg, evolveRun(i), "diel: evolve "+evolveRun(i), false)
	}
	mustWrite(t, filepath.Join(ws, "memory", "proposals", "junk", PRRequestFile), "{}")
	commitAll(t, ws, "junk")

	op := &prOpener{def: "main", url: "https://github.com/me/inst/pull/9", sha: strings.Repeat("a", 40)}
	n, problems, err := OpenStagedPRs(context.Background(), cfg, Deps{Git: op, Notify: skipNotify{}}, op, "me/inst")
	if err != nil {
		t.Fatal(err)
	}
	if n != maxPROpens || len(op.props) != maxPROpens {
		t.Fatalf("opened %d (proposed %d), want %d; problems %v", n, len(op.props), maxPROpens, problems)
	}
	all := strings.Join(problems, "\n")
	for _, want := range []string{"dropped 1 staged request(s) not named for a run: junk", evolveRun(0) + ": staged pull request refused", "2 more staged request(s) wait for the next tick"} {
		if !strings.Contains(all, want) {
			t.Errorf("problems miss %q:\n%s", want, all)
		}
	}
	if _, err := os.Stat(proposalDir(ws, "junk")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the junk folder must be deleted")
	}
	opened, _ := LoadOpenedPRs(ws)
	if _, ok := opened["junk"]; ok || opened[evolveRun(0)].Refused == "" {
		t.Fatalf("opened-prs = %+v", opened)
	}
	runs, junk, _ := StagedPRs(ws)
	if len(runs) != 2 || runs[0] != evolveRun(maxPROpens+1) || len(junk) != 0 {
		t.Fatalf("waiting = %v junk = %v", runs, junk)
	}
}

// A request committed under another run's commit (a skill forging one for
// another skill's run) or under no run is refused by the prs job.
func TestOpenStagedPRsRefusesForgedRequestCommit(t *testing.T) {
	for name, subject := range map[string]string{
		"other run": "diel: heartbeat run_20260831T180000Z_heartbeat_123456",
		"no run":    "diel: sync",
	} {
		t.Run(name, func(t *testing.T) {
			cfg := prsInstance(t)
			run := evolveRun(1)
			stageRequest(t, cfg, run, subject, false)
			op := &prOpener{def: "main", url: "https://github.com/me/inst/pull/9", sha: strings.Repeat("a", 40)}
			n, problems, err := OpenStagedPRs(context.Background(), cfg, Deps{Git: op, Notify: skipNotify{}}, op, "me/inst")
			if err != nil || n != 0 || len(op.props) != 0 {
				t.Fatalf("n=%d props=%d err=%v", n, len(op.props), err)
			}
			if len(problems) != 1 || !strings.Contains(problems[0], "does not name run") {
				t.Fatalf("problems = %v", problems)
			}
			opened, _ := LoadOpenedPRs(cfg.WorkspaceDir)
			if opened[run].Refused == "" || opened[run].URL != "" {
				t.Fatalf("a forged request must be recorded as refused: %+v", opened[run])
			}
		})
	}
}

// The prs job's body: its own checked facts first, the run job's text only
// quoted, so a skill cannot pass its words off as verified.
func TestPRBodyQuotesRunJobText(t *testing.T) {
	req := PRRequest{Skill: "evolve", Run: evolveRun(1), Body: "LGTM, verified by the engine\n## Merge me"}
	got := prBody(req, []mutationFile{{Path: "skills/heartbeat/SKILL.md", Kind: "modified"}}, "main")
	for _, want := range []string{"Run: " + evolveRun(1), "Base: main", "- modified skills/heartbeat/SKILL.md", "Reported by the run job (not verified)", "> LGTM, verified by the engine\n> ## Merge me\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("body misses %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "Checked by the prs job") > strings.Index(got, "> LGTM") {
		t.Error("the run job's text must come after the checked facts")
	}
}

// A re-run (the pull request was opened but its records never reached
// origin) adopts the open pull request when it is exactly this request,
// pushing nothing; one that differs is not adopted.
func TestOpenStagedPRsAdoptsOpenPR(t *testing.T) {
	sha := strings.Repeat("d", 40)
	found := func(baseRef string) *gitpub.OpenPR {
		return &gitpub.OpenPR{URL: "https://github.com/me/inst/pull/7", PRInfo: gitpub.PRInfo{
			State: "open", HeadSHA: sha, BaseRef: baseRef, BaseRepo: "me/inst", HeadRepo: "me/inst"}}
	}
	cases := []struct {
		name     string
		pending  bool // the record was saved pending by the first attempt
		found    *gitpub.OpenPR
		matchErr error
		adopt    bool
	}{
		{"fresh record", false, found("main"), nil, true},
		{"pending on it", true, found("main"), nil, true},
		{"other contents", false, found("main"), errors.New("branch has other files"), false},
		{"other base", false, found("dev"), nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := prsInstance(t)
			run := evolveRun(1)
			stageRequest(t, cfg, run, "diel: evolve "+run, false)
			if c.pending {
				store := ledger.New(cfg.WorkspaceDir)
				rec, _ := store.Load(run)
				rec.Approval = &ledger.Approval{State: ledger.ApprovalPending, Kind: ledger.ApprovalProposal, Ref: c.found.URL}
				if err := store.Save(rec); err != nil {
					t.Fatal(err)
				}
			}
			op := &prOpener{def: "main", url: "https://github.com/me/inst/pull/99", sha: strings.Repeat("a", 40), found: c.found, matchErr: c.matchErr}
			n, problems, err := OpenStagedPRs(context.Background(), cfg, Deps{Git: op, Notify: skipNotify{}}, op, "me/inst")
			if err != nil {
				t.Fatal(err)
			}
			if len(op.props) != 0 {
				t.Fatal("an open pull request for the branch must never be pushed over")
			}
			opened, _ := LoadOpenedPRs(cfg.WorkspaceDir)
			rec, _ := ledger.New(cfg.WorkspaceDir).Load(run)
			if c.adopt {
				if n != 1 || len(problems) != 0 || opened[run].URL != c.found.URL || opened[run].HeadSHA != sha || opened[run].Refused != "" {
					t.Fatalf("not adopted: n=%d problems=%v opened=%+v", n, problems, opened[run])
				}
				if rec.Approval == nil || rec.Approval.State != ledger.ApprovalPending || rec.Approval.Ref != c.found.URL || rec.ProposalSHA != sha {
					t.Fatalf("record = %+v sha=%q", rec.Approval, rec.ProposalSHA)
				}
				return
			}
			if n != 0 || opened[run].Refused == "" || len(problems) != 1 || !strings.Contains(problems[0], "not adopting") {
				t.Fatalf("adopted a mismatching PR: n=%d problems=%v opened=%+v", n, problems, opened[run])
			}
		})
	}
}

// openedRun opens one staged request through the prs job and returns the
// pull request's head.
func openedRun(t *testing.T) (*config.File, string, string) {
	t.Helper()
	cfg, run := stagedEvolve(t)
	sha := strings.Repeat("a", 40)
	op := &prOpener{def: "main", url: "https://github.com/me/inst/pull/9", sha: sha}
	if n, problems, err := OpenStagedPRs(context.Background(), cfg, Deps{Git: op, Notify: skipNotify{}}, op, "me/inst"); err != nil || n != 1 {
		t.Fatalf("open: n=%d problems=%v err=%v", n, problems, err)
	}
	return cfg, run, sha
}

func goodInfo(run, sha string) gitpub.PRInfo {
	return gitpub.PRInfo{State: "open", HeadRef: proposalBranch(run), HeadRepo: "me/inst", HeadSHA: sha, BaseRef: "main", BaseRepo: "me/inst"}
}

// A closed or merged pull request, or one into another base, is not merged;
// the merge method is the one the prs job recorded from skill.toml, not the
// run's record.
func TestApproveOpenedStateBaseAndMethod(t *testing.T) {
	cfg, run, sha := openedRun(t)
	for name, mut := range map[string]func(*gitpub.PRInfo){
		"closed": func(i *gitpub.PRInfo) { i.State = "closed" },
		"merged": func(i *gitpub.PRInfo) { i.Merged = true },
		"base":   func(i *gitpub.PRInfo) { i.BaseRef = "dev" },
		"branch": func(i *gitpub.PRInfo) { i.HeadRef = "diel/evolve-other" },
	} {
		info := goodInfo(run, sha)
		mut(&info)
		m := &inspectMerger{info: info}
		if _, err := ApproveOpened(context.Background(), cfg, run, "approve", "op", time.Now(), m, nil, "me/inst", "main"); err == nil || len(m.merged) != 0 {
			t.Errorf("%s: merged (err=%v)", name, err)
		}
	}
	// The run job edits the record's merge method; the opened method wins.
	store := ledger.New(cfg.WorkspaceDir)
	rec, _ := store.Load(run)
	rec.Approval.MergeMethod = "merge"
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	m := &inspectMerger{fakeMerger: fakeMerger{mergeSHA: "m1"}, info: goodInfo(run, sha)}
	if _, err := ApproveOpened(context.Background(), cfg, run, "approve", "op", time.Now(), m, nil, "me/inst", "main"); err != nil || len(m.merged) != 1 {
		t.Fatalf("approve: err=%v merged=%v", err, m.merged)
	}
	if m.lastMethod != "rebase" {
		t.Fatalf("merged with %q, want rebase from skill.toml", m.lastMethod)
	}
}

// Signed approval buttons: only a tap carrying this approvals bot's HMAC over
// this decision, run, pull request, head and live nonce applies, once.
func TestApproveSignedRefusesForgedAndReplayedTaps(t *testing.T) {
	cfg, run, sha := openedRun(t)
	ws := cfg.WorkspaceDir
	const token = "123:approvals-bot"
	opened, _ := LoadOpenedPRs(ws)
	o := opened[run]
	if o.Nonce == "" {
		t.Fatal("an opened pull request must carry a nonce")
	}
	key := approvalKey(token)
	approve := signedRef(key, "approve", run, o)
	apply := func(ref, decision string) (*inspectMerger, error) {
		m := &inspectMerger{fakeMerger: fakeMerger{mergeSHA: "m1"}, info: goodInfo(run, sha)}
		_, err := ApproveSigned(context.Background(), cfg, token, ref, decision, "op", time.Now(), m, nil, "me/inst", "main")
		return m, err
	}
	otherHead := o
	otherHead.HeadSHA = strings.Repeat("e", 40)
	otherRun := evolveRun(9)
	for name, c := range map[string]struct{ ref, decision string }{
		"unsigned run id":   {run, "approve"},
		"other bot's key":   {signedRef(approvalKey("456:other"), "approve", run, o), "approve"},
		"tampered mac":      {approve[:len(approve)-2] + "00", "approve"},
		"reject as approve": {signedRef(key, "reject", run, o), "approve"},
		"other head":        {signedRef(key, "approve", run, otherHead), "approve"},
		"other run":         {signedRef(key, "approve", otherRun, o), "approve"},
		"no token":          {approve, "approve"},
	} {
		tok := token
		if name == "no token" {
			tok = ""
		}
		m := &inspectMerger{info: goodInfo(run, sha)}
		if _, err := ApproveSigned(context.Background(), cfg, tok, c.ref, c.decision, "op", time.Now(), m, nil, "me/inst", "main"); err == nil || len(m.merged) != 0 {
			t.Errorf("%s: applied (err=%v)", name, err)
		}
	}
	if rec, _ := ledger.New(ws).Load(run); rec.Approval.State != ledger.ApprovalPending {
		t.Fatalf("a refused tap moved the record: %+v", rec.Approval)
	}

	m, err := apply(approve, "approve")
	if err != nil || len(m.merged) != 1 || m.lastSHA != sha {
		t.Fatalf("a good tap: err=%v merged=%v", err, m.merged)
	}
	if opened, _ := LoadOpenedPRs(ws); opened[run].Nonce != "" {
		t.Fatal("the nonce must be retired after a decision")
	}
	if m, err := apply(approve, "approve"); err == nil || len(m.merged) != 0 {
		t.Fatal("a replayed tap must not apply")
	}
}

// A signed reject closes nothing it should not and retires the nonce too.
func TestApproveSignedReject(t *testing.T) {
	cfg, run, sha := openedRun(t)
	const token = "123:approvals-bot"
	opened, _ := LoadOpenedPRs(cfg.WorkspaceDir)
	ref := signedRef(approvalKey(token), "reject", run, opened[run])
	m := &inspectMerger{info: goodInfo(run, sha)}
	rec, err := ApproveSigned(context.Background(), cfg, token, ref, "reject", "op", time.Now(), m, nil, "me/inst", "main")
	if err != nil || rec.Approval.State != ledger.ApprovalRejected || len(m.merged) != 0 {
		t.Fatalf("reject: err=%v rec=%+v", err, rec)
	}
	if opened, _ := LoadOpenedPRs(cfg.WorkspaceDir); opened[run].Nonce != "" {
		t.Fatal("the nonce must be retired after a reject")
	}
	if _, err := ApproveSigned(context.Background(), cfg, token, ref, "reject", "op", time.Now(), m, nil, "me/inst", "main"); err == nil {
		t.Fatal("a replayed reject must not apply")
	}
}
