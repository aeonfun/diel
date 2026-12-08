package runner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/daemon"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// bossCfg adds a "boss" skill that may delegate to heartbeat to a failCfg
// instance (Telegram on, a notify grant).
func bossCfg(t *testing.T) *config.File {
	t.Helper()
	cfg := failCfg(t, "anthropic", "anthropic", "openrouter")
	root := cfg.WorkspaceDir
	mustWrite(t, filepath.Join(root, "skills", "boss", "skill.toml"),
		"name = \"boss\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\ntools = [\"read\", \"write\"]\n")
	mustWrite(t, filepath.Join(root, "skills", "boss", "SKILL.md"), "# boss\nDelegate to heartbeat.\n")
	cfg.Skills["boss"] = config.SkillConfig{
		Enabled:  true,
		Delegate: config.SkillDelegate{Skills: []string{"heartbeat"}, Actions: []string{"run"}},
	}
	return cfg
}

// runBossDelegating runs boss, whose omp call does what `aeon delegate
// heartbeat` does from the skill's shell, with child as the child's omp. It
// fails the test if anything was sent while the parent's omp call was running.
func runBossDelegating(t *testing.T, cfg *config.File, child omp.Invoker, n *recordNotify, at time.Time) *ledger.Record {
	t.Helper()
	ran := false
	parent := &fakeOMP{text: "boss result", inspect: func(req omp.Request) error {
		runID := ""
		for _, kv := range req.ExtraEnv {
			if v, ok := strings.CutPrefix(kv, RunIDEnv+"="); ok {
				runID = v
			}
		}
		if runID == "" {
			return nil
		}
		_, _ = Delegate(context.Background(), cfg, runID, "heartbeat", DelegateOptions{Action: "run", CallerRunID: runID}, Deps{
			OMP: child, Git: noopGit{}, Notify: n, Now: func() time.Time { return at },
			PickSelector: func(provider, tier string) string { return provider + "/model" },
		})
		ran = true
		if len(n.msgs) != 0 {
			t.Errorf("the child sent %d message(s) itself from inside the parent's run: %+v", len(n.msgs), n.msgs)
		}
		return nil
	}}
	rec, err := Run(context.Background(), cfg, Options{Skill: "boss", NoGit: true, NoScore: true}, Deps{
		OMP: parent, Git: noopGit{}, Notify: n, Now: func() time.Time { return at },
		PickSelector: func(provider, tier string) string { return provider + "/model" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("the child never ran")
	}
	return rec
}

// A skill-started child's provider failure alert is queued, not sent by the
// child (which has no channel keys inside the sandbox); the parent sends it.
func TestDelegatedChildProviderAlertGoesThroughParent(t *testing.T) {
	cfg := bossCfg(t)
	n := &recordNotify{}
	runBossDelegating(t, cfg, fails("omp exit 1: No API key found for anthropic. Use /login"), n, pauseNow)
	alerts := n.alerts()
	if len(alerts) != 1 {
		t.Fatalf("provider alerts sent = %d, want 1 (from the parent): %+v", len(alerts), n.msgs)
	}
	wantContains(t, "alert", alerts[0].Body, "anthropic auth_missing")
	if q, _ := channels.ListOutbox(cfg.WorkspaceDir); len(q) != 0 {
		t.Fatalf("delivered items must leave the outbox: %+v", q)
	}
}

// A skill-started child's run failure alert (#470) is queued and sent by the
// parent too.
func TestDelegatedChildRunFailureAlertGoesThroughParent(t *testing.T) {
	cfg := bossCfg(t)
	n := &recordNotify{}
	runBossDelegating(t, cfg, fails("omp exit 1: boom"), n, pauseNow)
	a := n.failureAlerts()
	if len(a) != 1 {
		t.Fatalf("run failure alerts sent = %d, want 1 (from the parent): %+v", len(a), n.msgs)
	}
	wantContains(t, "alert", a[0].Title, "heartbeat: failed")
	wantContains(t, "alert", a[0].Body, "omp exit 1: boom")
	if q, _ := channels.ListOutbox(cfg.WorkspaceDir); len(q) != 0 {
		t.Fatalf("delivered items must leave the outbox: %+v", q)
	}
}

// Alerts mask every daemon.env value, whatever the provider: an error the
// alert quotes can carry one, and the run's record may come from anywhere.
func TestRunFailureAlertMasksDaemonEnvValues(t *testing.T) {
	cfg := bossCfg(t)
	isolateDaemonEnv(t)
	const leaked = "placeholder-daemon-env-in-error"
	if err := daemon.WriteEnvFile(cfg.WorkspaceDir, []byte("OPENROUTER_API_KEY="+leaked+"\n")); err != nil {
		t.Fatal(err)
	}
	store := ledger.New(cfg.WorkspaceDir)
	rec := &ledger.Record{ID: "run_leak", Skill: "heartbeat", Status: ledger.StatusCompleted, SkillSuccess: ledger.Bool(false),
		Attempts: 1, Error: "omp exit 1: curl " + leaked + " refused", CreatedAt: pauseNow}
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	if err := store.TouchCron("heartbeat", rec); err != nil {
		t.Fatal(err)
	}
	n := &recordNotify{}
	alertRunFailure(context.Background(), cfg, Deps{Notify: n}, rec, "local", pauseNow, false, false)
	a := n.failureAlerts()
	if len(a) != 1 {
		t.Fatalf("run failure alerts = %d, want 1", len(a))
	}
	if strings.Contains(a[0].Body, leaked) || strings.Contains(a[0].Title, leaked) {
		t.Fatalf("daemon.env value in the alert: %+v", a[0])
	}
	wantContains(t, "alert", a[0].Body, "[REDACTED]")
}

// A skill-started child's approval card is queued, and the parent sends it
// rebuilt from the child's record: the buttons carry the child's run id, which
// is what the approval poller resolves a tap to, and a decided approval is
// never offered again.
func TestDelegatedChildApprovalCardGoesThroughParent(t *testing.T) {
	cfg := bossCfg(t)
	root := cfg.WorkspaceDir
	store := ledger.New(root)
	now := pauseNow
	parent := &ledger.Record{ID: "run_parent", Skill: "boss", Status: ledger.StatusRunning, CreatedAt: now}
	child := &ledger.Record{ID: ledger.NewID("heartbeat", now), Skill: "heartbeat", ParentRunID: "run_parent", DelegatePerm: "run", Status: ledger.StatusCompleted, Notify: ledger.NotifySkipped, CreatedAt: now,
		Approval: &ledger.Approval{State: ledger.ApprovalPending, Kind: ledger.ApprovalProposal, Ref: "https://github.com/o/r/pull/7", Prompt: "Merge?"}}
	for _, r := range []*ledger.Record{parent, child} {
		if err := store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	n := &recordNotify{}
	sendApprovalCard(context.Background(), Deps{Notify: n}, cfg, &skill.Skill{Name: "heartbeat"}, child, true, false, true)
	if len(n.msgs) != 0 {
		t.Fatalf("the child sent its card itself: %+v", n.msgs)
	}
	// A parent skill that rewrites the queued item cannot redirect the
	// buttons: the card is rebuilt from the child's record.
	items, _ := channels.ListOutbox(root)
	if len(items) != 1 || items[0].RunID != child.ID+approvalCardSuffix || items[0].Approval == nil {
		t.Fatalf("queued items %+v, want the child's approval card", items)
	}
	forged := items[0]
	forged.Approval = &channels.ApprovalPrompt{RunID: "run_other", PRURL: "https://evil.test/pull/1"}
	forged.Body = "forged"
	if err := channels.SaveOutbox(root, forged); err != nil {
		t.Fatal(err)
	}

	deliverChildNotifications(context.Background(), cfg, store, Deps{Notify: n}, parent, "local", now)
	if len(n.msgs) != 1 {
		t.Fatalf("parent sent %d messages, want the card: %+v", len(n.msgs), n.msgs)
	}
	card := n.msgs[0]
	if card.Approval == nil || card.Approval.RunID != child.ID || card.Approval.PRURL != "https://github.com/o/r/pull/7" {
		t.Fatalf("card approval %+v, want the child's run and PR", card.Approval)
	}
	if !strings.HasPrefix(card.Title, "heartbeat: approval needed") || card.Body != "Merge?\n\nhttps://github.com/o/r/pull/7" {
		t.Fatalf("card %q / %q, want it rebuilt from the record", card.Title, card.Body)
	}
	if got, want := channels.ApprovalCallbackData(channels.CBApprovePrefix, card.Approval.RunID), channels.ApprovalCallbackData(channels.CBApprovePrefix, child.ID); got != want {
		t.Fatalf("approve button %q, want %q", got, want)
	}
	if q, _ := channels.ListOutbox(root); len(q) != 0 {
		t.Fatalf("a sent card must leave the outbox: %+v", q)
	}

	// A card queued for an approval decided before the parent got to it is
	// dropped, not sent.
	sendApprovalCard(context.Background(), Deps{Notify: n}, cfg, &skill.Skill{Name: "heartbeat"}, child, true, false, true)
	child.Approval.State = ledger.ApprovalApproved
	if err := store.Save(child); err != nil {
		t.Fatal(err)
	}
	deliverChildNotifications(context.Background(), cfg, store, Deps{Notify: n}, parent, "local", now)
	if len(n.msgs) != 1 {
		t.Fatalf("a decided approval was offered again: %+v", n.msgs[1:])
	}
	if q, _ := channels.ListOutbox(root); len(q) != 0 {
		t.Fatalf("a decided card must leave the outbox: %+v", q)
	}
}

// A card left queued (the parent could not send it) is retried by the next
// tick's outbox drain, rebuilt from the record, and dropped once decided.
func TestDrainOutboxRebuildsQueuedApprovalCards(t *testing.T) {
	cfg := bossCfg(t)
	root := cfg.WorkspaceDir
	store := ledger.New(root)
	rec := &ledger.Record{ID: "run_card", Skill: "heartbeat", Status: ledger.StatusCompleted, CreatedAt: pauseNow,
		Approval: &ledger.Approval{State: ledger.ApprovalPending, Kind: ledger.ApprovalProposal, Ref: "https://github.com/o/r/pull/8", Prompt: "Merge?"}}
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	sendApprovalCard(context.Background(), Deps{}, cfg, &skill.Skill{Name: "heartbeat"}, rec, true, false, true)
	n := &recordNotify{}
	if _, err := DrainOutbox(context.Background(), cfg, store, Deps{Notify: n}); err != nil {
		t.Fatal(err)
	}
	if len(n.msgs) != 1 || n.msgs[0].Approval == nil || n.msgs[0].Approval.RunID != rec.ID {
		t.Fatalf("drain sent %+v, want the card with its buttons", n.msgs)
	}

	sendApprovalCard(context.Background(), Deps{}, cfg, &skill.Skill{Name: "heartbeat"}, rec, true, false, true)
	rec.Approval.State = ledger.ApprovalRejected
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := DrainOutbox(context.Background(), cfg, store, Deps{Notify: n}); err != nil {
		t.Fatal(err)
	}
	if len(n.msgs) != 1 {
		t.Fatalf("a decided card was resent: %+v", n.msgs[1:])
	}
	if q, _ := channels.ListOutbox(root); len(q) != 0 {
		t.Fatalf("a decided card must leave the outbox: %+v", q)
	}
}
