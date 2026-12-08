package outbound_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/outbound"
	"github.com/aeonfun/aeon-next/internal/statesync"
)

// These tests run the dispatcher against real git: a bare origin and several
// clones standing for the owner processes (an Actions job, a re-run of it, a
// daemon checkout). Only a send whose claim fast-forwarded origin goes out.

const gitDraft = `---
repo: acme/widget
severity: high
confidence: high
channel: pvr
title: "Widget: handler skips the auth check"
status: pending-operator-send
---

<!-- REPORT-BODY-START -->
The handler skips the auth check.
<!-- REPORT-BODY-END -->
`

type okNotify struct{}

func (okNotify) Send(context.Context, channels.Message) channels.Result {
	return channels.Result{Status: channels.StatusDelivered}
}

type countSender struct{ n int }

func (c *countSender) Send(context.Context, outbound.Request, string) (string, error) {
	c.n++
	return "GHSA-aaaa-bbbb-cccc", nil
}

var at = time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func gitEnv(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	t.Setenv("GITHUB_ACTIONS", "")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
}

func clone(t *testing.T, origin string) *config.File {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "ws")
	git(t, filepath.Dir(dir), "clone", "-q", origin, dir)
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// commitPush commits everything and pushes, as the engine's own sync would.
func commitPush(t *testing.T, cfg *config.File, msg string) {
	t.Helper()
	git(t, cfg.WorkspaceDir, "add", "-A")
	git(t, cfg.WorkspaceDir, "commit", "-q", "-m", msg)
	git(t, cfg.WorkspaceDir, "push", "-q", "origin", "main")
}

