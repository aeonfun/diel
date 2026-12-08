package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/aeonfun/aeon-next/internal/approvals"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/outbound"
	"github.com/aeonfun/aeon-next/internal/runner"
	"github.com/aeonfun/aeon-next/internal/secrets"
)

const outboundUsage = "usage: aeon outbound [list] | show <id> | approve <id> --version <hash8> [--retry] [--dry-run] [--by <operator>] [--key-from pass] [--no-git] | reject <id> [--by <operator>] [--key-from pass] [--no-git] | dispatch [--dry-run] [--no-git]"

// cmdOutbound is the terminal side of [security] outbound = "approve": list
// the staged disclosure drafts, show one's card, record an approval of the
// carded version or a decline (never a send: only the schedule owner's
// dispatcher sends), and run that dispatcher (the Actions workflow's
// dispatch job).
func cmdOutbound(args []string) int {
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	sub := "list"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	var id, by, version string
	retry, dry, noGit, keyFromPass := false, false, false, false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--retry" && sub == "approve":
			retry = true
		case a == "--key-from" && (sub == "approve" || sub == "reject"):
			if i+1 >= len(args) || args[i+1] != "pass" {
				fmt.Fprintln(os.Stderr, "--key-from takes pass")
				return 2
			}
			i++
			keyFromPass = true
		case a == "--dry-run" && (sub == "approve" || sub == "dispatch"):
			dry = true
		case a == "--no-git" && sub != "list" && sub != "show":
			noGit = true
		case (a == "--by" && (sub == "approve" || sub == "reject")) || (a == "--version" && sub == "approve"):
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				fmt.Fprintf(os.Stderr, "%s needs a value\n", a)
				return 2
			}
			i++
			if a == "--by" {
				by = args[i]
			} else {
				version = args[i]
			}
		case !strings.HasPrefix(a, "-") && id == "" && (sub == "approve" || sub == "reject" || sub == "show"):
			id = a
		default:
			fmt.Fprintln(os.Stderr, outboundUsage)
			return 2
		}
	}
	switch sub {
	case "list":
		return outboundList(cfg)
	case "show", "approve", "reject":
		if id == "" {
			fmt.Fprintln(os.Stderr, outboundUsage)
			return 2
		}
		if sub == "show" {
			return outboundShow(cfg, id)
		}
	case "dispatch":
	default:
		fmt.Fprintln(os.Stderr, outboundUsage)
		return 2
	}
	if !cfg.OutboundApprove() {
		if sub == "dispatch" {
			// The workflow step runs on every instance; only approve acts.
			if dry {
				fmt.Printf("outbound is %q: dispatch sends nothing; set [security] outbound = \"approve\" to send drafts after approval\n", cfg.Outbound())
			}
			return 0
		}
		fmt.Fprintf(os.Stderr, "outbound is %q; set [security] outbound = \"approve\" to send drafts after approval\n", cfg.Outbound())
		return 1
	}
	if sub == "dispatch" && !dry && !outbound.OwnsSends(cfg) {
		// Only the schedule owner sends or cards.
		return 0
	}
	if by == "" {
		by = strings.TrimSpace(os.Getenv("AEON_OPERATOR"))
	}
	// Records and drafts live under memory/, so every change holds the run
	// lock like any other workspace write.
	return underRunLock(cfg.WorkspaceDir, "outbound "+sub, 1, func() int {
		deps := runner.Defaults()
		switch {
		case dry:
			return outboundPreview(cfg, sub, id)
		case sub == "dispatch":
			return outboundDispatch(cfg, deps, noGit)
		}
		if !noGit {
			// Decide on what origin has: a decision made elsewhere.
			if !pullBeforeRun(cfg, deps, "outbound "+sub) {
				return 1
			}
		}
		return outboundDecide(cfg, deps, sub, id, by, version, retry, noGit, keyFromPass)
	})
}

// outboundShow prints a draft's current card: what an approval of it sends.
func outboundShow(cfg *config.File, id string) int {
	rec, err := outbound.Resolve(cfg.WorkspaceDir, id)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if rec == nil {
		fmt.Fprintf(os.Stderr, "%s has no card yet: %s\n", id, outbound.NoCardReason(cfg, id))
		return 1
	}
	dr, err := outbound.ReadDraft(cfg.WorkspaceDir, rec.ID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: draft gone (%s)\n", rec.ID, recordState(rec))
		return 1
	}
	printCard(rec, dr)
	return 0
}

func printCard(rec *outbound.Record, dr *outbound.Draft) {
	fmt.Printf("%s: %s\n\n%s\n", rec.ID, recordState(rec), outbound.CardText(rec, dr))
	if dr.Hash != rec.Hash {
		fmt.Printf("\nThe draft on disk is version %s, which has no card yet.\n", dr.Hash[:8])
	}
}

