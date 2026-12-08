package runner

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

// A run omp cut off at its deadline is recorded as a timeout that names the
// limit and the setting that raises it, not as a bare "exit status 1".
func TestDeadlineStopIsRecordedAsTimeout(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{err: fmt.Errorf("omp exit 1 (partial result kept): Deadline exceeded")}
	rec, _ := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 9, 26, 16, 4, 49, 0, time.UTC) },
	})
	if rec == nil {
		t.Fatal("no record")
	}
	if !strings.Contains(rec.Error, "Deadline exceeded") || !strings.Contains(rec.Error, "hit its 5-minute limit; raise timeout_minutes") {
		t.Fatalf("error = %q", rec.Error)
	}
	if n := len(rec.AttemptLog); n == 0 || rec.AttemptLog[n-1].Reason != "timeout" {
		t.Fatalf("attempts = %+v", rec.AttemptLog)
	}
}

func runWithOMPError(t *testing.T, ompErr error, timeout time.Duration) string {
	t.Helper()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true, Timeout: timeout}, Deps{
		OMP:    &fakeOMP{err: ompErr},
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 9, 26, 16, 4, 49, 0, time.UTC) },
	})
	if rec == nil {
		t.Fatal("no record")
	}
	return rec.Error
}

// A provider-side "Request timed out" still classifies timeout, but more run
// time would not have helped, so it carries no raise-the-limit hint.
func TestProviderTimeoutGetsNoLimitHint(t *testing.T) {
	t.Parallel()
	got := runWithOMPError(t, fmt.Errorf("omp exit 1 (partial result kept): Request timed out."), 0)
	if !strings.Contains(got, "Request timed out") || strings.Contains(got, "limit") {
		t.Fatalf("error = %q", got)
	}
}

// A limit set by --timeout points at the flag, not at timeout_minutes.
func TestDeadlineFromTimeoutFlagNamesTheFlag(t *testing.T) {
	t.Parallel()
	got := runWithOMPError(t, fmt.Errorf("omp exit 1 (partial result kept): Deadline exceeded"), 90*time.Minute)
	if !strings.Contains(got, "--timeout limit; pass a longer --timeout") || strings.Contains(got, "timeout_minutes") {
		t.Fatalf("error = %q", got)
	}
}
