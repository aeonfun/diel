package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

func TestStripOwnLogSections(t *testing.T) {
	t.Parallel()
	log := "# 2026-10-13\n\n### digest\n- found a thing\n" +
		ledger.EngineLogEntry("digest", "run_a", "completed") +
		"\n### memory-flush\n- moved two topics\n" +
		ledger.EngineLogEntry("memory-flush", "run_b", "completed") +
		"\n### memory-flush - notes\n- more of its own\n## Later\n- kept\n"
	got := stripOwnLogSections(log, "memory-flush")
	want := "# 2026-10-13\n### digest\n- found a thing\n## Later\n- kept"
	if got != want {
		t.Fatalf("stripped log:\n%q\nwant\n%q", got, want)
	}
	if stripOwnLogSections(ledger.EngineLogEntry("digest", "run_c", "completed"), "memory-flush") != "" {
		t.Fatal("a log holding only engine entries must strip to nothing")
	}
}

func TestInputFingerprintIgnoresEngineAndOwnEntries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	paths := []string{"memory/logs", "memory/MEMORY.md", "memory/missing"}
	write("memory/MEMORY.md", "index\n")
	write("memory/logs/2026-10-12.md", "### digest\n- a\n")
	fp := func() string {
		t.Helper()
		s, err := inputFingerprint(root, "memory-flush", "", paths)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	base := fp()
	write("memory/logs/2026-10-12.md", "### digest\n- a\n"+ledger.EngineLogEntry("memory-flush", "run_x", "completed")+"\n### memory-flush\n- own note\n")
	write("memory/logs/2026-10-13.md", ledger.EngineLogEntry("digest", "run_y", "completed"))
	if got := fp(); got != base {
		t.Fatal("engine entries, the skill's own section and an engine-only day must not change the fingerprint")
	}
	if s, _ := inputFingerprint(root, "memory-flush", "other", paths); s == base {
		t.Fatal("a different var must change the fingerprint")
	}
	write("memory/logs/2026-10-13.md", "### digest\n- new finding\n")
	if fp() == base {
		t.Fatal("a new entry by another skill must change the fingerprint")
	}
}

func TestIdleSkip(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := requireTool(t, root, `tools = ["read", "write"]`, `skip_if_unchanged = ["memory/logs", "memory/MEMORY.md"]`)
	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	eng := &fakeOMP{text: "HEARTBEAT_OK"}
	deps := Deps{OMP: eng, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now }}
	sched := Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}
	run := func(opts Options) *ledger.Record {
		t.Helper()
		now = now.Add(time.Minute)
		rec, err := Run(context.Background(), cfg, opts, deps)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}

	first := run(sched)
	if first.SkillSuccess == nil || !*first.SkillSuccess || first.InputFingerprint == "" {
		t.Fatalf("a successful run must record its input fingerprint: %+v", first)
	}
	second := run(sched)
	if !strings.HasPrefix(second.Error, "skill skip: no new input") || !strings.Contains(second.Error, first.ID) {
		t.Fatalf("a scheduled run with unchanged input must skip, got %q", second.Error)
	}
	if !ledger.IsPolicySkip(second.Error) || eng.calls != 1 {
		t.Fatalf("the idle skip must be a policy skip that never starts omp (calls=%d)", eng.calls)
	}
	cron, err := ledger.New(root).LoadCron()
	if err != nil {
		t.Fatal(err)
	}
	if e := cron["heartbeat"]; e.LastPolicySkip == nil || e.ConsecutiveFails != 0 {
		t.Fatalf("the idle skip must use up the slot without a failure: %+v", e)
	}

	if hand := run(Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}); hand.Error != "" || eng.calls != 2 {
		t.Fatalf("a run by hand must never idle-skip, got %q (calls=%d)", hand.Error, eng.calls)
	}

	logPath := filepath.Join(root, "memory", "logs", "2026-10-13.md")
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("\n### digest\n- something new\n")
	f.Close()
	if rec := run(sched); rec.Error != "" || eng.calls != 3 {
		t.Fatalf("a new log entry by another skill must let the run start, got %q (calls=%d)", rec.Error, eng.calls)
	}
	if rec := run(sched); !strings.HasPrefix(rec.Error, "skill skip:") {
		t.Fatalf("with nothing new since, the next scheduled run must skip again, got %q", rec.Error)
	}

	now = now.Add(IdleMaxAge + time.Hour)
	if rec := run(sched); rec.Error != "" || eng.calls != 4 {
		t.Fatalf("a run past IdleMaxAge must start even with unchanged input, got %q (calls=%d)", rec.Error, eng.calls)
	}
}

func TestIdleSkipNeedsAFingerprint(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	eng := &fakeOMP{text: "HEARTBEAT_OK"}
	deps := Deps{OMP: eng, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC) }}
	sched := Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}
	// A run before the skill declared skip_if_unchanged leaves no fingerprint.
	if rec, err := Run(context.Background(), cfg, sched, deps); err != nil || rec.InputFingerprint != "" {
		t.Fatalf("a skill without skip_if_unchanged must not record a fingerprint: %v %+v", err, rec)
	}
	cfg = requireTool(t, root, `tools = ["read", "write"]`, `skip_if_unchanged = ["memory/MEMORY.md"]`)
	if rec, err := Run(context.Background(), cfg, sched, deps); err != nil || rec.Error != "" || eng.calls != 2 {
		t.Fatalf("a last run with no fingerprint must not make the next one idle: %v %q (calls=%d)", err, rec.Error, eng.calls)
	}
}
