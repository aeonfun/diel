package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// A paused circuit and a corrupt run record were invisible to doctor.
func TestDoctorNamesOpenCircuitAndCorruptRecord(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, true); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if got := circuitFindings(cfg, now); len(got) != 0 {
		t.Fatalf("fresh workspace: %v", got)
	}
	if got := badRecordFindings(dir); len(got) != 0 {
		t.Fatalf("fresh workspace: %v", got)
	}
	store := ledger.New(dir)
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
	if got := circuitFindings(cfg, now); len(got) != 1 || !strings.Contains(got[0].Msg, "heartbeat is paused by the circuit breaker") {
		t.Fatalf("circuit findings = %+v", got)
	}
	if err := os.WriteFile(store.Path("run_garbled"), []byte("\x00\x01garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := badRecordFindings(dir); len(got) != 1 || !strings.Contains(got[0].Msg, "memory/events/run_garbled.json") {
		t.Fatalf("bad record findings = %+v", got)
	}
}

// A read-only memory/ passed doctor and failed every run on a raw error.
func TestDoctorNamesUnwritableFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	ws := t.TempDir()
	if f := writableFindings(ws); len(f) != 0 {
		t.Fatalf("fresh dir: %+v", f)
	}
	mem := filepath.Join(ws, "memory")
	if err := os.MkdirAll(mem, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(mem, 0o755) })
	if f := writableFindings(ws); len(f) != 1 || f[0].Level != "error" || !strings.Contains(f[0].Msg, "cannot write memory (permission denied)") {
		t.Fatalf("read-only memory: %+v", f)
	}
}
