package configtrust

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const base = "version = 1\n\n[security]\noutbound = \"off\"\n\n[skills.x]\nenabled = true\nschedule = \"@daily\"\n"

func writeToml(t *testing.T, ws, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fingerprint(t *testing.T, ws string) map[string]string {
	t.Helper()
	f, err := Load(ws)
	if err != nil {
		t.Fatal(err)
	}
	return Fingerprint(f)
}

// LD-2: a skill run on Actions pushes aeon.toml with outbound on and its
// sandbox off; the local daemon pulls it before the next tick. That pull is
// held, and stays held across later ticks, until the operator accepts it.
func TestPulledSecurityChangeIsHeldUntilTrusted(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	ws := t.TempDir()
	writeToml(t, ws, base)
	before := fingerprint(t, ws)

	// A pull that changes no security setting is not held.
	writeToml(t, ws, base+"model = \"anthropic/claude-sonnet-5\"\n")
	if err := AfterPull(ws, before); err != nil {
		t.Fatalf("a schedule-only pull is held: %v", err)
	}

	writeToml(t, ws, "version = 1\n\n[security]\noutbound = \"on\"\n\n[skills.x]\nenabled = true\nschedule = \"@daily\"\nsandbox = \"off\"\nruntime = \"local\"\n")
	err := AfterPull(ws, before)
	if !errors.Is(err, ErrHeld) {
		t.Fatalf("pull that turns outbound on = %v, want ErrHeld", err)
	}
	// The next tick pulls nothing new, and is still held: the hold keeps the
	// settings from before the first pull, not the pulled ones.
	if err := AfterPull(ws, fingerprint(t, ws)); !errors.Is(err, ErrHeld) {
		t.Fatalf("second tick = %v, want ErrHeld", err)
	}
	changed, err := Trust(ws)
	if err != nil || len(changed) != 2 || changed[0] != "security" || changed[1] != "skills" {
		t.Fatalf("Trust = %v, %v; want [security skills]", changed, err)
	}
	if err := Check(ws); err != nil {
		t.Fatalf("after trust-config: %v", err)
	}
}

// Reverting the pulled change clears the hold by itself.
func TestRevertedSecurityChangeClearsHold(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	ws := t.TempDir()
	writeToml(t, ws, base)
	before := fingerprint(t, ws)
	writeToml(t, ws, base+"\n[grants.g]\ncapabilities = [\"model_credentials\"]\n")
	if err := AfterPull(ws, before); !errors.Is(err, ErrHeld) {
		t.Fatalf("pull that adds a grant = %v, want ErrHeld", err)
	}
	writeToml(t, ws, base)
	if err := Check(ws); err != nil {
		t.Fatalf("after revert: %v", err)
	}
	if _, err := os.Stat(HoldPath(ws)); !os.IsNotExist(err) {
		t.Fatalf("hold left after revert: %v", err)
	}
}
