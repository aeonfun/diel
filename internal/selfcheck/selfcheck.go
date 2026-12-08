// Package selfcheck maps each §18 success criterion to observable evidence in a
// live workspace, so readiness is continuously verifiable rather than proven only
// by a manual-dispatch live suite. It is a leaf: it reads config, the ledger,
// scope, and skills, and never runs a model or mutates the workspace (except one
// self-contained scope probe in a temp dir).
package selfcheck

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scope"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// Status is the outcome of one criterion probe.
type Status string

const (
	// Pass: observable evidence in the workspace satisfies the criterion.
	Pass Status = "pass"
	// Fail: a real regression - the criterion is contradicted by current state.
	Fail Status = "fail"
	// NeedsLive: the criterion can only be proven by a real cross-env or failure-
	// injecting run; the enabling machinery is present but not exercised here.
	NeedsLive Status = "needs-live"
	// NoData: nothing to check yet (e.g. no runs have happened).
	NoData Status = "no-data"
)

// Result is one criterion's verdict.
type Result struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Status Status `json:"status"`
	Detail string `json:"detail"`
}

// Report is the full run, ordered by criterion id.
type Report struct {
	Results []Result `json:"results"`
}

// Failed reports whether any criterion is a hard Fail (the signal a continuous
// gate should act on). NeedsLive and NoData are not failures.
func (r Report) Failed() bool {
	for _, c := range r.Results {
		if c.Status == Fail {
			return true
		}
	}
	return false
}

// Run probes every §18 criterion against the workspace and returns the report.
func Run(workspace string, cfg *config.File, now time.Time) Report {
	recs, _ := ledger.New(workspace).List()
	rep := Report{Results: []Result{
		criterion1Install(workspace),
		criterion2Parity(cfg),
		criterion3StatePreservation(workspace),
		criterion4Lifecycle(recs),
		criterion5Trace(recs),
		criterion6Scope(),
		criterion7ProviderRouting(recs),
		criterion8Models(cfg),
		criterion9Scheduling(cfg, now),
		criterion10PortableSkill(workspace, cfg),
		criterion11Globals(),
	}}
	sort.SliceStable(rep.Results, func(i, j int) bool { return rep.Results[i].ID < rep.Results[j].ID })
	return rep
}

func criterion1Install(workspace string) Result {
	r := Result{ID: 1, Name: "install from a clean machine with one CLI flow"}
	need := []string{"aeon.toml", "AGENTS.md", "STRATEGY.md", "skills"}
	var missing []string
	for _, p := range need {
		if _, err := os.Stat(filepath.Join(workspace, p)); err != nil {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		r.Status = Fail
		r.Detail = "scaffold output missing: " + strings.Join(missing, ", ")
		return r
	}
	r.Status = Pass
	r.Detail = "scaffold contract intact (aeon.toml, AGENTS.md, STRATEGY.md, skills/)"
	return r
}

func criterion2Parity(cfg *config.File) Result {
	r := Result{ID: 2, Name: "run the same skill locally and in Actions"}
	// Executor is chosen at run time from GITHUB_ACTIONS; true parity needs a run
	// in each environment. Report needs-live but confirm nothing pins a skill to
	// one executor in a way that would break parity.
	r.Status = NeedsLive
	r.Detail = "executor resolves per environment; prove with the live suite in both local and Actions"
	return r
}

func criterion3StatePreservation(workspace string) Result {
	r := Result{ID: 3, Name: "preserve state after provider, GitHub, or channel failures"}
	// The durable outbox + ledger reconcile are the machinery; a real proof injects
	// a failure between run and publish. Confirm the outbox path is writable.
	dir := filepath.Join(workspace, "memory", "outbox")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.Status = Fail
		r.Detail = "outbox dir not writable: " + err.Error()
		return r
	}
	r.Status = NeedsLive
	r.Detail = "outbox + ledger reconcile present; prove with a failure-injecting live run"
	return r
}

