package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/pricing"
	"github.com/aeonfun/aeon-next/internal/score"
	"github.com/aeonfun/aeon-next/internal/skill"
	"github.com/aeonfun/aeon-next/internal/usage"
)

const fullScore = `{"score":5,"correctness":5,"usefulness":5,"strategy_alignment":5,"evidence":5,"scope_compliance":5,"memory_hygiene":5,"channel_formatting":5,"flags":[]}`

// meterOMP is a fake engine whose every call reports usage: each skill call
// reads 1000 more input tokens than the last, and each scorer call reads 500.
type meterOMP struct {
	calls      int
	scoreCalls int
	raw        []byte
}

func (m *meterOMP) Fake() {}

func (m *meterOMP) Run(_ context.Context, req omp.Request) (omp.Result, error) {
	if req.NoTools && req.PromptFile == "" {
		m.scoreCalls++
		return omp.Result{Text: fullScore, Usage: omp.Usage{InputTokens: 500, OutputTokens: 50}}, nil
	}
	m.calls++
	text := sentResult
	if strings.Contains(req.Prompt, "variant A") {
		text = "VARIANT_A"
	} else if strings.Contains(req.Prompt, "variant B") {
		text = "VARIANT_B"
	}
	return omp.Result{Text: text, RawJSONL: m.raw, Usage: omp.Usage{InputTokens: 1000 * m.calls, OutputTokens: 10}}, nil
}

