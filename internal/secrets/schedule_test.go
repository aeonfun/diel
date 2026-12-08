package secrets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The template ships the catch-up tick only, between the schedule markers.
func TestTemplateScheduleIsManaged(t *testing.T) {
	wf := string(templateWorkflow(t))
	block := "    " + ScheduleBegin + "\n    - cron: \"4 * * * *\"\n    " + ScheduleEnd + "\n"
	if !strings.Contains(wf, "  schedule:\n") || !strings.Contains(wf, block) {
		t.Fatalf("template schedule is not the managed catch-up block:\n%s", block)
	}
	if strings.Contains(wf, "*/15 * * * *") {
		t.Fatal("template still ticks every 15 minutes")
	}
}

func TestSyncSchedule(t *testing.T) {
	raw := []byte("on:\n  schedule:\n    # aeon:schedule begin\n    - cron: \"*/15 * * * *\"\n    # aeon:schedule end\n  repository_dispatch:\n")
	out, changed, err := SyncSchedule(raw, []string{"4 0,3 * * *", "19 7 * * *"})
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	want := "on:\n  schedule:\n    # aeon:schedule begin\n    - cron: \"4 0,3 * * *\"\n    - cron: \"19 7 * * *\"\n    # aeon:schedule end\n  repository_dispatch:\n"
	if string(out) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
	if _, changed, err := SyncSchedule(out, []string{"4 0,3 * * *", "19 7 * * *"}); err != nil || changed {
		t.Fatalf("second sync: changed=%v err=%v", changed, err)
	}
	// A hand-written schedule (no markers) is the operator's.
	hand := []byte("on:\n  schedule:\n    - cron: \"4 * * * *\"\n")
	if out, changed, err := SyncSchedule(hand, []string{"4 */3 * * *"}); err != nil || changed || string(out) != string(hand) {
		t.Fatalf("unmarked schedule touched: changed=%v err=%v", changed, err)
	}
	if _, _, err := SyncSchedule([]byte("    # aeon:schedule begin\n"), nil); err == nil {
		t.Fatal("an unpaired marker must fail")
	}
}

// `aeon secrets workflow` (Sync) writes the enabled skills' ticks into
// the template, and --check then finds it up to date.
func TestSyncWritesSkillSchedule(t *testing.T) {
	cfg := testCfg(t, `
[scheduler]
owner = "actions"
timezone = "UTC"
[skills.digest]
enabled = true
schedule = "30 8 * * *"
[skills.idle]
enabled = false
schedule = "0 1 * * *"
`)
	for _, name := range []string{"digest", "idle"} {
		dir := filepath.Join(cfg.WorkspaceDir, "skills", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "skill.toml"), []byte("name = \""+name+"\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, _, changed, err := Sync(templateWorkflow(t), cfg, nil)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	want := "    " + ScheduleBegin + "\n    - cron: \"4 * * * *\"\n    - cron: \"34 8 * * *\"\n    " + ScheduleEnd + "\n"
	if !strings.Contains(string(out), want) {
		t.Fatalf("schedule block not written; want:\n%s", want)
	}
	if _, _, changed, err := Sync(out, cfg, nil); err != nil || changed {
		t.Fatalf("second sync: changed=%v err=%v", changed, err)
	}
}
