package langfuse

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/repotarget"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// Outcome is what a run produced, as typed scores: read after the run from the
// ledgers the security skills keep in memory/, never from the run's prose.
// A field a run's skill does not record stays unset and sends no score.
type Outcome struct {
	// Target is the repository (or onchain:<chain>:<address>) the ledgers show
	// the run audited, keyed as the skills key it.
	Target string
	// FindingsTotal is the findings the run's audit receipts count (the
	// confirmed count of the scan scanner-recall ran).
	FindingsTotal *int
	// PatchStaged says whether a patch-rewards hunt staged a patch.
	PatchStaged *bool
	// Recall is each advisory scanner-recall measured: a hit or a miss.
	Recall []RecallResult
}

// RecallResult is one scanner-recall measurement.
type RecallResult struct {
	GHSA     string
	Repo     string
	Hit      bool
	MissKind string
}

// The ledgers ReadOutcome reads, workspace-relative.
const (
	vulnScannedRel   = "memory/vuln-scanned.json"
	scannerRecallRel = "memory/scanner-recall.json"
	patchLedgerRel   = "memory/patch-rewards/ledger.json"
)

// windowSlack widens a run's time window when a ledger row is matched by its
// timestamp: skills often write those rounded to the minute.
const windowSlack = time.Minute

// ReadOutcome reads what rec's run, started with operator var v, left in its
// skill's ledgers. A row counts when it names the run's id, or else, for the
// skill that writes it, when its own timestamp falls inside the run (one run
// at a time holds a workspace, so no other run writes then). Missing or
// unreadable ledgers leave the outcome empty: export never fails on them.
func ReadOutcome(workspace string, rec *ledger.Record, v string) Outcome {
	var o Outcome
	if rec == nil || workspace == "" {
		return o
	}
	from, to := rec.CreatedAt.Add(-windowSlack), recordEnd(rec).Add(windowSlack)
	in := func(ts string) bool {
		at, ok := parseTime(ts)
		return ok && !at.Before(from) && !at.After(to)
	}
	switch rec.Skill {
	case "scanner-recall":
		readRecall(workspace, in, &o)
	case "patch-rewards":
		if !patchBookkeeping(v) {
			readPatches(workspace, in, &o)
		}
	case "vuln-scanner", "sc-audit":
		readScans(workspace, rec.ID, in, &o)
	default:
		readScans(workspace, rec.ID, func(string) bool { return false }, &o)
	}
	return o
}

// patchBookkeeping reports whether a patch-rewards var asks for bookkeeping
// only, a run that never hunts, so "staged nothing" says nothing about it.
func patchBookkeeping(v string) bool {
	v = strings.TrimSpace(v)
	if v == "track" || v == "scope" {
		return true
	}
	for _, p := range []string{"pr:", "submitted:", "declined:", "rewarded:"} {
		if strings.HasPrefix(v, p) {
			return true
		}
	}
	return false
}

// readScans counts the findings of the audits the run recorded: rows of
// memory/vuln-scanned.json (sc-audit or a scanner skill) bound to the run.
func readScans(workspace, runID string, in func(string) bool, o *Outcome) {
	var rows []struct {
		Repo      string `json:"repo"`
		RunID     string `json:"run_id"`
		ScannedAt string `json:"scanned_at"`
		Findings  *int   `json:"findings"`
	}
	if !readJSON(workspace, vulnScannedRel, &rows) {
		return
	}
	total, matched := 0, false
	for _, r := range rows {
		if r.RunID != runID && (r.RunID != "" || !in(r.ScannedAt)) {
			continue
		}
		matched = true
		if r.Findings != nil {
			total += *r.Findings
		}
		if o.Target == "" {
			o.Target = r.Repo
		}
	}
	if matched {
		o.FindingsTotal = &total
	}
}

// readRecall reads the advisories the run measured from
// memory/scanner-recall.json. A row is the run's when its nested scan's run
// id (which carries the scan's start time) or its measured_at falls inside
// the run. error rows count for neither recall nor findings.
func readRecall(workspace string, in func(string) bool, o *Outcome) {
	var rows []struct {
		GHSA           string `json:"ghsa"`
		Repo           string `json:"repo"`
		Result         string `json:"result"`
		MissKind       string `json:"miss_kind"`
		ScanRunID      string `json:"vuln_scanner_run_id"`
		ConfirmedTotal *int   `json:"confirmed_total"`
		MeasuredAt     string `json:"measured_at"`
	}
	if !readJSON(workspace, scannerRecallRel, &rows) {
		return
	}
	total, counted := 0, false
	for _, r := range rows {
		if !in(runIDTime(r.ScanRunID)) && !in(r.MeasuredAt) {
			continue
		}
		if r.Result != "hit" && r.Result != "miss" {
			continue
		}
		o.Recall = append(o.Recall, RecallResult{GHSA: r.GHSA, Repo: r.Repo, Hit: r.Result == "hit", MissKind: r.MissKind})
		if r.ConfirmedTotal != nil {
			total += *r.ConfirmedTotal
			counted = true
		}
		if o.Target == "" {
			o.Target = r.Repo
		}
	}
	if counted {
		o.FindingsTotal = &total
	}
}

