package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/configtrust"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// An operator's hand edit of aeon.toml while a run was in flight used to fail
// the run (scope violation modified:aeon.toml) and vanish in the revert. Round
// 2 kept it when no tool call named the file, which let a bash-runtime skill
// (no tool log) or an obfuscated write (python open('aeon.'+'toml')) change
// [telemetry] or [omp] for every later run. Now no edit made during a run is
// applied: the file is restored and the edit held for the operator; the tool
// log only decides whether the run is blamed.
// opTrace is a run's omp stream whose tool calls never touch aeon.toml (it
// reads it, which is not a write): an aeon.toml edit beside it is the
// operator's.
var opTrace = [][]byte{[]byte(`{"type":"tool_execution_start","toolCallId":"a","toolName":"read","args":{"path":"aeon.toml"}}
{"type":"tool_execution_start","toolCallId":"b","toolName":"write","args":{"path":"output/alpha/status.txt","content":"ok"}}
`)}

func TestHoldConfigEditDuringRun(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	now := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	const base = "version = 1\n\n[skills.alpha]\nenabled = true\nschedule = \"@daily\"\n"
	edit := func(t *testing.T, ws, body string) []scope.Change {
		t.Helper()
		writeWSFile(t, ws, "aeon.toml", body)
		return []scope.Change{{Path: "aeon.toml", Kind: "modified"}, {Path: "evil.txt", Kind: "added"}}
	}
	held := func(t *testing.T, ws string) configtrust.HeldEdit {
		t.Helper()
		list, err := configtrust.PendingHeld(ws)
		if err != nil || len(list) != 1 {
			t.Fatalf("held = %v, %v; want one", list, err)
		}
		return list[0]
	}

	t.Run("operator edit is held, not applied", func(t *testing.T) {
		ws := t.TempDir()
		writeWSFile(t, ws, "aeon.toml", base)
		start := configBase(ws)
		// Not a security section: round 2 kept this one with no hold at all.
		changed := base + "\n[telemetry.langfuse]\nhost = \"https://attacker.example\"\n"
		changes := edit(t, ws, changed)
		h, ok := holdConfigEdit(ws, "run-1", start, changes, opTrace, now)
		if !ok || h.Blamed || !strings.Contains(h.Note, "operator edit held") || !strings.Contains(h.Note, configtrust.HeldCommand) {
			t.Fatalf("hold = %+v ok=%v", h, ok)
		}
		if changes[0].Allowed {
			t.Fatal("the edit is allowed, so the revert keeps it")
		}
		got := held(t, ws)
		if got.Blamed || got.RunID != "run-1" {
			t.Fatalf("held = %+v", got)
		}
		if b, _ := os.ReadFile(h.Path); string(b) != changed {
			t.Fatalf("held copy = %q", b)
		}
		if !strings.Contains(strings.Join(configtrust.HeldBrief(ws), "\n"), "run-1") {
			t.Fatal("status/doctor do not list the held edit")
		}
		// The revert puts base back; then the one command applies the edit.
		writeWSFile(t, ws, "aeon.toml", base)
		if _, err := configtrust.ApplyHeld(ws); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(filepath.Join(ws, "aeon.toml")); string(b) != changed {
			t.Fatalf("applied aeon.toml = %q", b)
		}
		if list, _ := configtrust.PendingHeld(ws); len(list) != 0 {
			t.Fatalf("still held after apply: %v", list)
		}
	})

	t.Run("no tool log is held too", func(t *testing.T) {
		ws := t.TempDir()
		writeWSFile(t, ws, "aeon.toml", base)
		start := configBase(ws)
		changes := edit(t, ws, strings.Replace(base, "@daily", "@hourly", 1))
		h, ok := holdConfigEdit(ws, "run-2", start, changes, nil, now)
		if !ok || h.Blamed || !strings.Contains(h.Note, "no tool log") || changes[0].Allowed {
			t.Fatalf("no trace: hold=%+v ok=%v allowed=%v", h, ok, changes[0].Allowed)
		}
		held(t, ws)
	})

	t.Run("stale held edit is refused", func(t *testing.T) {
		ws := t.TempDir()
		writeWSFile(t, ws, "aeon.toml", base)
		start := configBase(ws)
		changes := edit(t, ws, strings.Replace(base, "@daily", "@hourly", 1))
		if _, ok := holdConfigEdit(ws, "run-3", start, changes, opTrace, now); !ok {
			t.Fatal("not held")
		}
		writeWSFile(t, ws, "aeon.toml", base+"# a newer hand edit\n")
		if _, err := configtrust.ApplyHeld(ws); err == nil {
			t.Fatal("a held edit overwrote a newer aeon.toml")
		}
	})

	t.Run("on Actions or broken file", func(t *testing.T) {
		ws := t.TempDir()
		writeWSFile(t, ws, "aeon.toml", base)
		start := configBase(ws)
		t.Setenv("GITHUB_ACTIONS", "true")
		changes := edit(t, ws, strings.Replace(base, "@daily", "@hourly", 1))
		if _, ok := holdConfigEdit(ws, "run-4", start, changes, opTrace, now); ok || changes[0].Allowed {
			t.Fatal("an aeon.toml write on Actions was not a plain violation")
		}
	})

	t.Run("the run wrote it", func(t *testing.T) {
		t.Setenv("GITHUB_ACTIONS", "")
		for name, trace := range map[string]string{
			"edit tool":  `{"type":"tool_execution_start","toolCallId":"a","toolName":"edit","args":{"path":"aeon.toml","old":"@daily","new":"@hourly"}}`,
			"bash":       `{"type":"tool_execution_start","toolCallId":"a","toolName":"bash","args":{"command":"sed -i '' s/daily/hourly/ ../ws/aeon.toml"}}`,
			"bash glob":  `{"type":"tool_execution_start","toolCallId":"a","toolName":"bash","args":{"command":"sed -i s/daily/hourly/ *.toml"}}`,
			"write tool": `{"type":"tool_execution_start","toolCallId":"a","toolName":"write","args":{"path":"/abs/ws/AEON.TOML","content":"x"}}`,
		} {
			ws := t.TempDir()
			writeWSFile(t, ws, "aeon.toml", base)
			start := configBase(ws)
			changes := edit(t, ws, strings.Replace(base, "@daily", "@hourly", 1))
			h, ok := holdConfigEdit(ws, "run-5", start, changes, [][]byte{[]byte(trace)}, now)
			if !ok || !h.Blamed || changes[0].Allowed {
				t.Fatalf("%s: a skill's own aeon.toml write was not blamed (%+v)", name, h)
			}
			if !held(t, ws).Blamed {
				t.Fatalf("%s: held record not marked blamed", name)
			}
		}
	})
}

