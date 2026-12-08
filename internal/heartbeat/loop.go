package heartbeat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// TickConfig is the slice of instance config the loop reads. Kept as a plain
// struct so this package does not import config.
type TickConfig struct {
	// DefaultWakeMinutes is used when a decision names no next_wake_minutes. Zero
	// falls through to the WakeFloor clamp in Schedule.
	DefaultWakeMinutes int
	TelegramEnabled    bool
	SlackEnabled       bool
	// DailyCostCapUSD bounds the loop's own spend per day. Zero disables the
	// per-loop cap (the scheduler-wide cap still applies inside runner.Run).
	DailyCostCapUSD float64
}

// cappedWakeMinutes is how far out a cost-capped tick reschedules: far enough to
// stop re-checking the ledger every cycle, near enough to resume promptly after
// the day rolls over.
const cappedWakeMinutes = 60

// TickDeps are the run primitives the loop needs, injected so this package stays
// a leaf (no import of runner).
type TickDeps struct {
	Now func() time.Time
	// Run executes the heartbeat skill for this tick and returns its finished
	// ledger record. Required.
	Run func(ctx context.Context) (*ledger.Record, error)
	// Delegate dispatches child on behalf of parentRunID with an optional legacy
	// var and optional typed handoff.
	// Nil means an act decision cannot be carried out.
	Delegate func(ctx context.Context, parentRunID, child, varStr string, handoff *ledger.Handoff) (*ledger.Record, error)
	// Spend returns the loop's dollar spend so far today (the monolith run plus
	// the runs it delegated). Only consulted when TickConfig.DailyCostCapUSD > 0.
	Spend func() (float64, error)
	// ShareGrant names the active sends_notifications grant a share goes out
	// under, or "" when none authorizes it (missing, revoked, expired, or at its
	// max_daily_actions), in which case the share is logged to the stream
	// instead of queued. ChargeGrant counts one action against that grant once
	// the share is queued. Both nil skips the grant check (tests that do not
	// model grants); the runner wiring always sets them.
	ShareGrant  func(now time.Time) string
	ChargeGrant func(grant string, now time.Time)
}

// Outcome is what one Tick did, for the caller to print and for tests to assert.
type Outcome struct {
	Ran        bool           // false when the loop was not due
	Decision   Decision       // the parsed decision, or the idle backstop
	ParseErr   error          // non-nil when Decision is the backstop
	RunFailure string         // why the tick carried out no decision (failed or rejected run)
	Child      *ledger.Record // the delegated child, when the decision was act
	Action     string         // one line describing what was carried out
	NextWake   time.Time      // the effective (floored) next wake
	Score      TickScore      // idle-honesty judgment for this tick (§17)
}