// readPatches says whether the run staged a patch: a ledger row the run added
// past the idea stage (a dropped row failed its tests or reviews), or a
// dropped patch it resumed and staged again (updated to drafted).
func readPatches(workspace string, in func(string) bool, o *Outcome) {
	var l struct {
		Patches []struct {
			Repo      string `json:"repo"`
			State     string `json:"state"`
			CreatedAt string `json:"created_at"`
			UpdatedAt string `json:"updated_at"`
		} `json:"patches"`
	}
	if !readJSON(workspace, patchLedgerRel, &l) {
		return
	}
	staged := false
	for _, p := range l.Patches {
		added := in(p.CreatedAt) && p.State != "idea" && p.State != "dropped"
		restaged := in(p.UpdatedAt) && p.State == "drafted"
		if added || restaged {
			staged = true
			if o.Target == "" {
				o.Target = p.Repo
			}
		}
	}
	o.PatchStaged = &staged
}

// readJSON decodes a workspace file without following a link (a skill writes
// these files).
func readJSON(workspace, rel string, v any) bool {
	raw, _, err := scope.ReadFileNoFollow(workspace, rel)
	return err == nil && json.Unmarshal(raw, v) == nil
}

func recordEnd(rec *ledger.Record) time.Time {
	if rec.CompletedAt != nil && rec.CompletedAt.After(rec.CreatedAt) {
		return *rec.CompletedAt
	}
	if rec.UpdatedAt.After(rec.CreatedAt) {
		return rec.UpdatedAt
	}
	return rec.CreatedAt
}

func parseTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02T15:04"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// runIDTime is the start time a run id carries (run_<UTC ts>_<skill>_<hex>),
// as RFC 3339, or "".
func runIDTime(id string) string {
	ts, ok := strings.CutPrefix(id, "run_")
	if !ok || len(ts) < 16 {
		return ""
	}
	t, err := time.Parse("20060102T150405Z", ts[:16])
	if err != nil {
		return ""
	}
	return t.Format(time.RFC3339)
}

var chainTarget = regexp.MustCompile(`^(?:onchain:)?(?:([a-z0-9-]+):)?(0x[0-9a-fA-F]{40})$`)

// TargetOf reads an operator var as an audit target: a GitHub or GitLab
// repository keyed as the skills key it (owner/repo, gitlab.com/group/project)
// or an on-chain address (onchain:<chain>:<address>, eth by default). Any
// other var (a GHSA id, a skill name, local: or fixture: paths, a bookkeeping
// command) gives "". Only the first word counts (sc-audit appends key=value
// overrides), a variant-hunt seed's #path:line is dropped, and so is the
// |file|symbol|class tail of a vuln-verify lead key.
func TargetOf(v string) string {
	f := strings.Fields(v)
	if len(f) == 0 {
		return ""
	}
	s, _, _ := strings.Cut(f[0], "#")
	s, _, _ = strings.Cut(s, "|")
	if m := chainTarget.FindStringSubmatch(s); m != nil {
		chain := m[1]
		if chain == "" {
			chain = "eth"
		}
		return "onchain:" + chain + ":" + strings.ToLower(m[2])
	}
	if strings.Contains(s, ":") && !strings.HasPrefix(s, "https://") {
		return ""
	}
	t, err := repotarget.Canonicalize(s)
	if err != nil {
		return ""
	}
	return t.Key
}

func boolValue(b bool) int {
	if b {
		return 1
	}
	return 0
}

// outcomeScores turns an outcome into its typed scores. Each advisory gets its
// own recall_hit score (id keyed by the GHSA), so the score's average is the
// scanner's recall.
func outcomeScores(traceID string, o Outcome) []Score {
	var out []Score
	for _, r := range o.Recall {
		comment := r.GHSA + " " + r.Repo + ": hit"
		if !r.Hit {
			comment = r.GHSA + " " + r.Repo + ": miss"
			if r.MissKind != "" {
				comment += " (" + r.MissKind + ")"
			}
		}
		s := newScore(traceID, ScoreRecallHit, boolValue(r.Hit), "BOOLEAN", strings.TrimSpace(comment))
		s.ID = hashHex(traceID+"/score/"+ScoreRecallHit+"/"+r.GHSA, 16)
		out = append(out, s)
	}
	if o.PatchStaged != nil {
		out = append(out, newScore(traceID, ScorePatchStaged, boolValue(*o.PatchStaged), "BOOLEAN", ""))
	}
	if o.FindingsTotal != nil {
		out = append(out, newScore(traceID, ScoreFindingsTotal, *o.FindingsTotal, "NUMERIC", ""))
	}
	return out
}
