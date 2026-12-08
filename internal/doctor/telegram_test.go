package doctor

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

func TestPlainFallbackFindings(t *testing.T) {
	ws := t.TempDir()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	notify := func(id, receipt string) {
		dir := filepath.Join(ws, ".aeon", id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		body := `{"status":"delivered","receipts":{"telegram":"` + receipt + `"}}`
		if err := os.WriteFile(filepath.Join(dir, "notify.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	notify("run_a", "ok (plain fallback: 1 of 2 parts)")
	notify("run_b", "ok (plain fallback: 2 of 2 parts)")
	notify("run_old", "ok (plain fallback: 1 of 1 parts)")
	notify("run_ok", "ok")
	recs := []*ledger.Record{
		{ID: "run_a", Skill: "digest", CreatedAt: now.Add(-time.Hour), Notify: ledger.NotifyDelivered},
		{ID: "run_b", Skill: "digest", CreatedAt: now.Add(-2 * time.Hour), Notify: ledger.NotifyPartial},
		{ID: "run_old", Skill: "digest", CreatedAt: now.Add(-30 * 24 * time.Hour), Notify: ledger.NotifyDelivered},
		{ID: "run_ok", Skill: "digest", CreatedAt: now.Add(-time.Hour), Notify: ledger.NotifyDelivered},
		{ID: "run_none", Skill: "digest", CreatedAt: now.Add(-time.Hour), Notify: ledger.NotifyDelivered},
	}
	f := plainFallbackFindings(ws, recs, now)
	if len(f) != 1 || !has(f, "warn", "telegram sent digest as plain text in 2 run(s)") || !has(f, "warn", "latest run_a, 1 of 2 parts") ||
		!has(f, "warn", "Telegram rejected the HTML formatting; check `aeon format --channel telegram` on that output and report the construct") {
		t.Fatalf("want one fallback finding over the two recent runs:\n%s", msgs(f))
	}
	if f := plainFallbackFindings(ws, recs[2:], now); len(f) != 0 {
		t.Fatalf("old, clean or missing notify results should not warn:\n%s", msgs(f))
	}
}
