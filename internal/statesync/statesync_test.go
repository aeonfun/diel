package statesync

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/providerpause"
)

// TestResolveRefusesUnknownConflict pins that a conflict outside the known
// derived rollups is NOT auto-resolved - the caller must abort the rebase so a
// real content conflict is never silently discarded.
func TestResolveRefusesUnknownConflict(t *testing.T) {
	ws := t.TempDir()
	if err := Resolve(ws, []string{"memory/cron-state.json", "output/heartbeat/latest.md"}); err == nil {
		t.Fatal("expected an error for a non-rollup conflict")
	}
}

// TestResolveRebuildsCronAndRanking pins that resolving a cron-state conflict
// regenerates cron-state.json from the event ledger (discarding a stale/garbled
// value) and writes the derived ranking.
func TestResolveRebuildsCronAndRanking(t *testing.T) {
	ws := t.TempDir()
	s := ledger.New(ws)
	base := time.Date(2026, 9, 12, 8, 0, 0, 0, time.UTC)
	yes := true
	for i, r := range []*ledger.Record{
		{ID: "run_x1", Skill: "heartbeat", Status: ledger.StatusCompleted, SkillSuccess: &yes, CreatedAt: base, CompletedAt: &base},
		{ID: "run_x2", Skill: "heartbeat", Status: ledger.StatusCompleted, SkillSuccess: &yes, CreatedAt: base.Add(time.Minute), CompletedAt: &base},
	} {
		_ = i
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	// A garbage cron-state.json standing in for a bad three-way merge.
	if err := os.WriteFile(s.CronPath(), []byte(`{"heartbeat":{"total_runs":99}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Resolve(ws, []string{"memory/cron-state.json", "memory/skill-health/ranking.json"}); err != nil {
		t.Fatal(err)
	}
	m, _ := s.LoadCron()
	if e := m["heartbeat"]; e.TotalRuns != 2 || e.TotalSuccess != 2 {
		t.Fatalf("cron not rebuilt from ledger: %+v", e)
	}
	if _, err := os.Stat(filepath.Join(ws, "memory", "skill-health", "ranking.json")); err != nil {
		t.Fatalf("ranking not written: %v", err)
	}
}

// TestResolveUnionsLog pins that a conflicted daily log is merged as the union
// of both sides' run blocks: conflict markers dropped, each run_id once, ordered.
func TestResolveUnionsLog(t *testing.T) {
	ws := t.TempDir()
	logPath := filepath.Join(ws, "memory", "logs", "2026-09-12.md")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	// A conflicted log: a shared block on both sides, plus one unique block each,
	// wrapped in git conflict markers.
	conflicted := "\n### heartbeat\n- run_id: run_a\n- status: running-complete\n" +
		"<<<<<<< HEAD\n\n### digest\n- run_id: run_b\n- status: running-complete\n" +
		"=======\n\n### digest\n- run_id: run_c\n- status: running-complete\n" +
		">>>>>>> theirs\n"
	if err := os.WriteFile(logPath, []byte(conflicted), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Resolve(ws, []string{"memory/logs/2026-09-12.md"}); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Contains(s, "<<<<<<<") || strings.Contains(s, ">>>>>>>") || strings.Contains(s, "=======") {
		t.Fatalf("conflict markers survived:\n%s", s)
	}
	for _, id := range []string{"run_a", "run_b", "run_c"} {
		if strings.Count(s, id) != 1 {
			t.Fatalf("run_id %s should appear exactly once:\n%s", id, s)
		}
	}
	// Ordered by run_id: a before b before c.
	if !(strings.Index(s, "run_a") < strings.Index(s, "run_b") && strings.Index(s, "run_b") < strings.Index(s, "run_c")) {
		t.Fatalf("blocks not ordered by run_id:\n%s", s)
	}
}

// TestResolveKeepsEngineAndSkillEntries: the engine's marked entry and the
// skill's own entry for the same run are different entries, so a conflict
// merge keeps both instead of dropping one as a duplicate run_id.
func TestResolveKeepsEngineAndSkillEntries(t *testing.T) {
	ws := t.TempDir()
	logPath := filepath.Join(ws, "memory", "logs", "2026-10-08.md")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	conflicted := "\n### digest\n- run_id: run_a\n- summary: three items\n" + ledger.EngineLogEntry("digest", "run_a", "completed") +
		"<<<<<<< HEAD\n" + ledger.EngineLogEntry("heartbeat", "run_b", "failed") +
		"=======\n" + ledger.EngineLogEntry("heartbeat", "run_b", "failed") + ">>>>>>> theirs\n"
	if err := os.WriteFile(logPath, []byte(conflicted), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Resolve(ws, []string{"memory/logs/2026-10-08.md"}); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, "- summary: three items") || !strings.Contains(s, ledger.EngineLogEntry("digest", "run_a", "completed")) {
		t.Fatalf("one of run_a's two entries was dropped:\n%s", s)
	}
	if strings.Count(s, "run_b") != 1 {
		t.Fatalf("the same engine entry on both sides must merge to one:\n%s", s)
	}
}

// TestResolveLogFromStages replays a real laptop/Actions race: both sides
// appended a failed vuln-scanner entry under a log that already held skill notes
// with no run_id. git pulls the shared heading and status line out of the hunk,
// so reading the marked file would fold both runs into one block; the merge must
// keep every note and both runs, each whole, spaced as the sides were.
func TestResolveLogFromStages(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	t.Run("title", func(t *testing.T) { resolveLogFromStages(t, "# 2026-10-09\n\n") })
	t.Run("no title", func(t *testing.T) { resolveLogFromStages(t, "") })
}

func resolveLogFromStages(t *testing.T, title string) {
	ws := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil && args[0] != "merge" {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	rel := "memory/logs/2026-10-09.md"
	logPath := filepath.Join(ws, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(logPath, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	base := title + "### repo-radar\n\n- Fed 18 repos.\n" + ledger.EngineLogEntry("repo-radar", "run_1", "completed") +
		"\n### vuln-scanner\n\n- Confirmed 2, staged.\n" + ledger.EngineLogEntry("vuln-scanner", "run_2", "completed")
	git("init", "-q", "-b", "main")
	write(base)
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	git("checkout", "-q", "-b", "other")
	write(base + ledger.EngineLogEntry("vuln-scanner", "run_4", "failed"))
	git("commit", "-q", "-am", "other")
	git("checkout", "-q", "main")
	write(base + ledger.EngineLogEntry("vuln-scanner", "run_3", "failed"))
	git("commit", "-q", "-am", "main")
	git("merge", "-q", "other")
	if u, _ := exec.Command("git", "-C", ws, "ls-files", "-u").Output(); len(u) == 0 {
		t.Fatal("setup: the merge did not conflict")
	}

	if err := Resolve(ws, []string{rel}); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if want := base + ledger.EngineLogEntry("vuln-scanner", "run_3", "failed") + ledger.EngineLogEntry("vuln-scanner", "run_4", "failed"); s != want {
		t.Fatalf("union:\n%q\nwant:\n%q", s, want)
	}
	for _, want := range []string{
		"### repo-radar\n\n- Fed 18 repos.\n",
		"### vuln-scanner\n\n- Confirmed 2, staged.\n",
		ledger.EngineLogEntry("repo-radar", "run_1", "completed"),
		ledger.EngineLogEntry("vuln-scanner", "run_2", "completed"),
		ledger.EngineLogEntry("vuln-scanner", "run_3", "failed"),
		ledger.EngineLogEntry("vuln-scanner", "run_4", "failed"),
	} {
		if strings.Count(s, want) != 1 {
			t.Fatalf("want exactly one %q in:\n%s", want, s)
		}
	}
}

// TestResolveLogKeepsSameSideBlocks: blocks within one side are all kept, even
// when they share a run_id (a scan per repo) or repeat verbatim, a block both
// sides hold appears once, and the result is our blocks then theirs, in order.
func TestResolveLogKeepsSameSideBlocks(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ws := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil && args[0] != "merge" {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	rel := "memory/logs/2026-10-10.md"
	logPath := filepath.Join(ws, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(logPath, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	scanA := "### scan\n- run_id: R1\n- repo A: 3 issues\n"
	scanB := "### scan\n- run_id: R1\n- repo B: 5 issues\n"
	note := "### note\n- checked the queue\n"
	shared := "### shared\n- run_id: R2\n- seen by both\n"
	other := "### other\n- run_id: R3\n- theirs only\n"
	base := "# 2026-10-10\n"
	git("init", "-q", "-b", "main")
	write(base)
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	git("checkout", "-q", "-b", "other")
	write(base + "\n" + shared + "\n" + other)
	git("commit", "-q", "-am", "other")
	git("checkout", "-q", "main")
	write(base + "\n" + scanA + "\n" + scanB + "\n" + note + "\n" + note + "\n" + shared)
	git("commit", "-q", "-am", "main")
	git("merge", "-q", "other")
	if u, _ := exec.Command("git", "-C", ws, "ls-files", "-u").Output(); len(u) == 0 {
		t.Fatal("setup: the merge did not conflict")
	}

	if err := Resolve(ws, []string{rel}); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	want := base + "\n" + scanA + "\n" + scanB + "\n" + note + "\n" + note + "\n" + shared + "\n" + other
	if string(out) != want {
		t.Fatalf("merged log:\n%s\nwant:\n%s", out, want)
	}
}

// TestResolveLogKeepsAddedCopy: a block we hold once that their side holds
// twice keeps both copies; dropping the second as "already ours" loses it.
func TestResolveLogKeepsAddedCopy(t *testing.T) {
	note := "### note\n- checked the queue\n"
	mine := "### mine\n- run_id: R1\n- ours only\n"
	base := "# 2026-10-11\n\n" + note
	got := resolveLogConflict(t, base, base+"\n"+mine, base+"\n"+note)
	if want := base + "\n" + mine + "\n" + note; got != want {
		t.Fatalf("merged log:\n%s\nwant:\n%s", got, want)
	}
}

// TestResolveLogKeepsEdit: a skill block one side edited after publishing is
// in the base but gone from that side, so the stale copy on the other side is
// dropped and only the edit is kept, whichever side made it.
func TestResolveLogKeepsEdit(t *testing.T) {
	note := "### note\n- checked the queue\n"
	edited := "### note\n- checked the queue, 2 stuck\n"
	mine := "### mine\n- run_id: R1\n- ours only\n"
	theirs := "### theirs\n- run_id: R2\n- theirs only\n"
	title := "# 2026-10-11\n\n"
	base := title + note
	t.Run("ours", func(t *testing.T) {
		got := resolveLogConflict(t, base, title+edited+"\n"+mine, base+"\n"+theirs)
		if want := title + edited + "\n" + mine + "\n" + theirs; got != want {
			t.Fatalf("merged log:\n%s\nwant:\n%s", got, want)
		}
	})
	t.Run("theirs", func(t *testing.T) {
		got := resolveLogConflict(t, base, base+"\n"+mine, title+edited+"\n"+theirs)
		if want := title + mine + "\n" + edited + "\n" + theirs; got != want {
			t.Fatalf("merged log:\n%s\nwant:\n%s", got, want)
		}
	})
}

// resolveLogConflict commits base, then ours on main and theirs on a branch,
// merges the branch so the daily log conflicts for real, and returns the log
// Resolve writes.
func resolveLogConflict(t *testing.T, base, ours, theirs string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ws := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil && args[0] != "merge" {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	rel := "memory/logs/2026-10-11.md"
	logPath := filepath.Join(ws, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(logPath, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	write(base)
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	git("checkout", "-q", "-b", "other")
	write(theirs)
	git("commit", "-q", "-am", "other")
	git("checkout", "-q", "main")
	write(ours)
	git("commit", "-q", "-am", "main")
	git("merge", "-q", "other")
	if u, _ := exec.Command("git", "-C", ws, "ls-files", "-u").Output(); len(u) == 0 {
		t.Fatal("setup: the merge did not conflict")
	}
	if err := Resolve(ws, []string{rel}); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// TestResolveMergesProviderPause pins that a real git conflict on the provider
// pause record (a local daemon and an Actions run each paused a provider) is
// merged from both conflict stages instead of aborting the push: both
// providers survive and no conflict markers are left behind.
func TestResolveMergesProviderPause(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ws := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil && args[0] != "merge" {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	now := time.Now().UTC()
	git("init", "-q", "-b", "main")
	if err := providerpause.Set(ws, "base", providerpause.RateLimited, now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	git("checkout", "-q", "-b", "other")
	if err := providerpause.Set(ws, "openai-codex", providerpause.QuotaExceeded, now.Add(2*time.Hour), now); err != nil {
		t.Fatal(err)
	}
	git("commit", "-q", "-am", "other")
	git("checkout", "-q", "main")
	if err := providerpause.Set(ws, "xai-oauth", providerpause.RateLimited, now.Add(30*time.Minute), now); err != nil {
		t.Fatal(err)
	}
	git("commit", "-q", "-am", "main")
	git("merge", "-q", "other") // conflicts on memory/provider-pause.json
	if u, _ := exec.Command("git", "-C", ws, "ls-files", "-u").Output(); len(u) == 0 {
		t.Fatal("setup: the merge did not conflict")
	}

	if err := Resolve(ws, []string{providerpause.File}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(providerpause.File)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "<<<<<<<") {
		t.Fatalf("conflict markers survived:\n%s", raw)
	}
	got := providerpause.Active(ws, now)
	for _, p := range []string{"base", "xai-oauth", "openai-codex"} {
		if _, ok := got[p]; !ok {
			t.Fatalf("provider %s lost in the merge: %v\n%s", p, got, raw)
		}
	}
	if e := got["openai-codex"]; e.Reason != providerpause.QuotaExceeded {
		t.Fatalf("openai-codex entry not kept whole: %+v", e)
	}
}

// TestResolveMergesProviderAlerts pins that a git conflict on the provider
// alert record is merged as the union of both sides, so neither side's "already
// alerted" mark is lost and the operator is not alerted twice.
func TestResolveMergesProviderAlerts(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ws := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil && args[0] != "merge" {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	now := time.Now().UTC()
	git("init", "-q", "-b", "main")
	if err := providerpause.MarkAlerted(ws, "base", "auth_invalid", now); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	git("checkout", "-q", "-b", "other")
	providerpause.MarkAlerted(ws, "openrouter", "credits_exhausted", now)
	git("commit", "-q", "-am", "other")
	git("checkout", "-q", "main")
	providerpause.MarkAlerted(ws, "anthropic", "subscription_exhausted", now)
	git("commit", "-q", "-am", "main")
	git("merge", "-q", "other")
	if u, _ := exec.Command("git", "-C", ws, "ls-files", "-u").Output(); len(u) == 0 {
		t.Fatal("setup: the merge did not conflict")
	}
	if err := Resolve(ws, []string{providerpause.AlertFile}); err != nil {
		t.Fatal(err)
	}
	for _, k := range [][2]string{{"base", "auth_invalid"}, {"openrouter", "credits_exhausted"}, {"anthropic", "subscription_exhausted"}} {
		if !providerpause.Alerted(ws, k[0], k[1]) {
			t.Fatalf("%v lost in the merge", k)
		}
	}
}

// TestResolveMergesGrantUsage pins that a real git conflict on the grant daily
// counters (a local daemon and an Actions run each used a grant from the same
// base) is merged from the conflict stages instead of aborting the push. It
// drives the rebase that PushResolving runs, where stage 2 is the upstream and
// stage 3 the local commit being replayed: both sides' increments are kept, so
// max_daily_actions still sees every action, and no conflict markers remain.
func TestResolveMergesGrantUsage(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	const usageRel = "memory/grant-usage.json"
	ws := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil && args[0] != "rebase" {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	incr := func(grant string, n int, now time.Time) {
		t.Helper()
		for i := 0; i < n; i++ {
			if err := config.IncrDaily(ws, grant, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	git("init", "-q", "-b", "main")
	incr("notify", 1, now)
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	git("checkout", "-q", "-b", "local")
	incr("notify", 1, now) // the local run: notify 1 -> 2
	git("commit", "-q", "-am", "local")
	git("checkout", "-q", "main")
	incr("notify", 2, now) // the upstream run: notify 1 -> 3, github 0 -> 1
	incr("github", 1, now)
	git("commit", "-q", "-am", "upstream")
	git("checkout", "-q", "local")
	git("rebase", "main") // conflicts on memory/grant-usage.json
	if u, _ := exec.Command("git", "-C", ws, "ls-files", "-u").Output(); len(u) == 0 {
		t.Fatal("setup: the rebase did not conflict")
	}

	if err := Resolve(ws, []string{usageRel}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(usageRel)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "<<<<<<<") {
		t.Fatalf("conflict markers survived:\n%s", raw)
	}
	// base 1 + upstream's 2 + local's 1.
	if got := config.DailyUsed(ws, "notify", now); got != 4 {
		t.Fatalf("notify used = %d after merge, want 4\n%s", got, raw)
	}
	if got := config.DailyUsed(ws, "github", now); got != 1 {
		t.Fatalf("github used = %d after merge, want 1\n%s", got, raw)
	}
}
