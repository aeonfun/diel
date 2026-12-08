package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// resultTamperNotify corrupts the run's content-addressed result while it sends, so
// the bytes on disk no longer match the hash the runner recorded.
type resultTamperNotify struct {
	root  string
	sends int
	msgs  []channels.Message
}

func (n *resultTamperNotify) Send(_ context.Context, m channels.Message) channels.Result {
	n.sends++
	n.msgs = append(n.msgs, m)
	dir := filepath.Join(n.root, "output", "heartbeat")
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() == "latest.md" {
			continue
		}
		f, err := os.OpenFile(filepath.Join(dir, e.Name()), os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = f.WriteString("tampered\n")
			_ = f.Close()
		}
	}
	return channels.Result{Status: ledger.NotifyDelivered, Rendered: channels.Delivery{Telegram: m.Body}}
}

// runTampered runs heartbeat as a scheduled run whose result is corrupted
// while its message is sent.
func runTampered(t *testing.T, cfg *config.File, n *resultTamperNotify, g *commitPushGit, at time.Time) (*ledger.Record, error) {
	t.Helper()
	return Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, Scheduled: true, TriggerKind: "schedule"}, Deps{
		OMP: &fakeOMP{text: sentResult}, Git: g, Notify: n,
		Now: func() time.Time { return at },
	})
}

// A result that fails its hash check at publish time is a failed run: it is
// recorded unsuccessful, returned as an error, committed nowhere, and counted
// as a circuit failure rather than a policy skip. The message that went out
// before the check was the success card, so the failure alert is still sent,
// and the engine's log entry says failed.
func TestResultHashMismatchFailsTheRun(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	writeInstance(t, root)
	cfg := notifyCfg(t, root)
	n := &resultTamperNotify{root: root}
	g := &commitPushGit{}
	at := time.Date(2026, 10, 9, 20, 1, 0, 0, time.UTC)
	rec, err := runTampered(t, cfg, n, g, at)
	if n.sends != 2 || n.msgs[0].Severity == channels.Error {
		t.Fatalf("sends = %d, want the success card then the failure alert", n.sends)
	}
	if a := n.msgs[1]; a.Severity != channels.Error || !strings.Contains(a.Title, "heartbeat: failed ("+rec.ID+")") || !strings.Contains(a.Body, "result hash mismatch") {
		t.Fatalf("second message = %q (%s), want the run failure alert", a.Title, a.Severity)
	}
	if !rec.FailedAfterNotify || rec.Notify != ledger.NotifyDelivered {
		t.Fatalf("failed_after_notify = %v notify = %q, want a delivered card marked", rec.FailedAfterNotify, rec.Notify)
	}
	log, lerr := os.ReadFile(filepath.Join(root, "memory", "logs", at.Format("2006-01-02")+".md"))
	if lerr != nil || !strings.Contains(string(log), ledger.EngineLogEntry("heartbeat", rec.ID, "failed")) || strings.Contains(string(log), "status: completed") {
		t.Fatalf("engine log = %q (%v), want the entry restated as failed", log, lerr)
	}
	if err == nil || !strings.Contains(err.Error(), "result hash mismatch") {
		t.Fatalf("err = %v, want the hash mismatch returned", err)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("skill_success = %v, want false", rec.SkillSuccess)
	}
	if rec.Publish != ledger.PublishSkipped {
		t.Fatalf("publish = %q, want skipped", rec.Publish)
	}
	// Nothing of the skill's is published. A commit of the engine's own record
	// of the run (its event, cron entry and thread state) is allowed.
	record := map[string]bool{
		filepath.Join("memory", "events", rec.ID+".json"):                    true,
		filepath.Join("memory", "cron-state.json"):                           true,
		filepath.Join("memory", "threads"):                                   true,
		filepath.Join("memory", "outbox", rec.ID+approvalCardSuffix+".json"): true,
		filepath.FromSlash(ImproveInboxRel(rec.ID)):                          true,
	}
	for _, c := range g.commits {
		for _, p := range c {
			if !record[p] {
				t.Errorf("a failed run staged %s; only its own record may be committed", p)
			}
		}
	}
	if !strings.Contains(rec.Error, "result hash mismatch") || ledger.IsPolicySkip(rec.Error) {
		t.Fatalf("error = %q, want a non-policy hash mismatch", rec.Error)
	}
	cron, cerr := ledger.New(root).LoadCron()
	if cerr != nil {
		t.Fatal(cerr)
	}
	if e := cron["heartbeat"]; e.ConsecutiveFails != 1 || e.TotalFailures != 1 || e.TotalSuccess != 0 {
		t.Fatalf("cron = %+v, want one counted failure", e)
	}
}

// A streak of hash-mismatch failures still opens the circuit with its alert,
// though each run's own message was a success card.
func TestResultHashMismatchStreakAlertsWhenTheCircuitOpens(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	writeInstance(t, root)
	cfg := notifyCfg(t, root)
	n := &resultTamperNotify{root: root}
	at := time.Date(2026, 10, 9, 20, 1, 0, 0, time.UTC)
	for i := range 3 {
		if _, err := runTampered(t, cfg, n, &commitPushGit{}, at.Add(time.Duration(i)*time.Hour)); err == nil {
			t.Fatalf("run %d: want the hash mismatch returned", i+1)
		}
	}
	var alerts []string
	for _, m := range n.msgs {
		if m.Severity == channels.Error {
			alerts = append(alerts, m.Title)
		}
	}
	if len(alerts) != 2 || !strings.Contains(alerts[1], "heartbeat: paused for") {
		t.Fatalf("failure alerts = %q, want the first failure and the circuit opening", alerts)
	}
}
