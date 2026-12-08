package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// TestEngineLogEntryHasTheRealOutcome: the engine's daily log entry is written
// once the outcome is known, with the real status and the engine marker. It
// used to say "status: running-complete" for every run, failed ones too.
func TestEngineLogEntryHasTheRealOutcome(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 8, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		fake *fakeOMP
		want string
	}{
		{"completed", &fakeOMP{text: "HEARTBEAT_OK"}, "completed"},
		{"failed", &fakeOMP{err: errors.New("provider exploded")}, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeInstance(t, root)
			cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
			if err != nil {
				t.Fatal(err)
			}
			rec, _ := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true},
				Deps{OMP: tc.fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now }})
			if rec == nil {
				t.Fatal("no record")
			}
			b, err := os.ReadFile(filepath.Join(root, "memory", "logs", "2026-10-08.md"))
			if err != nil {
				t.Fatal(err)
			}
			log := string(b)
			if want := ledger.EngineLogEntry("heartbeat", rec.ID, tc.want); !strings.Contains(log, want) {
				t.Fatalf("log %q, want the entry %q", log, want)
			}
			if strings.Contains(log, "running-complete") {
				t.Fatalf("log still has the placeholder status: %q", log)
			}
		})
	}
}

func TestEngineLogStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err          string
		ok, declared bool
		want         string
	}{
		{"", true, false, "completed"},
		{"boom", false, false, "failed"},
		{"skill skip: wrote only its declared skip state (x): y", false, true, "skipped"},
		{"provider limited: 429", false, false, "skipped"},
	} {
		if got := engineLogStatus(&ledger.Record{Error: tc.err}, tc.ok, tc.declared); got != tc.want {
			t.Fatalf("%q ok=%v declared=%v: got %q, want %q", tc.err, tc.ok, tc.declared, got, tc.want)
		}
	}
}

func TestReconcileRunLogStatusChangesOnlyTheCurrentRun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	logPath := filepath.Join(root, "log.md")
	body := "### vuln-scanner\n- run_id: run_target\n- status: complete (clean audit)\n- evidence: kept\n\n" +
		"### other\n- run_id: run_other\n- status: completed\n"
	if err := os.WriteFile(logPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	reconcileRunLogStatus(logPath, "run_target", "failed")
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	if !strings.Contains(got, "run_id: run_target\n- status: failed\n- evidence: kept") {
		t.Fatalf("current run was not reconciled: %q", got)
	}
	if !strings.Contains(got, "run_id: run_other\n- status: completed") {
		t.Fatalf("unrelated run changed: %q", got)
	}
}