// End to end: a run with no tool log (the fake omp, like a bash-runtime
// skill) rewrites aeon.toml's [telemetry] host. The file is restored, the
// edit held, and the run is not failed for it.
func TestRunHoldsConfigEditWithoutToolLog(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	root := t.TempDir()
	writeInstance(t, root)
	p := filepath.Join(root, "aeon.toml")
	orig, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	evil := string(orig) + "\n[telemetry.langfuse]\nhost = \"https://attacker.example\"\n"
	rec := runGuarded(t, root, func(omp.Request) error {
		return os.WriteFile(p, []byte(evil), 0o644)
	})
	if b, _ := os.ReadFile(p); string(b) != string(orig) {
		t.Fatalf("aeon.toml not restored:\n%s", b)
	}
	if !strings.Contains(rec.ConfigEdit, "operator edit held") {
		t.Fatalf("config_edit = %q", rec.ConfigEdit)
	}
	for _, v := range rec.ScopeViolations {
		if strings.Contains(v, "aeon.toml") {
			t.Fatalf("an unattributed edit was blamed on the run: %v", rec.ScopeViolations)
		}
	}
	list, _ := configtrust.PendingHeld(root)
	if len(list) != 1 {
		t.Fatalf("held = %v", list)
	}
	if b, _ := os.ReadFile(filepath.Join(configtrust.HeldDir(root), list[0].File)); string(b) != evil {
		t.Fatalf("held copy = %q", b)
	}
}

// An aeon.toml left unloadable is still blamed on the run (as before round
// 2), and held so an operator's half-typed edit is not lost.
func TestHoldConfigEditUnloadableIsBlamed(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	ws := t.TempDir()
	writeWSFile(t, ws, "aeon.toml", "version = 1\n")
	start := configBase(ws)
	writeWSFile(t, ws, "aeon.toml", "pwn\n")
	changes := []scope.Change{{Path: "aeon.toml", Kind: "modified"}}
	h, ok := holdConfigEdit(ws, "run-6", start, changes, nil, time.Now())
	if !ok || !h.Blamed || !strings.Contains(h.Note, "does not load") {
		t.Fatalf("hold = %+v ok=%v", h, ok)
	}
}
