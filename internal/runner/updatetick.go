package runner

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/update"
)

// updateCheckTimeout bounds the update lookup a local tick makes.
const updateCheckTimeout = 20 * time.Second

// newGitHub is the update lookup a tick uses; tests swap it.
var newGitHub = update.NewGitHub

// UpdateTick tells the operator, once per offer, that a newer engine or pack
// update is out. Nothing is applied: that is `aeon update`. A local tick
// refreshes the check every 12 hours; on Actions the workflow's own check step
// (which holds the source token) leaves the result for this tick, so a run
// with no fresh result says nothing. [update] check = false turns it off.
func UpdateTick(ctx context.Context, cfg *config.File, deps Deps, now time.Time) {
	if !cfg.UpdateCheck() || update.AutoCheckOff() || update.SelfSource(cfg.WorkspaceDir) {
		return
	}
	deps = deps.withDefaults().withChannels(cfg)
	ws := cfg.WorkspaceDir
	st, ok := update.FreshCache(ws, cfg)
	if !ok || now.Sub(st.CheckedAt) > update.CheckEvery {
		if Executor() == "actions" {
			return
		}
		cctx, cancel := context.WithTimeout(ctx, updateCheckTimeout)
		st = update.Check(cctx, ws, cfg, newGitHub(), now)
		cancel()
		_ = update.SaveCache(ws, st)
	}
	if st.Error != "" || !st.Pending() {
		return
	}
	key := st.Key()
	if update.LoadNotice(ws).Key == key {
		return
	}
	fmt.Fprintln(os.Stderr, "update: "+st.Summary())
	want := cfg.FindGrant(config.GrantWant{Cap: "sends_notifications", Runtime: Executor()}, now)
	tg := cfg.Channels.Telegram.Enabled && want != ""
	sl := cfg.Channels.Slack.Enabled && want != ""
	if !tg && !sl {
		return
	}
	item := channels.OutboxItem{
		RunID:     "update-" + strings.NewReplacer(" ", "-", "@", "-").Replace(shortKey(key)),
		Skill:     "update",
		Title:     updateTitle(st),
		Body:      updateBody(st),
		Telegram:  tg,
		Slack:     sl,
		Severity:  channels.Info,
		ThreadKey: "update",
	}
	if err := channels.SaveOutbox(ws, item); err != nil {
		fmt.Fprintf(os.Stderr, "update notice: queue: %v\n", err)
		return
	}
	if err := update.MarkNotice(ws, key, now); err != nil {
		fmt.Fprintf(os.Stderr, "update notice: %v\n", err)
		return
	}
	res := deps.Notify.Send(ctx, item.Message(ws))
	settleOutbox(ws, &item, res)
	if res.Status == ledger.NotifyDelivered || res.Status == ledger.NotifyPartial {
		_ = config.IncrDaily(ws, want, now)
	}
	if deps.Git != nil {
		if _, err := deps.Git.Commit(ws, []string{update.NoticeFile, "memory/outbox"}, "aeon: update notice"); err != nil {
			fmt.Fprintf(os.Stderr, "update notice: commit: %v\n", err)
		}
	}
}

func shortKey(k string) string {
	if len(k) > 60 {
		return k[:60]
	}
	return k
}

func updateTitle(st update.Status) string {
	if st.Behind {
		return "update available: Aeon Next " + update.Display(st.Latest)
	}
	return "pack updates available"
}

func updateBody(st update.Status) string {
	var b strings.Builder
	if st.Behind {
		fmt.Fprintf(&b, "This instance runs %s (%s channel).", update.Display(st.Current), st.Channel)
		if st.Ahead == 1 {
			b.WriteString(" The new version is 1 commit ahead.")
		} else if st.Ahead > 1 {
			fmt.Fprintf(&b, " The new version is %d commits ahead.", st.Ahead)
		}
		if st.LatestURL != "" {
			b.WriteString("\nWhat changed: " + st.LatestURL)
		}
		if st.Notes != "" {
			b.WriteString("\n\n" + st.Notes)
		}
	}
	if names := st.PacksBehind(); len(names) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("Pack updates: " + strings.Join(names, ", ") + ".")
	}
	b.WriteString("\n\nNothing changes until you apply it: run `aeon update` in your clone, or start the Aeon Next workflow on GitHub with \"update\" ticked. Either opens a pull request for you to merge.")
	return b.String()
}
