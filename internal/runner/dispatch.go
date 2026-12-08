package runner

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// dispatchLookupTimeout bounds the API read DispatchQueuedAt makes: a slow or
// unreachable API must not hold up the run it would only have skipped.
const dispatchLookupTimeout = 10 * time.Second

// DispatchQueuedAt is when this Actions run was queued, for a workflow_dispatch.
// The workflow's concurrency group queues a dispatch behind a tick in progress
// instead of cancelling it, so by the time it starts that tick may already have
// run the skill it names; Run then skips it (Options.DispatchedAt). ok is false
// off Actions, for any other event, for a re-run attempt (the operator asked
// again) and when the API cannot be read: the run then goes ahead.
func DispatchQueuedAt(ctx context.Context) (time.Time, bool) {
	if !onActions() || os.Getenv("GITHUB_EVENT_NAME") != "workflow_dispatch" {
		return time.Time{}, false
	}
	if a := strings.TrimSpace(os.Getenv("GITHUB_RUN_ATTEMPT")); a != "" && a != "1" {
		return time.Time{}, false
	}
	id, err := strconv.ParseInt(strings.TrimSpace(os.Getenv("GITHUB_RUN_ID")), 10, 64)
	if err != nil || id <= 0 {
		return time.Time{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, dispatchLookupTimeout)
	defer cancel()
	run, err := gitpub.Git{}.WorkflowRunByID(ctx, strings.TrimSpace(os.Getenv("GITHUB_REPOSITORY")), id)
	if err != nil || run.CreatedAt.IsZero() {
		fmt.Fprintf(os.Stderr, "dispatch: cannot read when this run was queued (%v); running anyway\n", err)
		return time.Time{}, false
	}
	return run.CreatedAt.UTC(), true
}

// ranSinceDispatch is the id of a scheduled run of the skill that started after
// a dispatch was queued at queued and succeeded, or "" when there is none. It
// counts only when the dispatch asks for the var a scheduled run uses (v is
// the configured one): a dispatch with its own var is new work. A manual,
// event or delegated run carried a var of its own, so it never counts.
func ranSinceDispatch(store *ledger.Store, name, self, v, configured string, queued time.Time) string {
	if v != configured {
		return ""
	}
	recs, err := store.List()
	if err != nil {
		return ""
	}
	for _, r := range recs {
		if r.ID == self || r.Skill != name || !r.CreatedAt.After(queued) {
			continue
		}
		if r.TriggerKind != "schedule" && r.TriggerKind != "reactive" {
			continue
		}
		if r.Status == ledger.StatusCompleted && r.SkillSuccess != nil && *r.SkillSuccess {
			return r.ID
		}
	}
	return ""
}
