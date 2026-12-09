package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// `aeon skills` used to leave out a skill that does not load, and a skill
// the circuit breaker paused read as ON in skills and simply never showed in
// due. A corrupt run record dropped its run from status without a word.
func TestSkillsDueStatusShowBrokenPausedAndCorrupt(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.Init(dir, true); err != nil {
		t.Fatal(err)
	}
	chdir(t, dir)
	if err := os.MkdirAll(filepath.Join(dir, "skills", "bad1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "skills", "bad1", "skill.toml"), []byte("tools = \"read\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := ledger.New(dir)
	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		at := now.Add(time.Duration(i-3) * time.Minute)
		r := &ledger.Record{ID: "run_" + string(rune('a'+i)), Skill: "heartbeat", TriggerKind: "schedule", Status: ledger.StatusCompleted, SkillSuccess: ledger.Bool(false), CreatedAt: at, CompletedAt: &at}
		if err := store.Save(r); err != nil {
			t.Fatal(err)
		}
		if err := store.TouchCron(r.Skill, r); err != nil {
			t.Fatal(err)
		}
	}
	const corrupt = "run_20261209T000000Z_heartbeat_abcdef"
	if err := os.WriteFile(store.Path(corrupt), []byte(`{"run_id": "run_2026`), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out := captureStdout(t, func() int { return cmdSkills(nil) })
	if code != 0 {
		t.Fatalf("skills: exit %d", code)
	}
	if !strings.Contains(out, "bad1") || !strings.Contains(out, "broken") || !strings.Contains(out, "load error:") {
		t.Fatalf("skills does not list the broken skill:\n%s", out)
	}
	if !strings.Contains(out, "heartbeat: paused by the circuit breaker until") {
		t.Fatalf("skills does not show the open circuit:\n%s", out)
	}

	code, out = captureStdout(t, func() int { return cmdDue(nil) })
	if code != 0 || !strings.Contains(out, "heartbeat: paused by the circuit breaker until") {
		t.Fatalf("due: exit %d, %q", code, out)
	}

	code, out = captureStdout(t, func() int { return cmdStatus(nil) })
	if code != 0 || !strings.Contains(out, "memory/events/"+corrupt+".json") || !strings.Contains(out, "could not be read") {
		t.Fatalf("status does not name the corrupt record: exit %d\n%s", code, out)
	}
	code, out = captureStdout(t, func() int { return cmdStatus([]string{"run_c"}) })
	if code != 0 || !strings.Contains(out, `"display_status": "failed"`) || !strings.Contains(out, `"status": "completed"`) {
		t.Fatalf("status <id> of a failed run: exit %d\n%s", code, out)
	}
	code, stderr := captureStderr(t, func() int { return cmdStatus([]string{corrupt}) })
	if code != 1 || !strings.Contains(stderr, corrupt+".json") {
		t.Fatalf("status <id> on a corrupt record: exit %d, %q", code, stderr)
	}
}
