package due

import (
	"slices"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/skill"
)

func cronsCfg(t *testing.T, tz string) *config.File {
	t.Helper()
	cfg, err := config.ParseBytes([]byte("version = 1\n[scheduler]\nowner = \"actions\"\ntimezone = \""+tz+"\"\n"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func scheduled(name, schedule string) *skill.Skill {
	return &skill.Skill{Name: name, Enabled: true, Schedule: schedule}
}

// The workflow ticks 4 minutes after each enabled skill slot, whatever days
// the slot is on, plus every hour; a slot that the catch-up grid already has
// adds nothing. This is a real instance's aeon.toml.
func TestActionsCronsFollowSkillSlots(t *testing.T) {
	list := []*skill.Skill{
		scheduled("bd-radar", "15 7 1-31/2 * *"),
		scheduled("mention-radar", "30 7 2-30/2 * *"),
		scheduled("digest", "0 8 * * *"),
		scheduled("improve", "30 8 * * *"),
		scheduled("engagement-act", "30 9 1-31/2 * *"),
		scheduled("brief", "0 6 * * *"),
		scheduled("evening", "0 17 * * *"),
		scheduled("weekly", "0 18 * * 0"),
		scheduled("on-demand", ""),
		scheduled("by-hand", "workflow_dispatch"),
		{Name: "reactive", Enabled: true, When: "digest.success"},
		{Name: "off", Enabled: false, Schedule: "0 1 * * *"},
		{Name: "laptop", Enabled: true, Schedule: "0 2 * * *", Runtime: "local"},
	}
	got, err := ActionsCrons(cronsCfg(t, "UTC"), list, time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"4 * * * *",
		"19 7 * * *",
		"34 7,8,9 * * *",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("crons = %q, want %q", got, want)
	}
}

func TestActionsCronsCatchUpOnly(t *testing.T) {
	got, err := ActionsCrons(cronsCfg(t, "UTC"), nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{CatchUpCron}) || CatchUpCron != "4 * * * *" {
		t.Fatalf("crons = %q, want only %q", got, CatchUpCron)
	}
	// A slot on the grid already is the same schedule.
	got, _ = ActionsCrons(cronsCfg(t, "UTC"), []*skill.Skill{scheduled("a", "0 */6 * * *")}, time.Now())
	if !slices.Equal(got, []string{CatchUpCron}) {
		t.Fatalf("crons = %q, want only %q", got, CatchUpCron)
	}
}

// GitHub cron is UTC: a skill in a zone with daylight saving time gets a tick
// on each side of the change, and the answer does not depend on the day it is
// written.
func TestActionsCronsConvertTimezone(t *testing.T) {
	cfg := cronsCfg(t, "America/Toronto")
	list := []*skill.Skill{scheduled("morning", "0 9 * * *")}
	for _, now := range []time.Time{
		time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 7, 10, 0, 0, 0, 0, time.UTC),
	} {
		got, err := ActionsCrons(cfg, list, now)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"4 * * * *"}
		if !slices.Equal(got, want) {
			t.Fatalf("crons at %s = %q, want %q", now, got, want)
		}
	}
}

// A slot late in the hour wraps to the next hour (and day), and slots denser
// than the cap fall back to the fixed quarter-hour tick.
func TestActionsCronsWrapAndDense(t *testing.T) {
	cfg := cronsCfg(t, "UTC")
	got, _ := ActionsCrons(cfg, []*skill.Skill{scheduled("late", "58 23 * * *")}, time.Now())
	if want := []string{"2 0 * * *", "4 * * * *"}; !slices.Equal(got, want) {
		t.Fatalf("crons = %q, want %q", got, want)
	}
	got, _ = ActionsCrons(cfg, []*skill.Skill{scheduled("hourly", "0 * * * *")}, time.Now())
	if want := []string{"4 * * * *"}; !slices.Equal(got, want) {
		t.Fatalf("crons = %q, want %q", got, want)
	}
	got, _ = ActionsCrons(cfg, []*skill.Skill{scheduled("busy", "*/5 * * * *")}, time.Now())
	if want := []string{"*/15 * * * *"}; !slices.Equal(got, want) {
		t.Fatalf("crons = %q, want %q", got, want)
	}
	got, _ = ActionsCrons(cfg, []*skill.Skill{scheduled("typo", "61 * * * *")}, time.Now())
	if !slices.Equal(got, []string{CatchUpCron}) {
		t.Fatalf("an unparseable schedule adds nothing, got %q", got)
	}
}

func TestTicksPerDay(t *testing.T) {
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		crons []string
		want  int
	}{
		{[]string{"*/15 * * * *"}, 96},
		{[]string{"4 * * * *", "19 7 * * *", "34 7,9 * * *"}, 27},
		{[]string{"4 0,3,6,8,12,15,17,18,21 * * *", "19 7 * * *", "34 7,8,9 * * *"}, 13},
		{[]string{"4 */3 * * *", "4 0 * * *"}, 8},
		{[]string{"bogus"}, 0},
	} {
		if got := TicksPerDay(c.crons, now); got != c.want {
			t.Errorf("TicksPerDay(%q) = %d, want %d", c.crons, got, c.want)
		}
	}
}

// PlannedGap is the longest planned stretch without a tick, the night wrap
// included; tickwatch caps its silence threshold with it.
func TestPlannedGap(t *testing.T) {
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		crons []string
		want  time.Duration
	}{
		{[]string{"4 * * * *"}, time.Hour},
		{[]string{"4 * * * *", "19 7 * * *", "34 7,8,9 * * *"}, time.Hour},
		{[]string{"4 */3 * * *"}, 3 * time.Hour},
		{[]string{"4 0,3,6,8,12,15,17,18,21 * * *", "19 7 * * *", "34 7,8,9 * * *"}, 3 * time.Hour},
		{[]string{"0 6,18 * * *"}, 12 * time.Hour},
		{[]string{"0 22 * * *", "0 2 * * *"}, 20 * time.Hour},
		{[]string{"0 9 * * *"}, 24 * time.Hour},
		{[]string{"bogus"}, 0},
		{nil, 0},
	} {
		if got := PlannedGap(c.crons, now); got != c.want {
			t.Errorf("PlannedGap(%q) = %v, want %v", c.crons, got, c.want)
		}
	}
}
