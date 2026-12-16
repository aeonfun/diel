package approvals

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/due"
	"github.com/aeonfun/diel/internal/gitpub"
	"github.com/aeonfun/diel/internal/outbound"
	"github.com/aeonfun/diel/internal/runner"
)

// Poll runs one approval-ingest cycle against Telegram for this workspace, wiring
// the real runner.Approve as the applier. It reads TELEGRAM_BOT_TOKEN/CHAT_ID
// from the environment and is a no-op when either is unset, so the scheduler can
// call it every tick unconditionally. A tap counts only from the private-chat
// owner or a user listed in TELEGRAM_APPROVER_IDS. Approving merges the PR;
// rejecting closes it - the same gate as `diel approve`.
func Poll(ctx context.Context, cfg *config.File) (int, error) {
	p := &Poller{
		APIBase:     telegramAPIBase,
		Token:       os.Getenv("TELEGRAM_BOT_TOKEN"),
		ChatID:      os.Getenv("TELEGRAM_CHAT_ID"),
		ApproverIDs: ParseApproverIDs(os.Getenv("TELEGRAM_APPROVER_IDS")),
		Workspace:   cfg.WorkspaceDir,
		// A refused tap is answered in the tapper's own view only on the
		// local owner, where the poll is fast enough for it to land.
		EphemeralRefusals: cfg.Channels.Telegram.EphemeralRefusals && localOwner(cfg),
		OutcomeButtons:    cfg.Channels.Telegram.OutcomeButtonsOn(),
		Apply: func(runID, decision, operator string) (string, error) {
			rec, err := runner.Approve(cfg, runID, decision, operator, time.Now(), gitpub.Git{}, gitpub.Git{}, false)
			if err != nil {
				return "", err
			}
			if rec != nil && rec.Approval != nil {
				return rec.Approval.Detail, nil
			}
			return "", nil
		},
	}
	if runner.PublishDeferred() {
		// The Actions run job: its token cannot merge, and a skill there can
		// read this bot's token, so a tap on it never merges. A pull request
		// the prs job opened is approved on the approvals bot's card
		// (PollApprovals); a reject here is recorded, closing nothing.
		p.Apply = func(runID, decision, operator string) (string, error) {
			if d := strings.ToLower(strings.TrimSpace(decision)); d != "reject" {
				return "", fmt.Errorf("not merged from this bot on Actions: approve on the approvals bot's card (%s), merge it on GitHub, or run diel approve %s on your machine", runner.ApprovalBotEnv, runID)
			}
			rec, err := runner.Approve(cfg, runID, decision, operator, time.Now(), nil, gitpub.Git{}, false)
			if err != nil {
				return "", err
			}
			return rec.Approval.Detail, nil
		}
	}
	if cfg.OutboundApprove() {
		// A disclosure tap is signed where the key is: a local owner's own
		// tick (sandboxed runs, outbound.Ready). Anywhere else (the Actions
		// run job holds no key) it is left for the dispatch job.
		if s, err := outbound.Ready(cfg, os.Getenv, runtime.GOOS, nil); err == nil && outbound.OwnsSends(cfg) {
			p.Outbound = func(token, decision, operator string) (string, error) {
				return applyOutbound(cfg, s, token, decision, operator, gitpub.Git{})
			}
		} else {
			p.HoldOutbound = true
		}
	}
	return p.PollOnce(ctx)
}

func localOwner(cfg *config.File) bool {
	o, _ := due.Owner(cfg)
	return o == "local"
}

