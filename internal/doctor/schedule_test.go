package doctor

import (
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

func TestScheduleFindings(t *testing.T) {
	cfg, err := config.ParseBytes([]byte("version = 1\n[scheduler]\nowner = \"actions\"\n"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	managed := func(crons ...string) []byte {
		s := "on:\n  schedule:\n    # aeon:schedule begin\n"
		for _, c := range crons {
			s += "    - cron: \"" + c + "\"\n"
		}
		return []byte(s + "    # aeon:schedule end\n")
	}
	if f := scheduleFindings(cfg, managed("4 * * * *"), now); len(f) != 0 {
		t.Fatalf("a current managed schedule is quiet, got %v", f)
	}
	if f := scheduleFindings(cfg, managed("*/15 * * * *"), now); len(f) != 1 || !strings.Contains(f[0].Msg, "aeon secrets workflow") {
		t.Fatalf("a stale managed schedule warns, got %v", f)
	}
	if f := scheduleFindings(cfg, []byte("on:\n  schedule:\n    - cron: \"*/15 * * * *\"\n"), now); len(f) != 1 || !strings.Contains(f[0].Msg, "96 times a day") {
		t.Fatalf("a hand-written quarter-hour tick warns, got %v", f)
	}
	if f := scheduleFindings(cfg, []byte("on:\n  schedule:\n    - cron: \"4 * * * *\"\n"), now); len(f) != 0 {
		t.Fatalf("an hourly hand-written tick is quiet, got %v", f)
	}
}