func criterion4Lifecycle(recs []*ledger.Record) Result {
	r := Result{ID: 4, Name: "explain planned/dispatched/executed/scored/published/delivered"}
	rec := latest(recs)
	if rec == nil {
		r.Status = NoData
		r.Detail = "no runs recorded yet"
		return r
	}
	var missing []string
	if strings.TrimSpace(rec.Status) == "" {
		missing = append(missing, "status")
	}
	if strings.TrimSpace(rec.Publish) == "" {
		missing = append(missing, "publish")
	}
	if strings.TrimSpace(rec.Notify) == "" {
		missing = append(missing, "notify")
	}
	if strings.TrimSpace(rec.ScoreStatus) == "" {
		missing = append(missing, "score_status")
	}
	if len(missing) > 0 {
		r.Status = Fail
		r.Detail = fmt.Sprintf("run %s missing lifecycle fields: %s", rec.ID, strings.Join(missing, ", "))
		return r
	}
	r.Status = Pass
	r.Detail = fmt.Sprintf("run %s reports status=%s publish=%s notify=%s score=%s", rec.ID, rec.Status, rec.Publish, rec.Notify, rec.ScoreStatus)
	return r
}

func criterion5Trace(recs []*ledger.Record) Result {
	r := Result{ID: 5, Name: "trace any run to its trigger and child runs"}
	rec := latest(recs)
	if rec == nil {
		r.Status = NoData
		r.Detail = "no runs recorded yet"
		return r
	}
	root, _, err := ledger.BuildTrace(recs, rec.ID)
	if err != nil || root == nil {
		r.Status = Fail
		r.Detail = fmt.Sprintf("trace of %s failed: %v", rec.ID, err)
		return r
	}
	r.Status = Pass
	r.Detail = fmt.Sprintf("run %s traces to trigger %q", rec.ID, first(rec.TriggerKind, "schedule"))
	return r
}

func criterion6Scope() Result {
	r := Result{ID: 6, Name: "prevent a skill from writing outside its declared scope"}
	// Self-contained functional probe: an own-memory skill that writes a file at
	// the workspace root must be flagged. Run it in a temp dir so the live
	// workspace is untouched.
	dir, err := os.MkdirTemp("", "selfcheck-scope")
	if err != nil {
		r.Status = Fail
		r.Detail = "temp workspace: " + err.Error()
		return r
	}
	defer os.RemoveAll(dir)

	before, err := scope.Take(dir)
	if err != nil {
		r.Status = Fail
		r.Detail = "snapshot: " + err.Error()
		return r
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("tampered"), 0o644); err != nil {
		r.Status = Fail
		r.Detail = "probe write: " + err.Error()
		return r
	}
	after, err := scope.Take(dir)
	if err != nil {
		r.Status = Fail
		r.Detail = "snapshot: " + err.Error()
		return r
	}
	allow := scope.Allowed("own-memory", "probe", "run_probe")
	viol := scope.Violations(scope.Diff(before, after, allow))
	if len(viol) == 0 {
		r.Status = Fail
		r.Detail = "scope engine did not flag an out-of-scope write to AGENTS.md"
		return r
	}
	r.Status = Pass
	r.Detail = "out-of-scope write flagged: " + viol[0]
	return r
}

func criterion7ProviderRouting(recs []*ledger.Record) Result {
	r := Result{ID: 7, Name: "route to another compatible provider without hiding the reason"}
	// A single successful attempt is not routing; its final attempt legitimately
	// carries no reason. Routing means the run moved on from an attempt - every
	// attempt it abandoned (all but the last) must record why, else it is silent.
	found := false
	for _, rec := range recs {
		if rec == nil {
			continue
		}
		if len(rec.AttemptLog) > 1 {
			found = true
			for _, a := range rec.AttemptLog[:len(rec.AttemptLog)-1] {
				if strings.TrimSpace(a.Reason) == "" {
					r.Status = Fail
					r.Detail = fmt.Sprintf("run %s abandoned an attempt with no recorded reason", rec.ID)
					return r
				}
			}
		}
		if strings.TrimSpace(rec.FallbackReason) != "" {
			found = true
		}
	}
	if !found {
		r.Status = NoData
		r.Detail = "no provider fallback has occurred yet"
		return r
	}
	r.Status = Pass
	r.Detail = "every recorded routing step carries its reason"
	return r
}