// PollOutbound is the dispatch path's poll: it reads only the Send/Decline
// taps on disclosure cards and records each as a decision signed with s,
// leaving run approval taps for the run's own poller. confirm tells Telegram
// those taps were handled; call it once the decisions are pushed.
func PollOutbound(ctx context.Context, cfg *config.File, s *outbound.Signer) (n int, confirm func(context.Context) error, err error) {
	p := &Poller{
		Token:        os.Getenv("TELEGRAM_BOT_TOKEN"),
		ChatID:       os.Getenv("TELEGRAM_CHAT_ID"),
		ApproverIDs:  ParseApproverIDs(os.Getenv("TELEGRAM_APPROVER_IDS")),
		Workspace:    cfg.WorkspaceDir,
		OutboundOnly: true,
		Outbound: func(token, decision, operator string) (string, error) {
			return applyOutbound(cfg, s, token, decision, operator, gitpub.Git{})
		},
	}
	n, err = p.PollOnce(ctx)
	return n, p.Confirm, err
}

// PollApprovals is the prs job's poll of the approvals bot
// (runner.ApprovalBotEnv), which no other job holds: it reads the
// Approve/Reject taps on the cards that job sent and applies each with
// runner.ApproveSigned, which checks the button's signature, then merges or
// closes only a pull request this instance opened (runner.OpenedPRsFile) on
// its pushed head. Without the approvals bot it does nothing.
// repo is this instance's owner/name, defaultBranch its default branch.
// confirm tells Telegram those taps were handled; call it once the records
// are pushed. Only the executor that owns scheduled work polls.
func PollApprovals(ctx context.Context, cfg *config.File, repo, defaultBranch string) (n int, confirm func(context.Context) error, err error) {
	token := strings.TrimSpace(os.Getenv(runner.ApprovalBotEnv))
	if !due.OwnsSchedule(cfg) || token == "" {
		return 0, func(context.Context) error { return nil }, nil
	}
	p := &Poller{
		APIBase:        telegramAPIBase,
		Token:          token,
		ChatID:         os.Getenv("TELEGRAM_CHAT_ID"),
		ApproverIDs:    ParseApproverIDs(os.Getenv("TELEGRAM_APPROVER_IDS")),
		Workspace:      cfg.WorkspaceDir,
		OutcomeButtons: cfg.Channels.Telegram.OutcomeButtonsOn(),
		HoldOutbound:   true,
		Apply: func(runID, decision, operator string) (string, error) {
			rec, err := runner.ApproveSigned(ctx, cfg, token, runID, decision, operator, time.Now(), gitpub.Git{}, gitpub.Git{}, repo, defaultBranch)
			if err != nil {
				return "", err
			}
			if rec != nil && rec.Approval != nil {
				return rec.Approval.Detail, nil
			}
			return "", nil
		},
	}
	n, err = p.PollOnce(ctx)
	return n, p.Confirm, err
}

// applyOutbound records a disclosure card tap as a signed decision and
// commits it. It never sends: the dispatcher does, on its pass.
func applyOutbound(cfg *config.File, s *outbound.Signer, token, decision, operator string, git gitpub.Publisher) (string, error) {
	rec, err := outbound.DecideToken(cfg, s, outbound.GitSync{Workspace: cfg.WorkspaceDir}.Used, token, decision, operator, time.Now())
	if rec != nil {
		// A refused tap can still have moved the record (a changed draft is
		// re-carded), so the record is committed either way.
		_ = outbound.Commit(cfg, git, "diel: outbound "+decision+" "+rec.ID)
	}
	if err != nil {
		return "", err
	}
	if decision == "reject" {
		return "declined " + rec.ID, nil
	}
	return "approved " + rec.ID + "; the dispatcher sends it on this pass", nil
}

// telegramAPIBase is the Bot API base Poll and PollApprovals use ("" is
// Telegram's); a test points it at a fake.
var telegramAPIBase string

// pollTick is the poll PollScheduled runs; a test swaps it.
var pollTick = Poll

// PollScheduled is run-due's poll: only the executor that owns scheduled work
// (due.Owner) reads Telegram updates, since each machine keeps its own offset
// and two pollers would race for every tap. `diel approvals poll` calls
// Poll and works on any machine.
func PollScheduled(ctx context.Context, cfg *config.File) (int, error) {
	if !due.OwnsSchedule(cfg) {
		return 0, nil
	}
	return pollTick(ctx, cfg)
}
