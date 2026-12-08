package doctor

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// telegramFallbackFindings reports recent runs whose Telegram message arrived
// only as plain text because Telegram refused the HTML the converter produced.
// The run reads as delivered, so the lost formatting is otherwise invisible.
func telegramFallbackFindings(cfg *config.File, now time.Time) []Finding {
	recs, _ := ledger.New(cfg.WorkspaceDir).List()
	return plainFallbackFindings(cfg.WorkspaceDir, recs, now)
}

// plainFallbackFindings reads the notify.json of each run in the last 14 days
// that reached a channel and warns once per skill whose Telegram receipt notes
// the plain fallback, naming the latest such run.
func plainFallbackFindings(ws string, recs []*ledger.Record, now time.Time) []Finding {
	type hit struct {
		n     int
		last  *ledger.Record
		parts string
	}
	seen := map[string]*hit{}
	var order []string
	for _, r := range recs {
		if r == nil || now.Sub(r.CreatedAt) > 14*24*time.Hour || (r.Notify != ledger.NotifyDelivered && r.Notify != ledger.NotifyPartial) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(ws, ".aeon", r.ID, "notify.json"))
		if err != nil {
			continue
		}
		var res channels.Result
		if json.Unmarshal(data, &res) != nil {
			continue
		}
		parts, fell := channels.PlainFallback(res.Receipts["telegram"])
		if !fell {
			continue
		}
		h := seen[r.Skill]
		if h == nil {
			h = &hit{}
			seen[r.Skill] = h
			order = append(order, r.Skill)
		}
		h.n++
		if h.last == nil || r.CreatedAt.After(h.last.CreatedAt) {
			h.last, h.parts = r, parts
		}
	}
	sort.Strings(order)
	var out []Finding
	for _, sk := range order {
		h := seen[sk]
		out = append(out, Finding{"warn", fmt.Sprintf("telegram sent %s as plain text in %d run(s) in the last 14 days (latest %s, %s): Telegram rejected the HTML formatting; check `aeon format --channel telegram` on that output and report the construct", sk, h.n, h.last.ID, h.parts)})
	}
	return out
}
