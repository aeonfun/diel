package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/heartbeat"
)

// TestWakeNowClearsTheWake: `aeon wake now` clears a far-off wake so the
// next heartbeat tick runs instead of waiting it out; any other argument is a
// usage error that leaves the wake alone.
func TestWakeNowClearsTheWake(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n[omp]\nbinary = \"omp\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	chdir(t, ws)
	now := time.Now().UTC()
	if _, err := heartbeat.Schedule(ws, now.Add(6*time.Hour), now, heartbeat.WakeFloor, "later"); err != nil {
		t.Fatal(err)
	}
	if code := cmdWake([]string{"soon"}); code != 2 {
		t.Fatalf("wake soon: exit %d, want 2", code)
	}
	if due, _ := heartbeat.Due(ws, now); due {
		t.Fatal("a usage error must leave the wake scheduled")
	}
	code, out := captureStdout(t, func() int { return cmdWake([]string{"now"}) })
	if code != 0 || !strings.Contains(out, "wake cleared") {
		t.Fatalf("wake now: exit %d, out %q", code, out)
	}
	if due, err := heartbeat.Due(ws, now); err != nil || !due {
		t.Fatalf("after wake now the tick must be due, got %v, %v", due, err)
	}
}

// With the heartbeat loop off, wake does not claim a tick will run.
func TestWakeSaysWhenTheLoopIsOff(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n[omp]\nbinary = \"omp\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	chdir(t, ws)
	now := time.Now().UTC()
	if _, err := heartbeat.Schedule(ws, now.Add(-time.Minute), now.Add(-time.Hour), heartbeat.WakeFloor, "past"); err != nil {
		t.Fatal(err)
	}
	code, out := captureStdout(t, func() int { return cmdWake(nil) })
	if code != 0 || !strings.Contains(out, "due now: no, heartbeat loop disabled") {
		t.Fatalf("wake: exit %d, out %q", code, out)
	}
	code, out = captureStdout(t, func() int { return cmdWake([]string{"now"}) })
	if code != 0 || !strings.Contains(out, "no tick runs") || strings.Contains(out, "the next heartbeat tick runs") {
		t.Fatalf("wake now: exit %d, out %q", code, out)
	}
	if code := cmdWake([]string{"now", "x"}); code != 2 {
		t.Fatalf("wake now x: exit %d, want 2", code)
	}
}

func TestWakeSetSchedulesAndKeepsReason(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n[omp]\nbinary = \"omp\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	chdir(t, ws)
	code, out := captureStdout(t, func() int { return cmdWake([]string{"set", "1m", "quick", "check"}) })
	if code != 0 || !strings.Contains(out, "wake set for") {
		t.Fatalf("wake set: exit %d, out %q", code, out)
	}
	nw, ok, err := heartbeat.Next(ws)
	if err != nil || !ok || nw.Reason != "quick check" || !nw.At.After(time.Now()) {
		t.Fatalf("scheduled wake = %+v, ok=%v, err=%v", nw, ok, err)
	}
	if code := cmdWake([]string{"set", "soon"}); code != 2 {
		t.Fatalf("bad wake target: exit %d, want 2", code)
	}
	base := time.Date(2026, time.October, 28, 15, 0, 0, 0, time.UTC)
	at, err := parseWakeTarget("14:30", base)
	if err != nil || at.Day() != 29 || at.Hour() != 14 || at.Minute() != 30 {
		t.Fatalf("past wall clock should roll to tomorrow: %v, %v", at, err)
	}
}