func outboundList(cfg *config.File) int {
	recs, err := outbound.List(cfg.WorkspaceDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	drafts, err := outbound.ListDrafts(cfg.WorkspaceDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	byID := map[string]*outbound.Record{}
	for _, r := range recs {
		byID[r.ID] = r
	}
	if len(recs) == 0 && len(drafts) == 0 {
		fmt.Println("no staged disclosure drafts")
		return 0
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "DRAFT\tSTATE\tCHANNEL\tREPO\tSEVERITY\tVERSION\tNOTE")
	shown := map[string]bool{}
	for _, d := range drafts {
		shown[d.ID] = true
		state, note := "staged", d.Note
		switch r := byID[d.ID]; {
		case d.Unrouted():
			state = "unrouted"
			note = unsendableNote(d)
		case d.Blocked():
			state = "blocked"
			note = d.Problem
		case r != nil && (r.Hash == d.Hash || !d.Sendable()):
			state, note = recordState(r), recordNote(r, note)
		case !d.Sendable():
			state = "not sendable"
			note = unsendableNote(d)
		case r != nil:
			state = "changed"
			note = "a new card follows; " + recordState(r) + " was for version " + r.Hash[:8]
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", d.ID, state, d.Channel, d.Repo, d.Severity, d.Hash[:8], note)
	}
	for _, r := range recs {
		if !shown[r.ID] {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, recordState(r), r.Channel, r.Repo, r.Severity, r.Hash[:8], recordNote(r, "draft gone"))
		}
	}
	_ = w.Flush()
	if !cfg.OutboundApprove() {
		fmt.Printf("outbound is %q: nothing is carded or sent; set [security] outbound = \"approve\" for that\n", cfg.Outbound())
	}
	return 0
}

func recordState(r *outbound.Record) string {
	switch {
	case r.State == outbound.StatePending && r.CardedAt.IsZero():
		return "pending (no card yet)"
	case r.State == outbound.StateApproved:
		return "approved (the owner sends)"
	case r.State == outbound.StateSending:
		return "sending (outcome unknown)"
	case r.State == outbound.StateUnrouted:
		return "unrouted (no channel)"
	case r.State == outbound.StateBlocked:
		return "blocked (cannot be sent as written)"
	}
	return r.State
}

func recordNote(r *outbound.Record, fallback string) string {
	for _, s := range []string{r.Held, r.Ref, r.Result} {
		if s != "" {
			return s
		}
	}
	return fallback
}

func unsendableNote(d *outbound.Draft) string {
	switch {
	case !d.Awaiting():
		return "status " + d.Status
	case d.Channel == outbound.ChannelManual:
		return "manual channel: send by hand"
	case d.Channel == outbound.ChannelUnrouted:
		return "no channel: field. " + outbound.ChannelHint
	}
	return d.Problem
}

// outboundPreview shows what approving or dispatching would send, changing
// nothing.
func outboundPreview(cfg *config.File, sub, id string) int {
	var recs []*outbound.Record
	if sub == "approve" {
		r, err := outbound.Resolve(cfg.WorkspaceDir, id)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if r == nil {
			d, err := outbound.ReadDraft(cfg.WorkspaceDir, id)
			if err != nil {
				fmt.Fprintf(os.Stderr, "no draft or record %q\n", id)
				return 1
			}
			r = &outbound.Record{ID: d.ID, Hash: d.Hash, State: outbound.StatePending}
		}
		recs = append(recs, r)
	} else {
		all, err := outbound.List(cfg.WorkspaceDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		for _, r := range all {
			if r.State == outbound.StateApproved {
				recs = append(recs, r)
			}
		}
		if len(recs) == 0 {
			fmt.Println("nothing approved")
			return 0
		}
		if !outbound.OwnsSends(cfg) {
			fmt.Printf("this machine does not own the schedule; only the %s executor sends\n", cfg.Scheduler.Owner)
		}
	}
	for _, r := range recs {
		req, held := outbound.Preview(cfg, r, os.Getenv, time.Now())
		fmt.Printf("%s: dry run, nothing sent\n", r.ID)
		if held != "" {
			fmt.Printf("  would hold: %s\n", held)
		}
		if req.URL != "" {
			payload, _ := json.MarshalIndent(req.Payload, "  ", "  ")
			fmt.Printf("  %s %s\n  %s\n", req.Method, req.URL, payload)
		}
	}
	return 0
}

func outboundDecide(cfg *config.File, deps runner.Deps, sub, id, by, version string, retry, noGit, keyFromPass bool) int {
	decision := map[string]string{"approve": "approve", "reject": "reject"}[sub]
	// The decision is signed here, with the dispatcher's key: a record no
	// one signed never sends. --key-from pass reads it for this command
	// only, so it need not sit in daemon.env on a machine whose skill runs
	// are not sandboxed.
	getenv := os.Getenv
	if keyFromPass {
		it := secrets.Item{Name: outbound.KeyEnv, Secret: outbound.KeyEnv}
		if secrets.PassPath(cfg, it, "") == "" {
			fmt.Fprintf(os.Stderr, "not recorded: map the key's pass entry first: [secrets.pass] %s = \"<path>\" in aeon.toml\n", outbound.KeyEnv)
			return 1
		}
		key, _, _, err := secrets.Lookup(context.Background(), cfg, cfg.WorkspaceDir, it, []string{secrets.FromPass}, "")
		if err != nil {
			fmt.Fprintf(os.Stderr, "not recorded: %v\n", err)
			return 1
		}
		getenv = func(k string) string {
			if k == outbound.KeyEnv {
				return key
			}
			return ""
		}
	}
	s, err := outbound.NewSigner(getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "not recorded: %v\n", err)
		return 1
	}
	rec, err := outbound.DecideID(cfg, s, id, decision, by, version, retry, time.Now())
	if rec != nil {
		// Recorded only; the decision reaches the owner through git.
		commitOutbound(cfg, deps, "aeon: outbound "+decision+" "+rec.ID, noGit)
	}
	if verr, ok := err.(*outbound.VersionError); ok {
		fmt.Fprintf(os.Stderr, "not approved: %s. The current card:\n\n", verr.Msg)
		printCard(verr.Rec, verr.Draft)
		return 1
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if decision == "reject" {
		fmt.Printf("declined %s; nothing sent\n", rec.ID)
		return 0
	}
	fmt.Printf("approved %s version %s; the %s executor (the schedule owner) sends it on its next dispatch\n", rec.ID, rec.Hash[:8], cfg.Scheduler.Owner)
	return 0
}

func outboundDispatch(cfg *config.File, deps runner.Deps, noGit bool) int {
	ctx, stop := interruptible()
	defer stop()
	s, err := outbound.Ready(cfg, os.Getenv, runtime.GOOS, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// The card taps are read and signed here, on the dispatch path, never
	// in a job or process where a skill ran with the key.
	n, confirm, perr := approvals.PollOutbound(ctx, cfg, s)
	if perr != nil {
		fmt.Fprintf(os.Stderr, "outbound: reading card taps: %v\n", perr)
	} else if n > 0 {
		fmt.Printf("outbound: recorded %d decision(s) from card taps\n", n)
	}
	d := outbound.Deps{Notify: deps.Notify, Signer: s}
	if !noGit {
		d.Sync = outboundSync(ctx, cfg, deps)
	}
	sent, carded, err := outbound.Tick(ctx, cfg, d)
	commitOutbound(cfg, deps, "aeon: outbound dispatch", noGit)
	pushed := false
	if !noGit && ledger.CurrentExecutor() == "actions" {
		// The dispatch job has no publication step after it: push here.
		if perr := runner.PushWorkspace(ctx, cfg, deps); perr != nil {
			fmt.Fprintf(os.Stderr, "outbound: push: %v\n", perr)
			err = errors.Join(err, perr)
		} else {
			pushed = true
		}
	} else if !noGit {
		_, perr := runner.PushPending(ctx, cfg, deps)
		pushed = perr == nil
	}
	if pushed {
		// The decisions the taps made are on origin, where their card tags
		// stop a replay: now Telegram may drop the taps.
		if cerr := confirm(ctx); cerr != nil {
			fmt.Fprintf(os.Stderr, "outbound: confirming card taps: %v\n", cerr)
		}
	}
	if sent > 0 || carded > 0 {
		fmt.Printf("outbound: sent %d, carded %d\n", sent, carded)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// outboundSync is the dispatcher's git: the engine's conflict-resolving pull
// and push, and gitpub's fast-forward claim.
func outboundSync(ctx context.Context, cfg *config.File, deps runner.Deps) outbound.Sync {
	return outbound.GitSync{
		Workspace: cfg.WorkspaceDir,
		PullFn:    func() error { return runner.PullWorkspace(ctx, cfg, deps) },
		PushFn:    func() error { return runner.PushWorkspace(ctx, cfg, deps) },
	}
}

// commitOutbound commits the dispatcher's paths and, off Actions, pushes
// them; on Actions outboundDispatch pushes after its pass.
func commitOutbound(cfg *config.File, deps runner.Deps, msg string, noGit bool) {
	if noGit {
		return
	}
	if err := outbound.Commit(cfg, gitpub.Git{}, msg); err != nil {
		fmt.Fprintf(os.Stderr, "outbound: commit: %v\n", err)
		return
	}
	if _, err := runner.PushPending(context.Background(), cfg, deps); err != nil {
		fmt.Fprintf(os.Stderr, "outbound: push: %v; it is retried with the next push\n", err)
	}
}