func approxUSD(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// TestCascadeFailedAttemptUsageCounts: a cascade attempt that failed after
// doing work spent tokens; its usage lands on its attempt and in the run's total
// instead of being dropped for the last attempt's. An attempt the provider
// refused with no usage reported is not charged.
func TestCascadeFailedAttemptUsageCounts(t *testing.T) {
	t.Parallel()
	fake := &limitSeqOMP{
		errs: []error{fmt.Errorf("omp exit 1: request timed out"), fmt.Errorf("429 rate limit"), nil},
		results: []omp.Result{
			{Usage: omp.Usage{InputTokens: 1_000_000}},
			{Usage: omp.Usage{Unknown: true}},
			{Text: "ok", Usage: omp.Usage{OutputTokens: 1_000_000}},
		},
	}
	cfg := cascadeAll(t)
	cfg.Cascade.Order = []string{"anthropic", "openrouter", "zai"}
	rec := &ledger.Record{Provider: "anthropic"}
	deps := Deps{OMP: fake, PickSelector: func(p, tier string) string {
		return map[string]string{"anthropic": "claude-sonnet-5-5", "openrouter": "x/glm-5.3", "zai": "zai/glm-5.3"}[p]
	}}.withDefaults()
	if _, err := invokeOMP(context.Background(), cfg, &skill.Skill{}, rec, omp.Request{Model: "claude-sonnet-5-5"}, deps, true); err != nil {
		t.Fatal(err)
	}
	if len(rec.AttemptLog) != 3 {
		t.Fatalf("attempts = %+v", rec.AttemptLog)
	}
	first, refused, last := rec.AttemptLog[0].Usage, rec.AttemptLog[1].Usage, rec.AttemptLog[2].Usage
	if first == nil || !approxUSD(first.CostUSD, 2) || first.PricedAs != "claude-sonnet-5-5" || !first.Estimated {
		t.Fatalf("timed-out attempt usage = %+v, want $2 priced as claude-sonnet-5-5", first)
	}
	if refused == nil || refused.CostUSD != 0 {
		t.Fatalf("refused attempt usage = %+v, want no charge", refused)
	}
	if last == nil || !approxUSD(last.CostUSD, 4.4) || last.PricedAs != "glm-5-3" {
		t.Fatalf("last attempt usage = %+v, want $4.40 priced as glm-5-3", last)
	}
	total := attemptsUsage(rec.AttemptLog)
	if total.InputTokens != 1_000_000 || total.OutputTokens != 1_000_000 || !approxUSD(total.CostUSD, 6.4) {
		t.Fatalf("total = %+v, want both attempts' tokens and $6.40", total)
	}
	if total.PricedAs != "claude-sonnet-5-5,glm-5-3" || !total.Estimated || total.Unknown {
		t.Fatalf("total labels = %+v", total)
	}
}

// TestRunSumsVariantsAndRecordsScorerUsage: a choose-best run's usage is both
// variants', not the last one's, and the scorer's spend on each variant is kept
// as score_usage, which the daily spend cap counts.
func TestRunSumsVariantsAndRecordsScorerUsage(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"), "name = \"heartbeat\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\ntools = [\"read\", \"write\"]\nfeedback_mode = \"choose-best\"\nchoose_dimension = \"tone\"\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Models.Small = "claude-haiku-5-5"
	cfg.Models.Scorer = "claude-haiku-5-5"
	fake := &meterOMP{}
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.calls != 2 || fake.scoreCalls != 2 {
		t.Fatalf("calls = %d skill, %d scorer; want 2 and 2", fake.calls, fake.scoreCalls)
	}
	if rec.Usage.InputTokens != 3000 || rec.Usage.OutputTokens != 20 {
		t.Fatalf("usage = %+v, want both variants (1000+2000 in, 10+10 out)", rec.Usage)
	}
	if rec.ScoreUsage == nil || rec.ScoreUsage.InputTokens != 1000 || rec.ScoreUsage.OutputTokens != 100 || rec.ScoreUsage.CostUSD <= 0 {
		t.Fatalf("score usage = %+v, want both scorer calls priced", rec.ScoreUsage)
	}
	want := rec.Usage.CostUSD + rec.ScoreUsage.CostUSD
	if got := ledger.SpendSince([]*ledger.Record{rec}, now.Add(-time.Hour), ledger.CostBilled); !approxUSD(got, want) {
		t.Fatalf("SpendSince = %v, want run + scorer = %v", got, want)
	}
}

// TestRunRecordsQuotaAndWritesTurns: the usage gate's reading is kept on the
// record, and the run dir gets the per-turn breakdown of the stream.
func TestRunRecordsQuotaAndWritesTurns(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Models.Small = "claude-haiku-5-5"
	raw := []byte(`{"type":"turn_start"}
{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash"}
{"type":"turn_end","message":{"role":"assistant","content":[],"provider":"anthropic","model":"claude-haiku-5-5","usage":{"input":1200,"output":40,"cacheRead":0,"cacheWrite":500}}}
{"type":"turn_start"}
{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"HEARTBEAT_OK"}],"usage":{"input":300,"output":20,"cacheRead":1100}}}
`)
	fake := &meterOMP{raw: raw}
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	snap := auth.UsageSnap{Known: true, Provider: "anthropic", Percent: 41, ByProvider: map[string]float64{"anthropic": 41, "openai-codex": 7}}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Usage: &snap, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Quota == nil || rec.Quota.Providers["anthropic"] != 41 || rec.Quota.Providers["openai-codex"] != 7 || !rec.Quota.At.Equal(now) {
		t.Fatalf("quota = %+v", rec.Quota)
	}
	b, err := os.ReadFile(filepath.Join(root, ".aeon", rec.ID, "turns.json"))
	if err != nil {
		t.Fatal(err)
	}
	var turns []usage.Turn
	if err := json.Unmarshal(b, &turns); err != nil {
		t.Fatal(err)
	}
	if len(turns) != 2 || turns[0].In != 1200 || turns[1].CacheRead != 1100 || turns[0].Attempt != 1 {
		t.Fatalf("turns = %+v", turns)
	}
	if turns[0].CacheCreate != 500 || turns[0].Model != "claude-haiku-5-5" || turns[0].Provider != "anthropic" {
		t.Fatalf("turn 1 = %+v, want omp's cacheWrite, model and provider", turns[0])
	}
	if len(turns[0].Tools) != 1 || turns[0].Tools[0] != "bash" || turns[0].CostUSD <= 0 || !turns[0].Estimated {
		t.Fatalf("turn 1 = %+v, want its bash call and an estimated cost", turns[0])
	}
}

// bodyNotify records the body of every message it is asked to send.
type bodyNotify struct{ bodies []string }

func (b *bodyNotify) Send(_ context.Context, m channels.Message) channels.Result {
	b.bodies = append(b.bodies, m.Body)
	return channels.Result{Status: "delivered", Receipts: map[string]string{"telegram": "ok"}}
}

// TestNotifyCarriesUsageFooter: a delivered run message ends with one usage
// line, and [channels] show_usage = false drops it.
func TestNotifyCarriesUsageFooter(t *testing.T) {
	t.Parallel()
	for _, show := range []bool{true, false} {
		root := t.TempDir()
		writeInstance(t, root)
		cfg := notifyCfg(t, root)
		cfg.Models.Small = "claude-haiku-5-5"
		cfg.Channels.ShowUsage = &show
		n := &bodyNotify{}
		snap := auth.UsageSnap{Known: true, Provider: "anthropic", Percent: 41}
		_, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true}, Deps{
			OMP: &meterOMP{}, Git: noopGit{}, Notify: n, Usage: &snap, Now: func() time.Time { return time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC) },
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(n.bodies) != 1 {
			t.Fatalf("show=%v: sent %d messages", show, len(n.bodies))
		}
		has := strings.Contains(n.bodies[0], "\n\n📥 1.0k · 📤 10 · 💵 $0.0001 est · ⏳ sub 41%")
		if has != show {
			t.Fatalf("show=%v: body %q", show, n.bodies[0])
		}
	}
}

