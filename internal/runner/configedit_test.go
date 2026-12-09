package runner

import (
	"os"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/configtrust"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// An operator's hand edit of aeon.toml while a run was in flight used to fail
// the run (scope violation modified:aeon.toml) and vanish in the revert. It is
// kept and not counted; one that changes a security setting is kept behind
// the same hold a pulled change gets, so no later run picks it up unreviewed.
// opTrace is a run's omp stream whose tool calls never touch aeon.toml (it
// reads it, which is not a write): an aeon.toml edit beside it is the
// operator's.
var opTrace = [][]byte{[]byte(`{"type":"tool_execution_start","toolCallId":"a","toolName":"read","args":{"path":"aeon.toml"}}
{"type":"tool_execution_start","toolCallId":"b","toolName":"write","args":{"path":"output/alpha/status.txt","content":"ok"}}
`)}

func TestKeepConfigEditDuringRun(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	const base = "version = 1\n\n[skills.alpha]\nenabled = true\nschedule = \"@daily\"\n"
	edit := func(t *testing.T, ws, body string) []scope.Change {
		t.Helper()
		writeWSFile(t, ws, "aeon.toml", body)
		return []scope.Change{{Path: "aeon.toml", Kind: "modified"}, {Path: "evil.txt", Kind: "added"}}
	}

	t.Run("schedule only", func(t *testing.T) {
		ws := t.TempDir()
		writeWSFile(t, ws, "aeon.toml", base)
		before := configFingerprint(ws)
		changes := edit(t, ws, strings.Replace(base, "@daily", "@hourly", 1))
		if note := keepConfigEdit(ws, changes, before, opTrace); !strings.Contains(note, "kept") {
			t.Fatalf("note = %q", note)
		}
		if v := scope.Violations(changes); len(v) != 1 || v[0] != "added:evil.txt" {
			t.Fatalf("violations = %v, want only the other write", v)
		}
		if _, err := os.Stat(configtrust.HoldPath(ws)); !os.IsNotExist(err) {
			t.Fatal("a schedule edit was held")
		}
	})

	t.Run("security setting", func(t *testing.T) {
		ws := t.TempDir()
		writeWSFile(t, ws, "aeon.toml", base)
		before := configFingerprint(ws)
		changes := edit(t, ws, base+"sandbox = \"off\"\n")
		if note := keepConfigEdit(ws, changes, before, opTrace); !strings.Contains(note, "trust-config") {
			t.Fatalf("note = %q, want the trust-config hint", note)
		}
		if !changes[0].Allowed {
			t.Fatal("the edit is not kept")
		}
		if err := configtrust.Check(ws); err == nil {
			t.Fatal("a security edit during the run is not held")
		}
	})

	t.Run("broken or on Actions", func(t *testing.T) {
		ws := t.TempDir()
		writeWSFile(t, ws, "aeon.toml", base)
		before := configFingerprint(ws)
		changes := edit(t, ws, "version = [\n")
		if keepConfigEdit(ws, changes, before, opTrace); changes[0].Allowed {
			t.Fatal("an aeon.toml that no longer parses was kept")
		}
		t.Setenv("GITHUB_ACTIONS", "true")
		changes = edit(t, ws, strings.Replace(base, "@daily", "@hourly", 1))
		if keepConfigEdit(ws, changes, before, opTrace); changes[0].Allowed {
			t.Fatal("an aeon.toml write on Actions was kept")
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
			before := configFingerprint(ws)
			changes := edit(t, ws, strings.Replace(base, "@daily", "@hourly", 1))
			if note := keepConfigEdit(ws, changes, before, [][]byte{[]byte(trace)}); note != "" || changes[0].Allowed {
				t.Fatalf("%s: a skill's own aeon.toml write was kept (%q)", name, note)
			}
		}
	})

	t.Run("no tool log", func(t *testing.T) {
		t.Setenv("GITHUB_ACTIONS", "")
		ws := t.TempDir()
		writeWSFile(t, ws, "aeon.toml", base)
		before := configFingerprint(ws)
		changes := edit(t, ws, strings.Replace(base, "@daily", "@hourly", 1))
		note := keepConfigEdit(ws, changes, before, nil)
		if !changes[0].Allowed || !strings.Contains(note, "no tool log") {
			t.Fatalf("no trace: kept=%v note=%q", changes[0].Allowed, note)
		}
	})
}
