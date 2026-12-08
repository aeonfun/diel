package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// fakeTextOMP is a fake invoker (implements Fake()) that returns a fixed final
// message, so runOnce reaches the canonical-result stage without auth, model
// resolution, or a network. It lets a test drive the AEON_STATUS parsing in
// the real runner, not just the helper.
type fakeTextOMP struct{ text string }

func (o fakeTextOMP) Run(context.Context, omp.Request) (omp.Result, error) {
	return omp.Result{Text: o.text, Usage: omp.Usage{InputTokens: 1, OutputTokens: 1}}, nil
}
func (fakeTextOMP) Fake() {}

func writeStatusInstance(t *testing.T, root string) {
	t.Helper()
	files := map[string]string{
		"aeon.toml": `version = 1
[omp]
binary = "/nonexistent/aeon-omp-status-test"
provider = "anthropic"
[skills.st]
enabled = true
write_scope = "own-memory"
`,
		"skills/st/skill.toml": `name = "st"
entrypoint = "SKILL.md"
write_scope = "own-memory"
tools = ["read", "write"]
`,
		"skills/st/SKILL.md": "# st\nDo the thing and report status.\n",
		"AGENTS.md":          "Aeon Next\n",
		"STRATEGY.md":        "defaults\n",
		"memory/MEMORY.md":   "index\n",
	}
	for p, b := range files {
		path := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func runStatus(t *testing.T, root, text string) *ledger.Record {
	t.Helper()
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := Run(context.Background(), cfg,
		Options{Skill: "st", NoGit: true, NoScore: true, NoNotify: true},
		Deps{OMP: fakeTextOMP{text: text}, Git: noopGit{}, Notify: skipNotify{},
			Now: func() time.Time { return time.Date(2026, 9, 5, 8, 0, 0, 0, time.UTC) }})
	if got == nil {
		t.Fatal("nil record")
	}
	return got
}

// TestReportedStatusRun proves the runner honors a skill's terminal
// AEON_STATUS line: "fail" downgrades skill_success and surfaces the reason,
// "partial" keeps success but records the caveat, and a plain OK sentinel is
// unchanged (no regression for skills that never emit the marker).
func TestReportedStatusRun(t *testing.T) {
	t.Parallel()
	t.Run("fail downgrades success", func(t *testing.T) {
		root := t.TempDir()
		writeStatusInstance(t, root)
		got := runStatus(t, root, "could not write the file\nAEON_STATUS: fail disk full")
		if got.SkillSuccess == nil || *got.SkillSuccess {
			t.Fatalf("a self-reported failure must not bank success, got %v", got.SkillSuccess)
		}
		if !strings.Contains(got.Error, "disk full") {
			t.Fatalf("want the failure reason in rec.Error, got %q", got.Error)
		}
	})

	t.Run("partial keeps success and records caveat", func(t *testing.T) {
		root := t.TempDir()
		writeStatusInstance(t, root)
		got := runStatus(t, root, "# card\nmapped 3 hosts\nAEON_STATUS: partial advisory IDs unverified")
		if got.SkillSuccess == nil || !*got.SkillSuccess {
			t.Fatalf("partial coverage is still a success, got %v", got.SkillSuccess)
		}
		if !strings.Contains(got.Caveat, "advisory IDs unverified") {
			t.Fatalf("want the partial caveat recorded, got %q", got.Caveat)
		}
	})

	t.Run("plain OK sentinel unchanged", func(t *testing.T) {
		root := t.TempDir()
		writeStatusInstance(t, root)
		got := runStatus(t, root, "HEARTBEAT_OK")
		if got.SkillSuccess == nil || !*got.SkillSuccess {
			t.Fatalf("a normal run must still succeed, got %v", got.SkillSuccess)
		}
		if got.Caveat != "" {
			t.Fatalf("no marker means no caveat, got %q", got.Caveat)
		}
	})
}
