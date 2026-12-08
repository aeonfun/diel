package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// TestSystemPromptIsIdenticalAcrossRuns pins the prompt-cache contract (see
// envelope.RunRef). omp caches up to the end of the first user message, so two
// runs of one skill on the same day, with different run ids and scratch dirs,
// must send the system prompt and the user prompt byte for byte; a later day
// changes only the date line. The run's own values reach it through the env,
// and the scope check still holds each run to its own event file.
func TestSystemPromptIsIdenticalAcrossRuns(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	writeInstance(t, root)
	aeon := filepath.Join(root, "aeon.toml")
	b, err := os.ReadFile(aeon)
	if err != nil {
		t.Fatal(err)
	}
	// Cover the parts of the system prompt that used to carry the run id: the
	// delegate hint and the delegated write paths next to the allow-list.
	b = append(b, []byte("[skills.heartbeat.delegate]\nskills = [\"digest\"]\nactions = [\"run\"]\n[skills.heartbeat.permissions]\nwrite = [\"memory/shared\"]\n")...)
	if err := os.WriteFile(aeon, b, 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(root, "skills", "heartbeat", "skill.toml")
	m, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, append(m, []byte("external_scratch = true\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(aeon)
	if err != nil {
		t.Fatal(err)
	}

	type sent struct{ sys, prompt, runID, scratch string }
	run := func(now time.Time) sent {
		t.Helper()
		var s sent
		fake := &fakeOMP{
			text: "HEARTBEAT_OK",
			inspect: func(req omp.Request) error {
				s.sys, s.prompt, s.runID = req.AppendSys, req.Prompt, fakeRunID(t, req)
				for _, entry := range req.ExtraEnv {
					if dir, ok := strings.CutPrefix(entry, "AEON_SCAN_DIR="); ok {
						s.scratch = dir
					}
				}
				// The run's own event file, at its real path, is inside scope.
				path := filepath.Join(req.Workspace, "memory", "events", s.runID+".json")
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					return err
				}
				return os.WriteFile(path, []byte("{}\n"), 0o644)
			},
		}
		rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
			OMP: fake, Git: noopGit{}, Notify: skipNotify{},
			Now: func() time.Time { return now },
		})
		if err != nil {
			t.Fatal(err)
		}
		if rec.ScopeOK == nil || !*rec.ScopeOK {
			t.Fatalf("run %s wrote its own event file but failed the scope check: %v", rec.ID, rec.ScopeViolations)
		}
		return s
	}
	first := run(time.Date(2026, 9, 25, 4, 0, 0, 0, time.UTC))
	second := run(time.Date(2026, 9, 25, 18, 30, 0, 0, time.UTC))
	later := run(time.Date(2026, 9, 27, 9, 0, 0, 0, time.UTC))

	if first.runID == second.runID || first.scratch == second.scratch || first.scratch == "" {
		t.Fatalf("runs did not differ: ids %q %q, scratch %q %q", first.runID, second.runID, first.scratch, second.scratch)
	}
	if first.sys != second.sys || first.sys != later.sys {
		t.Fatalf("system prompt differs between runs:\n--- first\n%s\n--- later\n%s", first.sys, later.sys)
	}
	if first.prompt != second.prompt {
		t.Fatalf("user prompt differs between runs on one day:\n--- first\n%s\n--- second\n%s", first.prompt, second.prompt)
	}
	if got := strings.Replace(later.prompt, "Today is 2026-09-27", "Today is 2026-09-25", 1); got != first.prompt {
		t.Fatalf("user prompt differs beyond the date:\n--- first\n%s\n--- later\n%s", first.prompt, later.prompt)
	}
	for _, s := range []sent{first, second, later} {
		for _, leak := range []string{s.runID, s.scratch} {
			if strings.Contains(s.sys, leak) || strings.Contains(s.prompt, leak) {
				t.Errorf("prompt carries per-run value %q", leak)
			}
		}
	}
	if strings.Contains(first.sys, "2026-09-2") {
		t.Errorf("system prompt carries the date:\n%s", first.sys)
	}
	if !strings.Contains(first.sys, "aeon delegate <skill> [--var ...]") || !strings.Contains(first.sys, "- memory/shared\n") {
		t.Fatalf("system prompt lost the delegate hint or the delegated write path:\n%s", first.sys)
	}
}