// Tick runs one iteration of the self-directed loop (§17): if the self-scheduled
// wake has arrived it runs the heartbeat skill, parses the one function the run
// chose, carries it out, and schedules the next wake. A not-due tick is a no-op.
// A malformed decision is not an error: Parse yields the idle backstop, so the
// tick spends nothing and still reschedules.
func Tick(ctx context.Context, workspace string, tc TickConfig, deps TickDeps) (Outcome, error) {
	if deps.Now == nil {
		deps.Now = func() time.Time { return time.Now().UTC() }
	}
	now := deps.Now()

	due, err := Due(workspace, now)
	if err != nil {
		return Outcome{}, fmt.Errorf("heartbeat: wake check: %w", err)
	}
	if !due {
		return Outcome{Ran: false}, nil
	}
	if deps.Run == nil {
		return Outcome{}, fmt.Errorf("heartbeat: no run function wired")
	}

	if tc.DailyCostCapUSD > 0 && deps.Spend != nil {
		spent, err := deps.Spend()
		if err != nil {
			return Outcome{}, fmt.Errorf("heartbeat: spend check: %w", err)
		}
		if spent >= tc.DailyCostCapUSD {
			at, err := Schedule(workspace, now.Add(cappedWakeMinutes*time.Minute), now, WakeFloor, "cost cap reached")
			if err != nil {
				return Outcome{}, fmt.Errorf("heartbeat: schedule after cap: %w", err)
			}
			return Outcome{
				Ran:      false,
				Action:   fmt.Sprintf("skipped: spent $%.4f today >= cap $%.2f", spent, tc.DailyCostCapUSD),
				NextWake: at,
			}, nil
		}
	}

	rec, runErr := deps.Run(ctx)
	out := Outcome{Ran: true}
	if runErr != nil {
		if ierr := ctxInterrupted(ctx, "run", runErr); ierr != nil {
			return out, ierr
		}
		return out, rescheduleAfterError(workspace, defaultWake(tc, now), now, &out, fmt.Errorf("heartbeat: tick run: %w", runErr))
	}

	out.Decision, out.ParseErr = Parse(runOutput(workspace, rec))
	runSucceeded := rec != nil && rec.SkillSuccess != nil && *rec.SkillSuccess
	// A run Aeon Next rejected because it broke its write scope still leaves the
	// agent's text in its result file, and that text can parse. Acting on it would
	// start a child skill on the say-so of a rejected run, so only a successful
	// run's decision is carried out.
	if !runSucceeded {
		out.RunFailure = "heartbeat run did not succeed"
		switch {
		case rec == nil:
			out.RunFailure = "heartbeat run returned no record"
		case strings.TrimSpace(rec.Error) != "":
			out.RunFailure = strings.TrimSpace(rec.Error)
		case rec.ScopeOK != nil && !*rec.ScopeOK:
			out.RunFailure = "heartbeat run broke its write scope and its result was rejected"
		}
		out.Decision = Decision{}
		out.Action = "tick skipped"

		at, err := Schedule(workspace, defaultWake(tc, now), now, WakeFloor, "tick skipped: "+out.RunFailure)
		if err != nil {
			return out, fmt.Errorf("heartbeat: schedule after skipped tick: %w", err)
		}
		out.NextWake = at
		return out, nil
	}

	// Judge idle honesty against the stream as it stood BEFORE this tick appends,
	// so a think/share that restates the last entry is caught (§17). Idle is never
	// dinged. Persist the judgment so the outcome is scored and reactable, not just
	// prompt-asserted.
	prev := lastStreamEntry(workspace)
	out.Score = ScoreTick(out.Decision, prev)
	if err := appendTickLog(workspace, now, out.Decision, out.Score); err != nil {
		return out, rescheduleAfterError(workspace, defaultWake(tc, now), now, &out, fmt.Errorf("heartbeat: record tick score: %w", err))
	}

	requested := defaultWake(tc, now)
	if out.Decision.NextWakeMinutes > 0 {
		requested = now.Add(time.Duration(out.Decision.NextWakeMinutes) * time.Minute)
	}

	action, child, err := carryOut(ctx, workspace, tc, deps, rec, out.Decision, now)
	out.Action, out.Child = action, child
	if err != nil {
		// The run already succeeded, was paid for and logged its tick, so an
		// interrupt here still takes the decision's own wake: leaving the tick due
		// would rerun a whole monolith and log a second tick. Only the label
		// changes, since nothing failed.
		if ierr := ctxInterrupted(ctx, "carry out "+string(out.Decision.Function), err); ierr != nil {
			at, serr := Schedule(workspace, requested, now, WakeFloor, wakeReason(out.Decision)+" (interrupted)")
			if serr != nil {
				return out, errors.Join(ierr, fmt.Errorf("heartbeat: schedule after interrupt: %w", serr))
			}
			out.NextWake = at
			return out, ierr
		}
		return out, rescheduleAfterError(workspace, requested, now, &out, fmt.Errorf("heartbeat: carry out %s: %w", out.Decision.Function, err))
	}

	at, err := Schedule(workspace, requested, now, WakeFloor, wakeReason(out.Decision))
	if err != nil {
		return out, fmt.Errorf("heartbeat: schedule next wake: %w", err)
	}
	out.NextWake = at
	return out, nil
}

// defaultWake is the wake a tick asks for when its decision names none: the
// configured default, or now (which Schedule clamps up to the floor).
func defaultWake(tc TickConfig, now time.Time) time.Time {
	if tc.DefaultWakeMinutes > 0 {
		return now.Add(time.Duration(tc.DefaultWakeMinutes) * time.Minute)
	}
	return now
}

