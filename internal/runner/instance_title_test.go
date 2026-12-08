package runner

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// TestCardsAndAlertsNameTheInstance: approval cards, provider failure alerts
// and the scheduler silence alert are the messages where telling instances on
// one chat apart matters most, so each title ends with the instance name.
func TestCardsAndAlertsNameTheInstance(t *testing.T) {
	// Provider failure alert.
	cfg := failCfg(t, "anthropic", "anthropic")
	n := &recordNotify{}
	runFail(t, cfg, fails("omp exit 1: 401 invalid x-api-key"), n, pauseNow, true)
	name := instanceName(cfg.WorkspaceDir)
	if name == "" {
		t.Fatal("no instance name for the workspace")
	}
	alerts := n.alerts()
	if len(alerts) != 1 || !strings.HasSuffix(alerts[0].Title, " · "+name) {
		t.Fatalf("provider alerts %+v, want a title ending with the instance %q", alerts, name)
	}

	// Approval card.
	n = &recordNotify{}
	rec := &ledger.Record{ID: "run_card", Skill: "evolve", Approval: &ledger.Approval{
		State: ledger.ApprovalPending, Kind: ledger.ApprovalProposal, Ref: "https://github.com/o/r/pull/1", Prompt: "Merge?",
	}}
	sendApprovalCard(context.Background(), Deps{Notify: n}, cfg, &skill.Skill{Name: "evolve"}, rec, true, false, false)
	if len(n.msgs) != 1 || n.msgs[0].Title != "evolve: approval needed · "+name {
		t.Fatalf("approval card %+v", n.msgs)
	}

	// Scheduler silence alert.
	tcfg := tickCfg(t, 0, true)
	tn := &tickNotifier{}
	last := warm(t, tcfg, tn, 15*time.Minute, "")
	RecordTick(context.Background(), tcfg, Deps{Notify: tn}, last.Add(7*time.Hour), "")
	if len(tn.sent) != 1 || tn.sent[0].Title != "scheduler was silent · "+instanceName(tcfg.WorkspaceDir) {
		t.Fatalf("silence alert %+v", tn.sent)
	}
}
