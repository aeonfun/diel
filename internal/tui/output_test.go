package tui

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// TestOutputTargetDoesNotAttributeEarlierResultToFailedRun pins #139: a run
// selected from the run history that has no ResultPath (it failed before
// writing output) must not silently show the skill's current
// output/<skill>/latest.md, which can belong to an earlier, successful run of
// the same skill. Repro: a prior successful heartbeat leaves latest.md on
// disk, then a later heartbeat fails on an invalid model before writing
// anything; selecting that failed run's output must not show HEARTBEAT_OK.
func TestOutputTargetDoesNotAttributeEarlierResultToFailedRun(t *testing.T) {
	success := true
	failure := false
	m := model{
		focus: focusRuns,
		snap: snapshot{
			runs: []*ledger.Record{
				{ID: "run_failed", Skill: "heartbeat", ResultPath: "", SkillSuccess: &failure},
				{ID: "run_ok", Skill: "heartbeat", ResultPath: "/ws/output/heartbeat/run_ok.md", SkillSuccess: &success},
			},
		},
		cursor: 0, // the failed run
	}

	title, path := m.outputTarget()

	if path != "" {
		t.Fatalf("failed run with no ResultPath must not resolve a path, got %q", path)
	}
	if !strings.Contains(title, "heartbeat") {
		t.Fatalf("title should name the skill, got %q", title)
	}
	if strings.Contains(title, "run_ok") {
		t.Fatalf("title must identify the selected run, not a different one: %q", title)
	}
}

// TestOutputTargetUsesRunResultPathWhenPresent: the non-regression case - a
// run with a recorded ResultPath shows exactly that file.
func TestOutputTargetUsesRunResultPathWhenPresent(t *testing.T) {
	m := model{
		focus: focusRuns,
		snap: snapshot{
			runs: []*ledger.Record{
				{ID: "run_ok", Skill: "heartbeat", ResultPath: "/ws/output/heartbeat/run_ok.md"},
			},
		},
		cursor: 0,
	}
	_, path := m.outputTarget()
	if path != "/ws/output/heartbeat/run_ok.md" {
		t.Fatalf("got path %q, want the run's own ResultPath", path)
	}
}

// TestOutputTargetSkillPanelShowsSkillLatest: selecting from the skills panel
// (not a specific run) legitimately means "this skill's current result" -
// unchanged by the #139 fix, which only tightens the per-run case.
func TestOutputTargetSkillPanelShowsSkillLatest(t *testing.T) {
	m := model{
		focus: focusSkills,
		cfg:   &config.File{WorkspaceDir: "/ws"},
		snap:  snapshot{skills: []*skill.Skill{{Name: "digest"}}},
	}
	title, path := m.outputTarget()
	if title != "output - digest" {
		t.Fatalf("got title %q", title)
	}
	if path != filepath.Join("/ws", "output", "digest", "latest.md") {
		t.Fatalf("got path %q, want the skill's latest.md", path)
	}
}