// ctxInterrupted builds the error for a tick cut short by ctx cancellation
// (the TUI's quit/ctrl+x on a tick it owns, startTick in internal/tui),
// returning nil when ctx was not canceled. Only context.Canceled counts: a
// deadline is a timeout, which is a real failure and must still go through
// rescheduleAfterError, or a per-tick timeout would leave a failed tick due and
// pay for it again every cycle. At the run step nothing was decided yet, so the
// call site skips the reschedule entirely: the schedule is left exactly as Due
// last found it, and the next invocation (the user returning, or a daemon
// retry) picks the tick straight back up instead of waiting out a backoff
// nothing earned. Both ctx.Err() and cause are wrapped, so errors.Is sees
// either.
func ctxInterrupted(ctx context.Context, stage string, cause error) error {
	if !errors.Is(ctx.Err(), context.Canceled) {
		return nil
	}
	return fmt.Errorf("heartbeat: tick interrupted during %s: %w: %w", stage, ctx.Err(), cause)
}

// rescheduleAfterError moves the wake out of the past after a tick that ran but
// failed, then returns tickErr. Without it the loop stays due, and every daemon
// tick pays for another monolith run until the failure clears.
func rescheduleAfterError(workspace string, requested, now time.Time, out *Outcome, tickErr error) error {
	reason := "tick error: " + tickErr.Error()
	if len(reason) > 200 {
		reason = reason[:200]
	}
	at, err := Schedule(workspace, requested, now, WakeFloor, reason)
	if err != nil {
		return errors.Join(tickErr, fmt.Errorf("heartbeat: schedule after error: %w", err))
	}
	out.NextWake = at
	return tickErr
}

func carryOut(ctx context.Context, ws string, tc TickConfig, deps TickDeps, rec *ledger.Record, d Decision, now time.Time) (action string, child *ledger.Record, err error) {
	switch d.Function {
	case Act:
		if deps.Delegate == nil {
			return "", nil, fmt.Errorf("act chose %q but delegation is not available", d.Skill)
		}
		child, err = deps.Delegate(ctx, recID(rec), d.Skill, d.Var, d.Handoff)
		if err != nil {
			return "", child, err
		}
		return "delegated " + d.Skill + " -> " + recID(child), child, nil

	case Goals:
		if id := strings.TrimSpace(d.IntentionID); id != "" {
			in, err := SetStatus(ws, id, Tending, now)
			if err != nil {
				return "", nil, err
			}
			return "tending intention " + in.ID, nil, nil
		}
		in, err := Add(ws, d.Note, recID(rec), now)
		if err != nil {
			return "", nil, err
		}
		return "formed intention " + in.ID, nil, nil

	case Share:
		if !tc.TelegramEnabled && !tc.SlackEnabled {
			if err := appendStream(ws, "share (suppressed: no channel configured)", d.Message, now); err != nil {
				return "", nil, err
			}
			return "share suppressed (no channel); logged to stream", nil, nil
		}
		// A share is a notification like a run's own: it needs an active
		// sends_notifications grant and spends one of its daily actions.
		grant := ""
		if deps.ShareGrant != nil {
			if grant = deps.ShareGrant(now); grant == "" {
				if err := appendStream(ws, "share (suppressed: no sends_notifications grant or its daily cap is spent)", d.Message, now); err != nil {
					return "", nil, err
				}
				return "share suppressed (no notification grant); logged to stream", nil, nil
			}
		}
		if err := channels.SaveOutbox(ws, channels.OutboxItem{
			RunID:     ShareOutboxID(recID(rec)),
			Skill:     "monolith",
			Title:     "monolith",
			Body:      d.Message,
			Telegram:  tc.TelegramEnabled,
			Slack:     tc.SlackEnabled,
			Severity:  channels.Info,
			ThreadKey: "monolith",
		}); err != nil {
			return "", nil, err
		}
		if grant != "" && deps.ChargeGrant != nil {
			deps.ChargeGrant(grant, now)
		}
		return "queued share to outbox", nil, nil

	case Think, Learn, Recall:
		if err := appendStream(ws, string(d.Function), d.Text, now); err != nil {
			return "", nil, err
		}
		return string(d.Function) + ": appended to stream", nil, nil

	default: // Idle
		return "idle", nil, nil
	}
}

// StreamPath is the loop's running log of think / learn / recall / suppressed
// share entries: one JSON line per entry. It lives under the monolith skill's
// own memory scope. JSONL (not markdown-header-delimited text) so an entry body
// that itself contains a "## " line cannot split one entry into two.
func StreamPath(workspace string) string {
	return filepath.Join(workspace, "memory", "monolith", "stream.jsonl")
}

