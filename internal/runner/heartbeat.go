package runner

import (
	"context"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/heartbeat"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// HeartbeatWiring binds the self-directed loop's run primitives to the real
// runner. heartbeat is a leaf package (it cannot import runner), so the wiring
// lives here and is shared by every caller that ticks the loop: the standalone
// `heartbeat tick` command, the tick run-due performs each daemon cycle, and the
// TUI's /tick. The caller owns the run lock.
func HeartbeatWiring(cfg *config.File) (heartbeat.TickConfig, heartbeat.TickDeps) {
	return heartbeatWiring(cfg, Defaults())
}

func heartbeatWiring(cfg *config.File, runDeps Deps) (heartbeat.TickConfig, heartbeat.TickDeps) {
	tc := heartbeat.TickConfig{
		DefaultWakeMinutes: cfg.Heartbeat.DefaultWakeMinutes,
		TelegramEnabled:    cfg.Channels.Telegram.Enabled,
		SlackEnabled:       cfg.Channels.Slack.Enabled,
		DailyCostCapUSD:    cfg.Heartbeat.DailyCostCapUSD,
	}
	deps := heartbeat.TickDeps{
		Now: func() time.Time { return time.Now().UTC() },
		Run: func(ctx context.Context) (*ledger.Record, error) {
			// NoScore: the monolith's decision quality is judged by operator
			// reactions and by whether its delegated runs improve outcomes
			// (§17), not an auto-scorer that would ding an honest idle tick.
			// NoNotify: the monolith's output is its decision JSON, an internal
			// record for the loop; a `share` decision is the only thing the loop
			// sends, so every tick (idle included) does not message the operator
			// or spend a notify action. KeepFailureAlerts: a run that failed or
			// broke its write scope skips the tick, and the operator still gets
			// the run failure alert (and the circuit-open one) for it. It also
			// keeps a follow-up child (output/monolith/followup.json) from
			// inheriting NoNotify: that child is a worker like an act child and
			// notifies the same way.
			return Run(ctx, cfg, Options{
				Skill:             "monolith",
				Scheduled:         true,
				TriggerKind:       "heartbeat",
				NoScore:           true,
				NoNotify:          true,
				KeepFailureAlerts: true,
			}, runDeps)
		},
		// The loop delegates after its monolith run has finished, for the run id
		// Run just returned in this process, so the parent is engine-trusted.
		Delegate: func(ctx context.Context, parent, child, v string, h *ledger.Handoff) (*ledger.Record, error) {
			return Delegate(ctx, cfg, parent, child, DelegateOptions{Action: "run", Var: v, Handoff: h, EngineParent: true}, runDeps)
		},
		Spend: func() (float64, error) {
			recs, err := ledger.New(cfg.WorkspaceDir).List()
			if err != nil {
				return 0, err
			}
			// Reset the loop's daily cap on the same boundary as the scheduler's
			// cost cap (scheduler timezone), not UTC midnight, so the two caps
			// agree on when spend resets for a non-UTC operator.
			return heartbeat.SpendToday(recs, StartOfDay(time.Now().UTC(), cfg.Scheduler.Timezone), cfg.Scheduler.CostCapBasis), nil
		},
		// A share goes out under the same sends_notifications grant (and its
		// max_daily_actions) as a run's own notification.
		ShareGrant: func(now time.Time) string {
			return cfg.FindGrant(config.GrantWant{Cap: "sends_notifications", Runtime: Executor()}, now)
		},
		ChargeGrant: func(grant string, now time.Time) {
			_ = config.IncrDaily(cfg.WorkspaceDir, grant, now)
		},
	}
	return tc, deps
}
