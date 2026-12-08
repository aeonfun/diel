package doctor

import (
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// A model refusing a skill's work is listed with what to do, though it is not
// a provider fault, until a later attempt on that provider succeeds.
func TestDoctorListsRecentRefusals(t *testing.T) {
	cfg := authCfg(t, config.Subscription{})
	st := quiet()
	st.recs = []*ledger.Record{ // newest first
		{ID: "r2", CreatedAt: authNow, AttemptLog: []ledger.Attempt{{Provider: "anthropic", Reason: "refusal"}}},
		{ID: "r1", CreatedAt: authNow.Add(-time.Hour), AttemptLog: []ledger.Attempt{{Provider: "openrouter", Reason: "refusal"}, {Provider: "openrouter"}}},
	}
	got := authChecks(cfg, authNow, st)
	if !has(got, "warn", "provider anthropic failed with refusal in run r2") || !has(got, "warn", "usage policy") {
		t.Fatalf("findings = %v", got)
	}
	if has(got, "warn", "openrouter failed") {
		t.Fatalf("openrouter recovered in the same run, findings = %v", got)
	}
}