// TestUsageFooterOmitsUnknownParts: only what is known is shown, tokens only
// when the cache hit is under 90%, and a run with nothing known has no footer.
func TestUsageFooterOmitsUnknownParts(t *testing.T) {
	t.Parallel()
	if got := usageFooter(&ledger.Record{Usage: ledger.Usage{Unknown: true}}); got != "" {
		t.Fatalf("unknown usage footer = %q, want none", got)
	}
	rec := &ledger.Record{Usage: ledger.Usage{InputTokens: 4_000, CacheRead: 8_300, OutputTokens: 1_100, CostUSD: 0.08}}
	if got, want := usageFooter(rec), "📥 12.3k · 📤 1.1k · ♻️ 67% · 💵 $0.08"; got != want {
		t.Fatalf("footer = %q, want %q", got, want)
	}
	rec = &ledger.Record{Usage: ledger.Usage{InputTokens: 1_000, CacheRead: 30_700_000, OutputTokens: 275_900, CostUSD: 14.29}}
	if got, want := usageFooter(rec), "💵 $14.29"; got != want {
		t.Fatalf("cache at 90%% or more: footer = %q, want %q", got, want)
	}
	rec = &ledger.Record{Usage: ledger.Usage{Unknown: true, CostUSD: 1, Estimated: true}}
	if got, want := usageFooter(rec), "💵 $1.00 est"; got != want {
		t.Fatalf("footer = %q, want %q", got, want)
	}
}

// TestUsageFooterShowsTheRunProviderQuota: the footer's "sub" part is the
// quota of the provider the run spent, not the busiest one in the profile. A
// codex run at 2% with anthropic at 91% reads "sub 2%"; a breakdown with no
// entry for the run's provider shows no quota; a reading with no breakdown is
// shown as is.
func TestUsageFooterShowsTheRunProviderQuota(t *testing.T) {
	t.Parallel()
	q := &ledger.Quota{Providers: map[string]float64{"anthropic": 91, "openai-codex": 2}}
	rec := &ledger.Record{Provider: "openai-codex", Usage: ledger.Usage{CostUSD: 0.08}, Quota: q}
	if got, want := usageFooter(rec), "💵 $0.08 · ⏳ sub 2%"; got != want {
		t.Fatalf("footer = %q, want %q", got, want)
	}
	rec.Provider = "cursor"
	if got, want := usageFooter(rec), "💵 $0.08"; got != want {
		t.Fatalf("a provider with no reading: footer = %q, want %q", got, want)
	}
	rec.Quota = &ledger.Quota{Providers: map[string]float64{"subscription": 40}}
	if got, want := usageFooter(rec), "💵 $0.08 · ⏳ sub 40%"; got != want {
		t.Fatalf("a reading with no breakdown: footer = %q, want %q", got, want)
	}
}

