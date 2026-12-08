//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestProviderFailureRemedies drives each main provider failure through the
// compiled binary against the fake omp's .fail mode: the run record names the
// class and what to do, a pausing class leaves the provider paused, and doctor
// and `aeon provider` repeat the remedy until the pause is lifted.
func TestProviderFailureRemedies(t *testing.T) {
	root := repoRoot(t)
	tmp := t.TempDir()
	bin := buildBinary(t, root, tmp)
	fakebin := writeFakeOMP(t, tmp)

	for _, c := range []struct {
		class  string
		pauses bool
		remedy string
	}{
		{"auth_missing", true, "no anthropic"},
		{"auth_invalid", true, "rejected"},
		{"subscription_exhausted", true, "subscription is used up until"},
		{"credits_exhausted", true, "out of credit"},
		{"model_not_found", false, "repin [models]"},
	} {
		t.Run(c.class, func(t *testing.T) {
			ws := filepath.Join(t.TempDir(), "ws")
			cli(t, bin, fakebin, tmp, "init", ws, "--no-interactive")
			if err := os.WriteFile(filepath.Join(ws, ".fail"), []byte(c.class), 0o644); err != nil {
				t.Fatal(err)
			}
			out, _ := cliRaw(t, bin, fakebin, ws, "run", "heartbeat", "--no-git")
			var rec struct {
				Provider   string `json:"provider"`
				Error      string `json:"error"`
				Remedy     string `json:"remedy"`
				AttemptLog []struct {
					Reason string `json:"reason"`
				} `json:"attempt_log"`
			}
			// The record is the first JSON value; the run's stderr follows it.
			if err := json.NewDecoder(strings.NewReader(out[strings.Index(out, "{"):])).Decode(&rec); err != nil {
				t.Fatalf("run output is not a record: %v\n%s", err, out)
			}
			if len(rec.AttemptLog) == 0 || rec.AttemptLog[0].Reason != c.class {
				t.Fatalf("attempts = %+v, want the first classified %s\n%s", rec.AttemptLog, c.class, out)
			}
			if !strings.Contains(rec.Remedy, c.remedy) {
				t.Fatalf("remedy = %q, want %q", rec.Remedy, c.remedy)
			}
			raw, err := os.ReadFile(filepath.Join(ws, "memory", "provider-pause.json"))
			paused := err == nil && strings.Contains(string(raw), c.class)
			if paused != c.pauses {
				t.Fatalf("paused = %v, want %v (provider %s)\n%s", paused, c.pauses, rec.Provider, raw)
			}
			if !c.pauses {
				return
			}
			// A credential failure is the provider's too, but no wait fixes it.
			want := "provider limited: "
			if strings.HasPrefix(c.class, "auth_") {
				want = "provider auth: "
			}
			if !strings.HasPrefix(rec.Error, want) {
				t.Errorf("error = %q, want a %q policy skip", rec.Error, want)
			}
			if out := cli(t, bin, fakebin, ws, "provider"); !strings.Contains(out, c.class) || !strings.Contains(out, "what to do:") {
				t.Errorf("provider status:\n%s", out)
			}
			if out, _ := cliRaw(t, bin, fakebin, ws, "doctor"); !strings.Contains(out, "is paused ("+c.class+")") {
				t.Errorf("doctor does not name the pause:\n%s", out)
			}
			cli(t, bin, fakebin, ws, "provider", "unpause", rec.Provider, "--no-git")
			if out := cli(t, bin, fakebin, ws, "provider"); !strings.Contains(out, "no provider is paused") {
				t.Errorf("after unpause:\n%s", out)
			}
		})
	}
}
