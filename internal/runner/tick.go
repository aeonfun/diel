package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/secrets"
	"github.com/aeonfun/aeon-next/internal/tickwatch"
)

// tickHistoryTimeout bounds the whole Actions run-list read for one tick.
const tickHistoryTimeout = 45 * time.Second

// tickHistoryPages bounds how many run-list pages one tick reads.
const tickHistoryPages = 4

// RecordTick notes that a scheduler tick reached run-due and, when the stretch
// since the previous tick is longer than scheduler.tick_silence_minutes (scaled
// up for an instance that ticks rarely, but on Actions never past a few times
// the workflow's planned cron gap, see tickwatch.Limit), queues one alert
// naming it. A tick cannot announce its own absence, so this is the alert for a
// gap that has just ended; doctor reports one that is still open.
//
// Nothing is committed for the tick itself. On GitHub Actions the history is
// the scheduler workflow's run list, read from the API; locally it is a record
// in the gitignored .aeon/ dir. It is best-effort: a failed read or write
// means no gap check this tick, never a failed tick.
func RecordTick(ctx context.Context, cfg *config.File, deps Deps, now time.Time, githubEvent string) {
	deps = deps.withDefaults().withChannels(cfg)
	configured := tickwatch.Silence(cfg.Scheduler.TickSilenceMinutes)
	if configured == 0 {
		return // switched off: nothing is read or recorded
	}
	source := tickwatch.Source(githubEvent)
	var prior []tickwatch.Tick
	var planned time.Duration
	at := now.UTC()
	if tickwatch.OnActions() {
		planned = secrets.PlannedGap(cfg.WorkspaceDir, now)
		lister, ok := deps.Git.(gitpub.RunLister)
		a, envOK := tickwatch.ActionsFromEnv()
		if !ok || !envOK {
			return
		}
		rctx, cancel := context.WithTimeout(ctx, tickHistoryTimeout)
		defer cancel()
		p, self, have, err := tickwatch.FetchRuns(rctx, lister, a, tickwatch.OutageHold, tickHistoryPages)
		if err != nil {
			fmt.Fprintf(os.Stderr, "tick history: %v (no gap check this tick)\n", err)
			return
		}
		prior = p
		if have {
			at = self.At // when the trigger delivered this run, not when it got a runner
		}
	} else {
		p, err := tickwatch.RecordLocal(cfg.WorkspaceDir, now, source)
		if err != nil {
			fmt.Fprintf(os.Stderr, "tick record: %v\n", err)
			if !errors.Is(err, tickwatch.ErrReplaced) {
				return
			}
		}
		prior = p
	}
	alert, silent := tickwatch.Check(prior, at, source, configured, planned)
	if !silent {
		return
	}
	body := alert.Body()
	fmt.Fprintln(os.Stderr, "tick silence: "+body)
	want := cfg.FindGrant(config.GrantWant{Cap: "sends_notifications", Runtime: Executor()}, now)
	tg := cfg.Channels.Telegram.Enabled && want != ""
	sl := cfg.Channels.Slack.Enabled && want != ""
	if !tg && !sl {
		return
	}
	queueTickAlert(ctx, cfg, deps, channels.OutboxItem{
		RunID:     alert.Key(),
		Skill:     "scheduler",
		Title:     withInstance(cfg, "scheduler was silent"),
		Body:      body,
		Telegram:  tg,
		Slack:     sl,
		Severity:  channels.Warn,
		ThreadKey: "tick-silence",
	}, want, now)
}

// queueTickAlert delivers a tick alert the way a run's notification goes:
// queued in the durable outbox before the send, removed once delivered, kept
// for DrainOutbox (and committed with memory/outbox by Maintain) when the send
// fails. The id is the start of the silence, so an alert already queued for
// the same outage is not queued twice.
func queueTickAlert(ctx context.Context, cfg *config.File, deps Deps, item channels.OutboxItem, grant string, now time.Time) {
	queued, _ := channels.ListOutbox(cfg.WorkspaceDir)
	for _, q := range queued {
		if q.RunID == item.RunID {
			return
		}
	}
	if err := channels.SaveOutbox(cfg.WorkspaceDir, item); err != nil {
		fmt.Fprintf(os.Stderr, "tick silence: queue alert: %v\n", err)
	}
	res := deps.Notify.Send(ctx, item.Message(cfg.WorkspaceDir))
	settleOutbox(cfg.WorkspaceDir, &item, res)
	if res.Status == ledger.NotifyDelivered || res.Status == ledger.NotifyPartial {
		_ = config.IncrDaily(cfg.WorkspaceDir, grant, now)
	}
}