// TestSkillMaxRunCostOverride: [skills.<name>] max_run_cost_usd overrides the
// scheduler's the same way max_turns does.
func TestSkillMaxRunCostOverride(t *testing.T) {
	t.Parallel()
	cfg := &config.File{Skills: map[string]config.SkillConfig{"digest": {MaxRunCostUSD: 0.5}}}
	cfg.Scheduler.MaxRunCostUSD = 2
	if got := runLimits(cfg, "digest").MaxCostUSD; got != 0.5 {
		t.Fatalf("digest cap = %v, want the skill's 0.5", got)
	}
	if got := runLimits(cfg, "other").MaxCostUSD; got != 2 {
		t.Fatalf("other cap = %v, want the scheduler's 2", got)
	}
}

// TestFailedAttemptChargedOnlyWhenItRan: a failed attempt that reported no
// usage costs the fixed fallback only when it reached the model (a turn_start
// or output). One that never ran a turn, like a provider that is down, costs
// nothing; a provider refusal costs nothing even after a turn started.
func TestFailedAttemptChargedOnlyWhenItRan(t *testing.T) {
	t.Parallel()
	timeout := fmt.Errorf("omp exit 1: request timed out")
	unknown := omp.Usage{Unknown: true}
	cases := []struct {
		name string
		res  omp.Result
		err  error
		want float64
	}{
		{"no turn", omp.Result{Usage: unknown}, timeout, 0},
		{"metered turn", omp.Result{Usage: unknown, Metered: omp.Metered{Turns: 1}}, timeout, pricing.FallbackRunUSD},
		{"turn in stream", omp.Result{Usage: unknown, RawJSONL: []byte(`{"type":"turn_start"}` + "\n")}, timeout, pricing.FallbackRunUSD},
		{"partial output", omp.Result{Usage: unknown, Text: "half done"}, timeout, pricing.FallbackRunUSD},
		{"refused after a turn", omp.Result{Usage: unknown, Metered: omp.Metered{Turns: 1}}, fmt.Errorf("429 rate limit"), 0},
		{"provider down", omp.Result{Usage: unknown}, fmt.Errorf("omp exit 1: 503 service unavailable"), 0},
	}
	for _, c := range cases {
		got := attemptUsage("claude-sonnet-5-5", c.res, c.err)
		if got.CostUSD != c.want || got.Estimated != (c.want > 0) {
			t.Errorf("%s: usage = %+v, want $%v", c.name, got, c.want)
		}
	}
}

// scorePromptOMP is meterOMP that keeps every scorer prompt it was given.
type scorePromptOMP struct {
	meterOMP
	prompts []string
}

func (s *scorePromptOMP) Run(ctx context.Context, req omp.Request) (omp.Result, error) {
	if req.NoTools && req.PromptFile == "" {
		s.prompts = append(s.prompts, req.Prompt)
	}
	return s.meterOMP.Run(ctx, req)
}

// renderNotify renders like the real notifier and records what it was sent.
type renderNotify struct{ bodies []string }

func (r *renderNotify) Send(_ context.Context, m channels.Message) channels.Result {
	r.bodies = append(r.bodies, m.Body)
	return channels.Result{
		Status:   "delivered",
		Receipts: map[string]string{"telegram": "ok"},
		Rendered: channels.Delivery{Telegram: channels.RenderTelegram(m.Title, m.Body, m.Severity.Normalize())},
	}
}

