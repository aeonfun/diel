package doctor

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/statesync"
)

// unpublishedIngestedFile is runner's record of the unpublished-* artifacts it
// applied and those that would not apply.
const unpublishedIngestedFile = "memory/unpublished-ingested.json"

// unpublishedArtifactDays is how long Actions keeps an unpublished-* artifact,
// so how long a failed one can still be recovered.
const unpublishedArtifactDays = 7

// syncStateFindings surfaces what a sync or an Actions tick left for the
// operator that otherwise only reaches a notification channel: unpublished
// Actions commits that would not apply, sync conflict batches that kept
// origin's version, and dead-lettered notifications.
func syncStateFindings(ws string, now time.Time) []Finding {
	var out []Finding
	out = append(out, failedIngestFindings(ws, now)...)
	out = append(out, conflictBatchFindings(ws)...)
	out = append(out, deadLetterFindings(ws)...)
	return out
}

// SyncStateBrief is the one-line form of syncStateFindings for `aeon status`:
// failed unpublished ingests and dead letters, each pointing at where the
// detail and the fix are.
func SyncStateBrief(ws string, now time.Time) []string {
	var out []string
	if n := len(failedIngests(ws, now)); n > 0 {
		out = append(out, fmt.Sprintf("%d unpublished Actions artifact(s) did not apply; their runs are not on main (aeon doctor)", n))
	}
	if dead, err := channels.ListDead(ws); err == nil && len(dead) > 0 {
		out = append(out, fmt.Sprintf("%d notification(s) dead-lettered (aeon outbox list, then aeon outbox retry)", len(dead)))
	}
	return out
}

func failedIngestFindings(ws string, now time.Time) []Finding {
	names := failedIngests(ws, now)
	if len(names) == 0 {
		return nil
	}
	return []Finding{{"warn", fmt.Sprintf("commits an Actions tick could not push did not apply: %s. Its run records are not on main yet. Retry with `aeon fetch --unpublished`; by hand, in an up-to-date checkout of the default branch, `git fetch <dir>/unpublished.bundle HEAD` then `git cherry-pick HEAD..FETCH_HEAD` and a plain push (docs/actions.md). Actions keeps the artifact %d days", strings.Join(names, ", "), unpublishedArtifactDays)}}
}

// failedIngests names the unpublished-* artifacts that would not apply and
// are still within the artifact window, with when each failed.
func failedIngests(ws string, now time.Time) []string {
	raw, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(unpublishedIngestedFile)))
	if err != nil {
		return nil
	}
	var st struct {
		Failed map[string]time.Time `json:"failed"`
	}
	if json.Unmarshal(raw, &st) != nil {
		return nil
	}
	var names []string
	for name, at := range st.Failed {
		if now.Sub(at) <= unpublishedArtifactDays*24*time.Hour {
			names = append(names, fmt.Sprintf("%s (%s)", name, at.UTC().Format("2006-01-02 15:04Z")))
		}
	}
	sort.Strings(names)
	return names
}

func conflictBatchFindings(ws string) []Finding {
	manifests, _ := filepath.Glob(filepath.Join(ws, filepath.FromSlash(statesync.ConflictsDir), "*.json"))
	var batches []statesync.Batch
	for _, m := range manifests {
		raw, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		var b statesync.Batch
		if json.Unmarshal(raw, &b) != nil || b.Dir == "" || len(b.Paths) == 0 {
			continue
		}
		batches = append(batches, b)
	}
	if len(batches) == 0 {
		return nil
	}
	sort.Slice(batches, func(i, j int) bool { return batches[i].Dir < batches[j].Dir })
	last := batches[len(batches)-1]
	return []Finding{{"warn", fmt.Sprintf("%d sync conflict batch(es) kept origin's version of files changed on both sides; the newest, %s/, saved the local copies of %s. Compare them, copy back what you need, then remove each batch to clear this: `git rm -r -q %s %s`, commit, `aeon sync` (docs/operating.md)", len(batches), last.Dir, strings.Join(last.Paths, ", "), last.Dir, last.Manifest())}}
}

func deadLetterFindings(ws string) []Finding {
	dead, err := channels.ListDead(ws)
	if err != nil || len(dead) == 0 {
		return nil
	}
	last := dead[len(dead)-1]
	for _, it := range dead {
		if it.Updated.After(last.Updated) {
			last = it
		}
	}
	msg := fmt.Sprintf("%d notification(s) dead-lettered after repeated failed deliveries (newest %s", len(dead), last.RunID)
	if e := strings.TrimSpace(last.LastErr); e != "" {
		if len(e) > 200 {
			e = e[:200] + "..."
		}
		msg += ": " + e
	}
	return []Finding{{"warn", msg + "). Fix the channel, then `aeon outbox retry` (`aeon outbox list` shows each and which machine sends it)"}}
}