type streamEntry struct {
	At   string `json:"at"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// TicksPath is the append-only idle-honesty ledger: one JSON line per tick with
// its decision and TickScore, so honest idle vs busywork is measurable over time
// (§17) and the operator can react to a tick. It lives in the monolith's scope.
func TicksPath(workspace string) string {
	return filepath.Join(workspace, "memory", "monolith", "ticks.jsonl")
}

type tickLog struct {
	At       string    `json:"at"`
	Function string    `json:"function"`
	Why      string    `json:"why,omitempty"`
	Score    TickScore `json:"score"`
}

func appendTickLog(workspace string, now time.Time, d Decision, s TickScore) error {
	if err := os.MkdirAll(filepath.Dir(TicksPath(workspace)), 0o755); err != nil {
		return err
	}
	line, err := json.Marshal(tickLog{
		At:       now.UTC().Format(time.RFC3339),
		Function: string(d.Function),
		Why:      strings.TrimSpace(d.Why),
		Score:    s,
	})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(TicksPath(workspace), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(line, '\n'))
	return err
}

// lastStreamEntry returns the text body of the most recent stream entry, used to
// detect a think/share that merely restates it. Empty when the stream is empty.
func lastStreamEntry(workspace string) string {
	b, err := os.ReadFile(StreamPath(workspace))
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		var e streamEntry
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		return strings.TrimSpace(e.Text)
	}
	return ""
}

func appendStream(workspace, kind, text string, now time.Time) error {
	if err := os.MkdirAll(filepath.Dir(StreamPath(workspace)), 0o755); err != nil {
		return err
	}
	line, err := json.Marshal(streamEntry{
		At:   now.UTC().Format(time.RFC3339),
		Kind: kind,
		Text: strings.TrimSpace(text),
	})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(StreamPath(workspace), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(line, '\n'))
	return err
}

// SpendToday sums the dollar cost of the loop's runs completed at or after
// since: every monolith run plus every run reachable from one through delegation
// edges. A delegated worker can itself delegate, so a grandchild's cost is still
// the loop's spend; walking direct parents only would let it escape the cap.
// Each run counts its scorer's cost too. A run whose cost omp did not report
// carries the runner's conservative estimate (pricing.Apply); only a run
// that never invoked a model adds zero. basis is [scheduler] cost_cap_basis
// (see ledger.SpendSince).
func SpendToday(recs []*ledger.Record, since time.Time, basis string) float64 {
	inLoop := map[string]bool{}
	for _, r := range recs {
		if r != nil && r.Skill == "monolith" {
			inLoop[r.ID] = true
		}
	}
	// Transitive closure over parent->child edges: keep adding a run whose parent
	// is already in the set until a pass adds nothing. recs is small, so the
	// fixpoint is cheap.
	for changed := true; changed; {
		changed = false
		for _, r := range recs {
			if r == nil || inLoop[r.ID] || r.ParentRunID == "" {
				continue
			}
			if inLoop[r.ParentRunID] {
				inLoop[r.ID] = true
				changed = true
			}
		}
	}
	var sum float64
	for _, r := range recs {
		if r == nil || r.CompletedAt == nil || r.CompletedAt.Before(since) {
			continue
		}
		if inLoop[r.ID] {
			sum += r.CapCostUSD(basis)
		}
	}
	return sum
}

func runOutput(workspace string, rec *ledger.Record) string {
	if rec == nil || rec.ResultPath == "" {
		return ""
	}
	b, err := os.ReadFile(rec.ResultFile(workspace))
	if err != nil {
		return ""
	}
	return string(b)
}

// ShareOutboxID is the outbox key a tick's share is queued under. It is not the
// run id, so the share never overwrites an item the tick's own run queued, and
// its delivery (or dead-lettering) never rewrites that run's ledger notify
// status.
func ShareOutboxID(runID string) string {
	if runID == "" {
		runID = "tick"
	}
	return runID + "-share"
}

func recID(rec *ledger.Record) string {
	if rec == nil {
		return ""
	}
	return rec.ID
}

func wakeReason(d Decision) string {
	r := string(d.Function)
	if w := strings.TrimSpace(d.Why); w != "" {
		r += ": " + w
	}
	if len(r) > 200 {
		r = r[:channels.RuneCut(r, 200)]
	}
	return r
}