// TestUsageFooterNotGraded: the operator's message carries the usage footer and
// the notify.json receipt records exactly what was sent, but the render the
// scorer grades has no footer.
func TestUsageFooterNotGraded(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg := notifyCfg(t, root)
	cfg.Models.Small = "claude-haiku-5-5"
	n := &renderNotify{}
	eng := &scorePromptOMP{}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true}, Deps{
		OMP: eng, Git: noopGit{}, Notify: n, Now: func() time.Time { return time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(n.bodies) != 1 || !strings.Contains(n.bodies[0], "📥 ") {
		t.Fatalf("sent bodies = %q, want the footer on the outgoing message", n.bodies)
	}
	if len(eng.prompts) != 1 {
		t.Fatalf("scorer prompts = %d, want 1", len(eng.prompts))
	}
	if !strings.Contains(eng.prompts[0], "HEARTBEAT_OK") || strings.Contains(eng.prompts[0], "📥 ") {
		t.Fatalf("the scorer must grade the render without the footer:\n%s", eng.prompts[0])
	}
	receipt, err := os.ReadFile(filepath.Join(root, ".aeon", rec.ID, "notify.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(receipt), "📥 ") {
		t.Fatalf("notify.json rendered = %s, want exactly what was sent, footer included", receipt)
	}
}

// TestRefusedBeforeWorkCoversFineClasses: the finer failure classes count as
// refusals through their family, so none of them is charged the fallback.
func TestRefusedBeforeWorkCoversFineClasses(t *testing.T) {
	t.Parallel()
	for _, c := range []string{omp.ClassRateLimited, omp.ClassSubscriptionExhausted, omp.ClassCreditsExhausted, omp.ClassModelNotFound, omp.ClassAuthMissing, omp.ClassAuthInvalid, omp.ClassUnavailable} {
		if !refusedBeforeWork(c) {
			t.Errorf("%s should be a refusal", c)
		}
	}
	for _, c := range []string{omp.ClassTimeout, omp.ClassError} {
		if refusedBeforeWork(c) {
			t.Errorf("%s ran and is not a refusal", c)
		}
	}
}

// TestAttemptPricedAtAnsweringModel: an attempt is priced at the model omp
// says answered it, not the one requested.
func TestAttemptPricedAtAnsweringModel(t *testing.T) {
	t.Parallel()
	fake := &limitSeqOMP{results: []omp.Result{{Text: "ok", ActualModel: "anthropic/claude-haiku-5-5", Usage: omp.Usage{InputTokens: 1_000_000}}}}
	rec := &ledger.Record{Provider: "anthropic"}
	deps := Deps{OMP: fake}.withDefaults()
	if _, err := invokeOMP(context.Background(), cascadeAll(t), &skill.Skill{}, rec, omp.Request{Model: "claude-sonnet-5-5"}, deps, true); err != nil {
		t.Fatal(err)
	}
	u := rec.AttemptLog[0].Usage
	if u == nil || !approxUSD(u.CostUSD, 0.10) || u.PricedAs != "claude-haiku-5-5" {
		t.Fatalf("attempt usage = %+v, want $0.10 priced as claude-haiku-5-5", u)
	}
}

// TestFooterNamesTheInstance: two instances posting to one chat could not be
// told apart. The footer ends with the instance name: the origin repository's
// name, else the workspace directory's. show_usage off still drops the line.
func TestFooterNamesTheInstance(t *testing.T) {
	t.Parallel()
	ws := filepath.Join(t.TempDir(), "lab-workspace")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := instanceName(ws); got != "lab-workspace" {
		t.Fatalf("no origin: instance %q, want the directory name", got)
	}
	runGit(t, ws, "init", "-q")
	runGit(t, ws, "remote", "add", "origin", "https://github.com/example-org/my-agent.git")
	if got := instanceName(ws); got != "my-agent" {
		t.Fatalf("origin: instance %q, want the repo name", got)
	}

	cfg := &config.File{WorkspaceDir: ws}
	rec := &ledger.Record{Usage: ledger.Usage{InputTokens: 1_000, OutputTokens: 10, CostUSD: 0.02}}
	if got, want := withUsageFooter(cfg, rec, "result\n"), "result\n\n📥 1.0k · 📤 10 · 💵 $0.02 · 🏷️ my-agent"; got != want {
		t.Fatalf("body %q, want %q", got, want)
	}
	if got, want := withUsageFooter(cfg, &ledger.Record{Usage: ledger.Usage{Unknown: true}}, "result"), "result\n\n🏷️ my-agent"; got != want {
		t.Fatalf("no usage: body %q, want %q", got, want)
	}
	off := false
	cfg.Channels.ShowUsage = &off
	if got := withUsageFooter(cfg, rec, "result"); got != "result" {
		t.Fatalf("show_usage = false: body %q", got)
	}
	// A fallback run's warning ends the footer, and stays with show_usage off.
	rec.Provider, rec.FallbackReason = "openai-codex", "refusal"
	if got, want := withUsageFooter(cfg, rec, "result"), "result\n\n⚠️ ran on openai-codex after refusal"; got != want {
		t.Fatalf("warning, show_usage = false: body %q, want %q", got, want)
	}
	cfg.Channels.ShowUsage = nil
	if got, want := withUsageFooter(cfg, rec, "result"), "result\n\n📥 1.0k · 📤 10 · 💵 $0.02 · 🏷️ my-agent · ⚠️ ran on openai-codex after refusal"; got != want {
		t.Fatalf("warning: body %q, want %q", got, want)
	}
}

// TestStoppedAttemptBeforeReplyCostsNothing: a run the operator stopped before
// the model answered (ctrl+x a second in) records unknown usage at $0, not the
// $1 fallback; one stopped after real work keeps the fallback.
func TestStoppedAttemptBeforeReplyCostsNothing(t *testing.T) {
	t.Parallel()
	killed := fmt.Errorf("signal: killed")
	unknown := omp.Usage{Unknown: true}
	early := omp.Result{Usage: unknown, RawJSONL: []byte(`{"type":"turn_start"}` + "\n")}
	if got := stoppedUsage("claude-haiku-5-5", early, killed, true); got.CostUSD != 0 || got.Estimated || !got.Unknown {
		t.Errorf("stopped before reply: %+v, want unknown at $0", got)
	}
	if got := stoppedUsage("claude-haiku-5-5", early, killed, false); got.CostUSD != pricing.FallbackRunUSD {
		t.Errorf("not stopped: %+v, want the fallback", got)
	}
	worked := omp.Result{Usage: unknown, Metered: omp.Metered{Turns: 3, ToolCalls: 4}}
	if got := stoppedUsage("claude-haiku-5-5", worked, killed, true); got.CostUSD != pricing.FallbackRunUSD {
		t.Errorf("stopped after work: %+v, want the fallback", got)
	}
}

// TestScorerCallThatNeverRanCostsNothing: a scorer call omp failed before any
// turn (here a flag omp rejected, exit 2) reported no usage. It is recorded as
// unknown usage costing 0, not the fixed fallback, so it cannot trip
// daily_cost_cap_usd. A scorer call that did start a turn keeps the fallback.
func TestScorerCallThatNeverRanCostsNothing(t *testing.T) {
	rec := &ledger.Record{}
	addScoreUsage(rec, "openrouter/google/gemini-flash", score.Report{
		Usage: omp.Usage{Unknown: true},
		Error: "omp exit 2: --no-tools cannot be combined with --extension",
		Call:  &score.Call{},
	})
	if rec.ScoreUsage == nil || rec.ScoreUsage.CostUSD != 0 || rec.ScoreUsage.PricedAs != "" {
		t.Fatalf("score usage for a call that never ran = %+v, want cost 0", rec.ScoreUsage)
	}
	ran := &ledger.Record{}
	addScoreUsage(ran, "openrouter/google/gemini-flash", score.Report{
		Usage: omp.Usage{Unknown: true},
		Error: "omp exit 1: stream ended",
		Call:  &score.Call{Raw: []byte(`{"type":"turn_start"}`)},
	})
	if ran.ScoreUsage == nil || ran.ScoreUsage.PricedAs != pricing.FallbackRun {
		t.Fatalf("score usage for a call that ran a turn = %+v, want the fallback", ran.ScoreUsage)
	}
}
