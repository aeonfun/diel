package heartbeat

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// WakeFloor is the minimum gap between now and a self-scheduled next wake. It is
// the anti-spin guard (Phase B): the loop schedules its own next wake, and
// without a floor a wake requested "now" would let it busy-loop, burning tokens
// and quota on back-to-back ticks. Every schedule is clamped to at least this far
// out.
const WakeFloor = 5 * time.Minute

// NextWake is the durable self-scheduled wake. At is when the loop should next
// run; Requested is what it asked for before the floor clamp, kept so an operator
// can see when the floor bit.
type NextWake struct {
	At        time.Time     `json:"at"`
	Requested time.Time     `json:"requested"`
	Floor     time.Duration `json:"floor_ns"`
	Reason    string        `json:"reason,omitempty"`
	SetAt     time.Time     `json:"set_at"`
}

func wakePath(workspace string) string {
	return filepath.Join(workspace, "memory", "next-wake.json")
}

// Schedule records the loop's next wake, clamped so it is never sooner than
// now+floor. A zero or negative floor falls back to WakeFloor. It returns the
// effective wake time actually stored (after clamping).
func Schedule(workspace string, requested, now time.Time, floor time.Duration, reason string) (time.Time, error) {
	if floor <= 0 {
		floor = WakeFloor
	}
	earliest := now.Add(floor)
	at := requested
	if at.Before(earliest) {
		at = earliest
	}
	nw := NextWake{
		At:        at.UTC(),
		Requested: requested.UTC(),
		Floor:     floor,
		Reason:    reason,
		SetAt:     now.UTC(),
	}
	if err := os.MkdirAll(filepath.Dir(wakePath(workspace)), 0o755); err != nil {
		return time.Time{}, err
	}
	raw, err := json.MarshalIndent(nw, "", "  ")
	if err != nil {
		return time.Time{}, err
	}
	if err := ledger.WriteFileAtomic(wakePath(workspace), append(raw, '\n'), 0o644); err != nil {
		return time.Time{}, err
	}
	return nw.At, nil
}

// WakeNow clears the scheduled wake, so the next tick is due at once (Due
// treats no scheduled wake as due). It is the operator's way to force a tick
// without waiting out the loop's own schedule; the tick then reschedules as
// usual, floor included. Clearing when nothing is scheduled is not an error.
func WakeNow(workspace string) error {
	err := os.Remove(wakePath(workspace))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// Next reads the scheduled wake. ok is false when none has been scheduled.
func Next(workspace string) (NextWake, bool, error) {
	raw, err := os.ReadFile(wakePath(workspace))
	if err != nil {
		if os.IsNotExist(err) {
			return NextWake{}, false, nil
		}
		return NextWake{}, false, err
	}
	var nw NextWake
	if err := json.Unmarshal(raw, &nw); err != nil {
		return NextWake{}, false, err
	}
	return nw, true, nil
}

// Due reports whether the scheduled wake has arrived. With no scheduled wake it
// returns true: a loop that has never scheduled itself is free to run its first
// tick.
func Due(workspace string, now time.Time) (bool, error) {
	nw, ok, err := Next(workspace)
	if err != nil {
		return false, err
	}
	if !ok {
		return true, nil
	}
	return !now.Before(nw.At), nil
}

// String renders a wake for the CLI.
func (n NextWake) String() string {
	s := fmt.Sprintf("next wake %s", n.At.Format(time.RFC3339))
	if n.At.After(n.Requested) {
		s += fmt.Sprintf(" (floored up from %s)", n.Requested.Format(time.RFC3339))
	}
	if n.Reason != "" {
		s += " - " + n.Reason
	}
	return s
}
