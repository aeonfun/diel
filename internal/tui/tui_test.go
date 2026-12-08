package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/health"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/runner"
)

func TestScreenListsDueAndRuns(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "aeon.toml"), `version = 1
[omp]
binary = "omp"
[skills.heartbeat]
enabled = true
schedule = "0 8 * * *"
`)
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"), "name = \"heartbeat\"\nwrite_scope = \"own-memory\"\n")
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "SKILL.md"), "# hb\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Screen(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "Aeon Next") || !strings.Contains(got, "r <skill> run") {
		t.Fatalf("%s", got)
	}
	if _, err := os.Stat(health.Dir(root)); !os.IsNotExist(err) {
		t.Fatalf("drawing the screen wrote %s: %v", health.Dir(root), err)
	}
	// The explicit [h]ealth key is what rewrites the ranking.
	var out strings.Builder
	if err := Loop(cfg, strings.NewReader("h\nq\n"), &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(health.Dir(root)); err != nil {
		t.Fatalf("the h key did not refresh health: %v", err)
	}
}

func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestLoopRunRespectsRunLock: the non-TTY fallback's `r <skill>` must take the
// shared workspace run lock like `run`, `run-due` and the full TUI, so it
// cannot race the daemon or a scheduled tick.
func TestLoopRunRespectsRunLock(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "aeon.toml"), `version = 1
[omp]
binary = "omp"
[skills.heartbeat]
enabled = true
schedule = "0 8 * * *"
`)
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"), "name = \"heartbeat\"\nwrite_scope = \"own-memory\"\n")
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "SKILL.md"), "# hb\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	release, ok, err := runner.AcquireRunLock(cfg.WorkspaceDir, time.Now())
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	defer release()

	var out strings.Builder
	if err := Loop(cfg, strings.NewReader("r heartbeat\nq\n"), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "run lock held") {
		t.Fatalf("want run-lock refusal, got:\n%s", out.String())
	}
	list, _ := ledger.New(cfg.WorkspaceDir).List()
	if len(list) != 0 {
		t.Fatalf("no run may start while the lock is held, got %d", len(list))
	}
}
