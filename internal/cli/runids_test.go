package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// TestStatusPrintsIDsTheOtherCommandsTake (issue #471): status cut ids to 28
// columns, so `run_..._heartbe` came back from trace, logs and status as not
// found. Status now prints the whole id, the second SKILL column is OK, and
// the commands take the printed id or a unique prefix of it, with one
// message for a run that does not exist.
func TestStatusPrintsIDsTheOtherCommandsTake(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n[omp]\nbinary = \"omp\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	chdir(t, ws)
	store := ledger.New(ws)
	now := time.Now().UTC()
	stamp := now.Format("20060102T150405Z")
	long := "run_" + stamp + "_followup-patrol_6d3e6e"
	short := "run_" + stamp + "_digest_abc123"
	for _, r := range []*ledger.Record{
		{ID: long, Skill: "followup-patrol", Status: ledger.StatusCompleted, CreatedAt: now},
		{ID: short, Skill: "digest", Status: ledger.StatusCompleted, CreatedAt: now.Add(-time.Minute)},
	} {
		if err := store.Save(r); err != nil {
			t.Fatal(err)
		}
	}

	code, out := captureStdout(t, func() int { return cmdStatus(nil) })
	if code != 0 || !strings.Contains(out, long+" ") || !strings.Contains(out, short+" ") {
		t.Fatalf("status must print whole ids (exit %d):\n%s", code, out)
	}
	header, _, _ := strings.Cut(out[strings.Index(out, "RUN "):], "\n")
	if got := strings.Join(strings.Fields(header), " "); got != "RUN SKILL STATUS OK SCOPE PUBLISH NOTIFY" {
		t.Fatalf("header = %q, want RUN SKILL STATUS OK SCOPE PUBLISH NOTIFY", got)
	}
	columnsAligned(t, out, "SKILL")
	columnsAligned(t, out, "OK")

	// The printed id, and a unique prefix like the old cut form, both resolve.
	cut := long[:28]
	for _, id := range []string{long, cut} {
		if code, out := captureStdout(t, func() int { return cmdStatus([]string{id}) }); code != 0 || !strings.Contains(out, long) {
			t.Errorf("status %s: exit %d\n%s", id, code, out)
		}
		if code, out := captureStdout(t, func() int { return cmdTrace([]string{id}) }); code != 0 || !strings.Contains(out, long) {
			t.Errorf("trace %s: exit %d\n%s", id, code, out)
		}
		if code, out := captureStdout(t, func() int { return cmdLogs([]string{id}) }); code != 0 || !strings.Contains(out, long) {
			t.Errorf("logs %s: exit %d\n%s", id, code, out)
		}
	}

	// A missing id reads the same from every command, with no raw open error.
	for name, fn := range map[string]func([]string) int{"status": cmdStatus, "trace": cmdTrace, "logs": cmdLogs} {
		code, stderr := captureStderr(t, func() int { return fn([]string{"run_nosuch"}) })
		if code != 1 || !strings.Contains(stderr, `no run "run_nosuch" (list runs: aeon status)`) || strings.Contains(stderr, "no such file") {
			t.Errorf("%s run_nosuch: exit %d, stderr %q", name, code, stderr)
		}
	}
	// A prefix two runs share is refused rather than guessed.
	if code, stderr := captureStderr(t, func() int { return cmdStatus([]string{"run_" + stamp}) }); code != 1 || !strings.Contains(stderr, "matches 2 runs") {
		t.Errorf("ambiguous prefix: exit %d, stderr %q", code, stderr)
	}
}