func stage(t *testing.T, cfg *config.File, id string) {
	t.Helper()
	p := filepath.Join(cfg.WorkspaceDir, filepath.FromSlash(outbound.DraftDir), id+".md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(strings.Replace(gitDraft, "skips the auth check.", "skips the auth check in "+id+".", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

var testEnv = map[string]string{"GH_GLOBAL": "ghp-test-pat-value", outbound.KeyEnv: "test-outbound-key-0123456789abcdef0123"}

func deps(cfg *config.File, s outbound.Sender, sync outbound.Sync) outbound.Deps {
	return outbound.Deps{
		Notify: okNotify{}, Sender: s, Sync: sync,
		Now:    func() time.Time { return at },
		Getenv: func(k string) string { return testEnv[k] },
		GOOS:   "darwin",
	}
}

func signer(t *testing.T) *outbound.Signer {
	t.Helper()
	s, err := outbound.NewSigner(func(k string) string { return testEnv[k] })
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func realSync(cfg *config.File) outbound.GitSync {
	return outbound.GitSync{Workspace: cfg.WorkspaceDir, PullFn: func() error {
		return gitpub.Git{}.PullResolving(cfg.WorkspaceDir, (&statesync.Resolver{}).Resolve)
	}}
}

// staleSync never pulls: a checkout working from an old copy of origin.
func staleSync(cfg *config.File) outbound.GitSync {
	return outbound.GitSync{Workspace: cfg.WorkspaceDir, PullFn: func() error { return nil }}
}

// lostSync claims for real but never publishes the outcome: the job died
// right after the send.
type lostSync struct{ outbound.GitSync }

func (lostSync) Publish([]string, string) error { return errors.New("job lost") }

func approveAndPush(t *testing.T, cfg *config.File, id string) {
	t.Helper()
	if _, err := outbound.Card(context.Background(), cfg, deps(cfg, &countSender{}, nil)); err != nil {
		t.Fatal(err)
	}
	r, err := outbound.Load(cfg.WorkspaceDir, id)
	if err != nil || r == nil {
		t.Fatalf("no record for %s: %v", id, err)
	}
	if _, err := outbound.DecideID(cfg, signer(t), id, "approve", "operator", r.Hash[:8], false, at); err != nil {
		t.Fatal(err)
	}
	commitPush(t, cfg, "approve "+id)
}

func originState(t *testing.T, origin, id string) string {
	t.Helper()
	cfg := clone(t, origin)
	r, err := outbound.Load(cfg.WorkspaceDir, id)
	if err != nil || r == nil {
		t.Fatalf("origin has no record %s: %v", id, err)
	}
	return r.State
}

func TestClaimOnOriginSendsOnce(t *testing.T) {
	gitEnv(t)
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	git(t, root, "init", "-q", "--bare", "-b", "main", origin)
	seed := filepath.Join(root, "seed")
	git(t, root, "clone", "-q", origin, seed)
	toml := "version = 1\n[security]\noutbound = \"approve\"\n[scheduler]\nowner = \"local\"\n[sandbox]\nmode = \"macos\"\n" +
		"[grants.disclose]\ncapabilities = [\"outbound_send\"]\ntargets = [\"acme/widget\"]\n"
	if err := os.WriteFile(filepath.Join(seed, "aeon.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, seed, "add", "-A")
	git(t, seed, "commit", "-q", "-m", "seed")
	git(t, seed, "push", "-q", "origin", "main")
	ctx := context.Background()

	// A sends; B is the same owner from a copy taken before the send (a
	// re-run job, a second owner checkout) and must not send again.
	a := clone(t, origin)
	stage(t, a, "one")
	approveAndPush(t, a, "one")
	b := clone(t, origin)
	sa, sb := &countSender{}, &countSender{}
	if n, err := outbound.Dispatch(ctx, a, deps(a, sa, realSync(a)), ""); err != nil || n != 1 {
		t.Fatalf("A sent %d (%v)", n, err)
	}
	if n, _ := outbound.Dispatch(ctx, b, deps(b, sb, staleSync(b)), ""); n != 0 || sb.n != 0 {
		t.Fatalf("a stale copy of the approval sent again: %d", sb.n)
	}
	if r, _ := outbound.Load(b.WorkspaceDir, "one"); r == nil || r.State != outbound.StateApproved || !strings.Contains(r.Held, "could not claim") {
		t.Fatalf("B after a refused claim: %+v", r)
	}
	if err := outbound.Commit(b, gitpub.Git{}, "hold"); err != nil {
		t.Fatal(err)
	}
	if n, _ := outbound.Dispatch(ctx, b, deps(b, sb, realSync(b)), ""); n != 0 || sb.n != 0 {
		t.Fatalf("B sent after pulling the send: %d", sb.n)
	}
	if got := originState(t, origin, "one"); got != outbound.StateSent {
		t.Fatalf("origin state %s, want sent", got)
	}

	// C claims and sends, then its job is lost before the outcome is
	// pushed: origin says sending, and a fresh owner checkout sends nothing.
	stage(t, a, "two")
	approveAndPush(t, a, "two")
	c := clone(t, origin)
	sc := &countSender{}
	if n, _ := outbound.Dispatch(ctx, c, deps(c, sc, lostSync{realSync(c)}), ""); n != 1 {
		t.Fatalf("C sent %d", n)
	}
	if got := originState(t, origin, "two"); got != outbound.StateSending {
		t.Fatalf("origin state after a lost job %s, want sending", got)
	}
	f := clone(t, origin)
	sf := &countSender{}
	for range 2 {
		if _, _, err := outbound.Tick(ctx, f, deps(f, sf, realSync(f))); err != nil {
			t.Fatal(err)
		}
	}
	if sf.n != 0 {
		t.Fatalf("a lost job's send went out again %d times", sf.n)
	}

	// A decline that reached origin before the claim wins, whether the owner
	// pulls it or holds a stale copy.
	stage(t, a, "three")
	if err := (gitpub.Git{}).Pull(a.WorkspaceDir); err != nil {
		t.Fatal(err)
	}
	approveAndPush(t, a, "three")
	e := clone(t, origin)
	if _, err := outbound.DecideID(a, signer(t), "three", "reject", "operator", "", false, at); err != nil {
		t.Fatal(err)
	}
	commitPush(t, a, "reject three")
	se := &countSender{}
	if n, _ := outbound.Dispatch(ctx, e, deps(e, se, staleSync(e)), ""); n != 0 || se.n != 0 {
		t.Fatal("a stale approval beat a decline already on origin")
	}
	g := clone(t, origin)
	if n, _ := outbound.Dispatch(ctx, g, deps(g, se, realSync(g)), ""); n != 0 || se.n != 0 {
		t.Fatal("sent a declined draft")
	}
	if got := originState(t, origin, "three"); got != outbound.StateDeclined {
		t.Fatalf("origin state %s, want declined", got)
	}
}

// A run that can push to origin puts a sent record back to approved, with
// the operator's signed decision and without its claim, and restores the
// draft: the owner finds the approval's tag in the record's git history and
// sends nothing.
func TestRolledBackRecordIsNotResent(t *testing.T) {
	gitEnv(t)
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	git(t, root, "init", "-q", "--bare", "-b", "main", origin)
	seed := filepath.Join(root, "seed")
	git(t, root, "clone", "-q", origin, seed)
	toml := "version = 1\n[security]\noutbound = \"approve\"\n[scheduler]\nowner = \"local\"\n[sandbox]\nmode = \"macos\"\n" +
		"[grants.disclose]\ncapabilities = [\"outbound_send\"]\ntargets = [\"acme/widget\"]\n"
	if err := os.WriteFile(filepath.Join(seed, "aeon.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, seed, "add", "-A")
	git(t, seed, "commit", "-q", "-m", "seed")
	git(t, seed, "push", "-q", "origin", "main")
	ctx := context.Background()

	a := clone(t, origin)
	stage(t, a, "one")
	approveAndPush(t, a, "one")
	approved, err := os.ReadFile(filepath.Join(a.WorkspaceDir, "memory", "outbound", "one.json"))
	if err != nil {
		t.Fatal(err)
	}
	draft, err := os.ReadFile(filepath.Join(a.WorkspaceDir, filepath.FromSlash(outbound.DraftDir), "one.md"))
	if err != nil {
		t.Fatal(err)
	}
	sa := &countSender{}
	if n, err := outbound.Dispatch(ctx, a, deps(a, sa, realSync(a)), ""); err != nil || n != 1 {
		t.Fatalf("first send: %d %v", n, err)
	}

	run := clone(t, origin)
	if err := os.WriteFile(filepath.Join(run.WorkspaceDir, "memory", "outbound", "one.json"), approved, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run.WorkspaceDir, filepath.FromSlash(outbound.DraftDir), "one.md"), draft, 0o644); err != nil {
		t.Fatal(err)
	}
	commitPush(t, run, "a run puts the approval back")

	owner := clone(t, origin)
	so := &countSender{}
	for range 2 {
		if _, _, err := outbound.Tick(ctx, owner, deps(owner, so, realSync(owner))); err != nil {
			t.Fatal(err)
		}
	}
	r, _ := outbound.Load(owner.WorkspaceDir, "one")
	if so.n != 0 || r == nil || !strings.Contains(r.Result, "git history") {
		t.Fatalf("a rolled back approval sent again (%d): %+v", so.n, r)
	}
}

// seedOrigin is a bare origin holding an approve-mode workspace owned
// locally (and sandboxed), with a grant for acme/widget.
func seedOrigin(t *testing.T) string {
	t.Helper()
	gitEnv(t)
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	git(t, root, "init", "-q", "--bare", "-b", "main", origin)
	seed := filepath.Join(root, "seed")
	git(t, root, "clone", "-q", origin, seed)
	toml := "version = 1\n[security]\noutbound = \"approve\"\n[scheduler]\nowner = \"local\"\n[sandbox]\nmode = \"macos\"\n" +
		"[grants.disclose]\ncapabilities = [\"outbound_send\"]\ntargets = [\"acme/widget\"]\n"
	if err := os.WriteFile(filepath.Join(seed, "aeon.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, seed, "add", "-A")
	git(t, seed, "commit", "-q", "-m", "seed")
	git(t, seed, "push", "-q", "origin", "main")
	return origin
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// A run that can push puts a sent record back to pending on the same card
// and restores the draft; the operator's old Send tap is read again (no job
// confirmed it). The card tag in git history refuses it: nothing is sent.
func TestReplayedTapAfterRecordResetIsRefused(t *testing.T) {
	origin := seedOrigin(t)
	ctx := context.Background()
	a := clone(t, origin)
	stage(t, a, "one")
	if _, err := outbound.Card(ctx, a, deps(a, &countSender{}, nil)); err != nil {
		t.Fatal(err)
	}
	commitPush(t, a, "card one")
	carded, _ := os.ReadFile(filepath.Join(a.WorkspaceDir, "memory", "outbound", "one.json"))
	draft, _ := os.ReadFile(filepath.Join(a.WorkspaceDir, filepath.FromSlash(outbound.DraftDir), "one.md"))
	r, _ := outbound.Load(a.WorkspaceDir, "one")
	tap := signer(t).CardToken(r.ID, r.Hash, r.CardNonce, "approve")
	used := outbound.GitSync{Workspace: a.WorkspaceDir}.Used
	if _, err := outbound.DecideToken(a, signer(t), used, tap, "approve", "operator", at); err != nil {
		t.Fatal(err)
	}
	sa := &countSender{}
	if n, err := outbound.Dispatch(ctx, a, deps(a, sa, realSync(a)), ""); err != nil || n != 1 {
		t.Fatalf("first send: %d %v", n, err)
	}

	run := clone(t, origin)
	_ = os.WriteFile(filepath.Join(run.WorkspaceDir, "memory", "outbound", "one.json"), carded, 0o644)
	_ = os.WriteFile(filepath.Join(run.WorkspaceDir, filepath.FromSlash(outbound.DraftDir), "one.md"), draft, 0o644)
	commitPush(t, run, "a run puts the card back")

	owner := clone(t, origin)
	if _, err := outbound.DecideToken(owner, signer(t), outbound.GitSync{Workspace: owner.WorkspaceDir}.Used, tap, "approve", "operator", at.Add(time.Hour)); err == nil {
		t.Fatal("the replayed tap was applied")
	}
	so := &countSender{}
	if _, _, err := outbound.Tick(ctx, owner, deps(owner, so, realSync(owner))); err != nil {
		t.Fatal(err)
	}
	if so.n != 0 {
		t.Fatalf("the replayed tap sent again (%d)", so.n)
	}
}

// A run pushes a merge whose tree is the approved, unclaimed state and whose
// other parent holds the claim: a plain path-limited `git log -S` would
// follow the matching parent and miss the claim. --full-history finds it.
func TestMergeDoesNotHideAClaim(t *testing.T) {
	origin := seedOrigin(t)
	ctx := context.Background()
	a := clone(t, origin)
	stage(t, a, "one")
	approveAndPush(t, a, "one")
	approved := gitOut(t, a.WorkspaceDir, "rev-parse", "HEAD")
	if n, err := outbound.Dispatch(ctx, a, deps(a, &countSender{}, realSync(a)), ""); err != nil || n != 1 {
		t.Fatalf("first send: %d %v", n, err)
	}
	run := clone(t, origin)
	merge := gitOut(t, run.WorkspaceDir, "commit-tree", approved+"^{tree}", "-p", "HEAD", "-p", approved, "-m", "merge")
	git(t, run.WorkspaceDir, "merge", "-q", "--ff-only", merge)
	git(t, run.WorkspaceDir, "push", "-q", "origin", "main")

	owner := clone(t, origin)
	r, _ := outbound.Load(owner.WorkspaceDir, "one")
	if r == nil || r.State != outbound.StateApproved || len(r.Claims) != 0 {
		t.Fatalf("the merge did not put the approval back: %+v", r)
	}
	so := &countSender{}
	if _, _, err := outbound.Tick(ctx, owner, deps(owner, so, realSync(owner))); err != nil {
		t.Fatal(err)
	}
	if so.n != 0 {
		t.Fatal("a merge hid the claim and the draft was sent again")
	}
}

// staleFirstPull skips the first pull: the dispatcher works from the copy it
// had when it listed the records, as when a decline lands between its pull
// and its first claim.
type staleFirstPull struct {
	outbound.GitSync
	pulled bool
}

func (s *staleFirstPull) Pull() error {
	if !s.pulled {
		s.pulled = true
		return nil
	}
	return s.GitSync.Pull()
}

// Two approved drafts; while the owner works, the operator declines the
// second on origin and origin moves, so the first claim is refused and the
// owner pulls. The second draft is then read again, found declined, and not
// sent.
func TestDeclinePulledMidDispatchIsHonoured(t *testing.T) {
	origin := seedOrigin(t)
	ctx := context.Background()
	a := clone(t, origin)
	stage(t, a, "one")
	stage(t, a, "two")
	approveAndPush(t, a, "one")
	approveAndPush(t, a, "two")
	owner := clone(t, origin)
	laptop := clone(t, origin)
	if _, err := outbound.DecideID(laptop, signer(t), "two", "reject", "operator", "", false, at); err != nil {
		t.Fatal(err)
	}
	commitPush(t, laptop, "decline two")
	so := &countSender{}
	if _, err := outbound.Dispatch(ctx, owner, deps(owner, so, &staleFirstPull{GitSync: realSync(owner)}), ""); err != nil {
		t.Fatal(err)
	}
	if so.n != 1 {
		t.Fatalf("sent %d, want only one (two was declined)", so.n)
	}
	if got := originState(t, origin, "two"); got != outbound.StateDeclined {
		t.Fatalf("two on origin: %s", got)
	}
}

// A run deletes a sent draft's record and puts the draft back as awaiting a
// send. The owner finds the claim commit in git history and cards it with no
// buttons: nothing a tap can send.
func TestDeletedRecordAfterSendIsNotReArmed(t *testing.T) {
	origin := seedOrigin(t)
	ctx := context.Background()
	a := clone(t, origin)
	stage(t, a, "one")
	approveAndPush(t, a, "one")
	draft, _ := os.ReadFile(filepath.Join(a.WorkspaceDir, filepath.FromSlash(outbound.DraftDir), "one.md"))
	if n, err := outbound.Dispatch(ctx, a, deps(a, &countSender{}, realSync(a)), ""); err != nil || n != 1 {
		t.Fatalf("first send: %d %v", n, err)
	}
	run := clone(t, origin)
	if err := os.Remove(filepath.Join(run.WorkspaceDir, "memory", "outbound", "one.json")); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(run.WorkspaceDir, filepath.FromSlash(outbound.DraftDir), "one.md"), draft, 0o644)
	commitPush(t, run, "a run deletes the record")

	owner := clone(t, origin)
	so := &countSender{}
	if _, _, err := outbound.Tick(ctx, owner, deps(owner, so, realSync(owner))); err != nil {
		t.Fatal(err)
	}
	r, _ := outbound.Load(owner.WorkspaceDir, "one")
	if r == nil || r.State != outbound.StateSent {
		t.Fatalf("the deleted record came back live: %+v", r)
	}
	if _, err := outbound.DecideToken(owner, signer(t), outbound.GitSync{Workspace: owner.WorkspaceDir}.Used, signer(t).CardToken(r.ID, r.Hash, r.CardNonce, "approve"), "approve", "operator", at); err == nil {
		t.Fatal("a tap approved the re-staged card")
	}
	if so.n != 0 {
		t.Fatalf("sent again: %d", so.n)
	}
}
