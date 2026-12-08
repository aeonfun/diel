package doctor

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/langfuse"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// langfuseFindings reports the trace export: on (and where), a key half set,
// and recent runs whose export failed. Export is opt-in, so no keys at all is
// not a finding. It reads only local state; `aeon langfuse check` tests
// the keys against the host.
func langfuseFindings(cfg *config.File, now time.Time) []Finding {
	var out []Finding
	if c, ok := langfuse.FromConfig(cfg); ok {
		out = append(out, Finding{"ok", fmt.Sprintf("langfuse export on: %s, content %s (aeon langfuse check tests the keys)", c.Host, cfg.TelemetryContentFor(""))})
	} else if pk, sk := os.Getenv(langfuse.EnvPublicKey) != "", os.Getenv(langfuse.EnvSecretKey) != ""; pk != sk {
		out = append(out, Finding{"warn", "langfuse export " + langfuse.Status(cfg) + ": set both keys or neither"})
	}
	recs, _ := ledger.New(cfg.WorkspaceDir).List()
	failed := 0
	var last *ledger.Record
	var lastErr string
	for _, r := range recs {
		if r == nil || now.Sub(r.CreatedAt) > 14*24*time.Hour {
			continue
		}
		m, ok := langfuse.ReadMarker(cfg.WorkspaceDir, r.ID)
		if !ok || m.Error == "" {
			continue
		}
		failed++
		if last == nil || r.CreatedAt.After(last.CreatedAt) {
			last, lastErr = r, m.Error
		}
	}
	if failed > 0 {
		if len(lastErr) > 160 {
			lastErr = lastErr[:160] + "..."
		}
		out = append(out, Finding{"warn", fmt.Sprintf("langfuse export failed for %d run(s) in the last 14 days (latest %s: %s); resend with `aeon langfuse send %s`", failed, last.ID, strings.TrimSpace(lastErr), last.ID)})
	}
	return out
}