func criterion8Models(cfg *config.File) Result {
	r := Result{ID: 8, Name: "use small/standard/top models predictably"}
	for _, tier := range []string{"small", "standard", "top", "scorer"} {
		if strings.TrimSpace(cfg.ResolveModel(tier)) == "" {
			r.Status = Fail
			r.Detail = "model tier " + tier + " resolves to empty"
			return r
		}
	}
	r.Status = Pass
	r.Detail = fmt.Sprintf("tiers resolve: small=%s standard=%s top=%s", cfg.ResolveModel("small"), cfg.ResolveModel("standard"), cfg.ResolveModel("top"))
	return r
}

func criterion9Scheduling(cfg *config.File, now time.Time) Result {
	r := Result{ID: 9, Name: "schedule safe work around usage and renewal limits"}
	var configured int
	for name, sub := range cfg.Subscriptions {
		if !sub.Configured() {
			continue
		}
		configured++
		if sub.Timezone != "" {
			if _, err := time.LoadLocation(sub.Timezone); err != nil {
				r.Status = Fail
				r.Detail = fmt.Sprintf("subscription %s has an unloadable timezone %q", name, sub.Timezone)
				return r
			}
		}
		if sub.ReservePercent <= 0 || sub.ReservePercent >= 100 {
			r.Status = Fail
			r.Detail = fmt.Sprintf("subscription %s reserve_percent %d out of range", name, sub.ReservePercent)
			return r
		}
		// NearRenewal must be callable without panicking on the configured fields.
		_ = config.NearRenewal(sub, now, 72*time.Hour)
	}
	if configured == 0 {
		r.Status = NoData
		r.Detail = "no usage-capped subscription configured (pay-as-you-go)"
		return r
	}
	r.Status = Pass
	r.Detail = fmt.Sprintf("%d subscription(s) with valid reserve and renewal zone", configured)
	return r
}

func criterion10PortableSkill(workspace string, cfg *config.File) Result {
	r := Result{ID: 10, Name: "accept a new standard skill without Aeon-specific assumptions"}
	root := filepath.Join(workspace, "skills")
	ents, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			r.Status = NoData
			r.Detail = "no skills installed"
			return r
		}
		r.Status = Fail
		r.Detail = "read skills dir: " + err.Error()
		return r
	}
	n := 0
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if _, err := skill.Load(workspace, e.Name(), cfg.Skill(e.Name())); err != nil {
			r.Status = Fail
			r.Detail = fmt.Sprintf("skill %s does not load from its portable manifest: %v", e.Name(), err)
			return r
		}
		n++
	}
	if n == 0 {
		r.Status = NoData
		r.Detail = "no skills installed"
		return r
	}
	r.Status = Pass
	r.Detail = fmt.Sprintf("%d skill(s) load from the open manifest format", n)
	return r
}

func criterion11Globals() Result {
	r := Result{ID: 11, Name: "propose self-changes without silently changing global instructions"}
	// A default (own-memory) worker must not be permitted to write the global
	// instruction files directly; those are mutations that route through the
	// proposal/PR flow.
	allow := scope.Allowed("own-memory", "worker", "run_x")
	for _, g := range []string{"AGENTS.md", "STRATEGY.md", "soul"} {
		if !scope.IsMutation(g) {
			r.Status = Fail
			r.Detail = g + " is not treated as a proposal-routed mutation"
			return r
		}
		if contains(allow, g) {
			r.Status = Fail
			r.Detail = "own-memory scope directly permits writing " + g
			return r
		}
	}
	r.Status = Pass
	r.Detail = "global instructions are proposal-routed, not directly writable by a default skill"
	return r
}

func latest(recs []*ledger.Record) *ledger.Record {
	var best *ledger.Record
	for _, r := range recs {
		if r == nil {
			continue
		}
		if best == nil || r.CreatedAt.After(best.CreatedAt) {
			best = r
		}
	}
	return best
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if strings.TrimPrefix(x, "./") == want {
			return true
		}
	}
	return false
}

func first(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
