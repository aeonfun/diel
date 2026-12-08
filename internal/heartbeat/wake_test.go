package heartbeat

import (
	"testing"
	"time"
)

// TestScheduleFloorClamp: a wake requested sooner than the floor is pushed out to
// now+floor (the anti-spin guard); a wake requested later is kept as-is.
func TestScheduleFloorClamp(t *testing.T) {
	ws := t.TempDir()
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)

	// Requested almost immediately: floored to now + 1m.
	at, err := Schedule(ws, now.Add(10*time.Second), now, time.Minute, "idle")
	if err != nil {
		t.Fatal(err)
	}
	if !at.Equal(now.Add(time.Minute)) {
		t.Fatalf("floored wake = %s, want %s", at, now.Add(time.Minute))
	}

	// Requested far out: kept.
	far := now.Add(2 * time.Hour)
	at, err = Schedule(ws, far, now, time.Minute, "")
	if err != nil {
		t.Fatal(err)
	}
	if !at.Equal(far.UTC()) {
		t.Fatalf("distant wake = %s, want %s", at, far)
	}
}

// TestScheduleDefaultFloor: a zero floor falls back to WakeFloor.
func TestScheduleDefaultFloor(t *testing.T) {
	ws := t.TempDir()
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	at, err := Schedule(ws, now, now, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if !at.Equal(now.Add(WakeFloor)) {
		t.Fatalf("default-floored wake = %s, want %s", at, now.Add(WakeFloor))
	}
}

// TestDue: with no wake scheduled a loop may run; after scheduling it is due only
// once the time arrives.
func TestDue(t *testing.T) {
	ws := t.TempDir()
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)

	if due, err := Due(ws, now); err != nil || !due {
		t.Fatalf("no schedule should be due: %v err=%v", due, err)
	}

	if _, err := Schedule(ws, now.Add(30*time.Minute), now, time.Minute, ""); err != nil {
		t.Fatal(err)
	}
	if due, _ := Due(ws, now.Add(10*time.Minute)); due {
		t.Fatal("must not be due before the scheduled wake")
	}
	if due, _ := Due(ws, now.Add(30*time.Minute)); !due {
		t.Fatal("must be due at the scheduled wake")
	}

	nw, ok, err := Next(ws)
	if err != nil || !ok {
		t.Fatalf("next should round-trip: ok=%v err=%v", ok, err)
	}
	if !nw.At.Equal(now.Add(30 * time.Minute)) {
		t.Fatalf("persisted wake = %s", nw.At)
	}
}

// TestWakeNowMakesTheNextTickDue: clearing a far-off wake makes the loop due at
// once, and clearing when nothing is scheduled is fine.
func TestWakeNowMakesTheNextTickDue(t *testing.T) {
	ws := t.TempDir()
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	if err := WakeNow(ws); err != nil {
		t.Fatalf("clearing with nothing scheduled: %v", err)
	}
	if _, err := Schedule(ws, now.Add(6*time.Hour), now, WakeFloor, "later"); err != nil {
		t.Fatal(err)
	}
	if due, _ := Due(ws, now); due {
		t.Fatal("a wake six hours out must not be due")
	}
	if err := WakeNow(ws); err != nil {
		t.Fatal(err)
	}
	if due, err := Due(ws, now); err != nil || !due {
		t.Fatalf("after WakeNow the tick must be due, got %v, %v", due, err)
	}
}
