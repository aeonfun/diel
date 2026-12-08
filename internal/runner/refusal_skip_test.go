package runner

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// With "refusal" opted into [cascade] on and no provider that takes the work,
// a usage-policy refusal (Anthropic's cyber classifier) is a policy skip, not a
// skill failure: it is content-dependent and self-heals, so three in a row must
// not open the circuit or page. Without the opt-in a refusal stays a failure
// (TestRefusalCascadesOnlyWhenOptedIn). A run that also broke scope would stay a
// failure too.
func TestCyberRefusalIsASkipNotASkillFailure(t *testing.T) {
	t.Parallel()
	cfg := pauseCfg(t, "anthropic", "anthropic")
	cfg.Cascade.On = append(cfg.Cascade.On, "refusal") // opt in to the soft skip
	refusal := func() *seqOMP {
		return &seqOMP{errs: []error{fmt.Errorf("omp exit 1: Refusal (cyber): this request triggered restrictions on violative cyber content and was blocked under Anthropic's Usage Policy")}}
	}
	rec := runHeartbeat(t, cfg, refusal(), pauseNow, true)
	if !strings.HasPrefix(rec.Error, refusalSkipPrefix) {
		t.Fatalf("error = %q, want the refusal skip prefix", rec.Error)
	}
	if !ledger.IsPolicySkip(rec.Error) {
		t.Fatalf("IsPolicySkip(%q) = false", rec.Error)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatal("a refused run is not a skill success")
	}
	for i := 1; i < 3; i++ {
		runHeartbeat(t, cfg, refusal(), pauseNow.Add(time.Duration(i)*30*time.Minute), true)
	}
	cron, err := ledger.New(cfg.WorkspaceDir).LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	if e := cron["heartbeat"]; e.ConsecutiveFails != 0 || e.TotalFailures != 0 {
		t.Fatalf("refusals moved the circuit: %+v", e)
	}
}
