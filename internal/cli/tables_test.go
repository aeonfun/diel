package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// columnsAligned reports whether every row has a value starting exactly where
// the header's column starts, so a long name does not push later columns.
func columnsAligned(t *testing.T, out, column string) {
	t.Helper()
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	at := -1
	for i, l := range lines {
		if j := strings.Index(l, " "+column+" "); j >= 0 && at < 0 {
			at, lines = j+1, lines[i+1:]
			break
		}
	}
	if at < 0 || len(lines) == 0 {
		t.Fatalf("no %s header or rows in:\n%s", column, out)
	}
	for _, l := range lines {
		if len(l) <= at || l[at-1] != ' ' || l[at] == ' ' {
			t.Errorf("%s column not at %d in %q", column, at, l)
		}
	}
}

// TestSkillsAndStatusTablesFitLongNames: preference-profile (18 chars) and
// shared-memory (13) overflowed the fixed 16/12 columns and shifted the rest
// of their rows.
func TestSkillsAndStatusTablesFitLongNames(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.Init(dir, true); err != nil {
		t.Fatal(err)
	}
	chdir(t, dir)
	_, out := captureStdout(t, func() int { return cmdSkills(nil) })
	if !strings.Contains(out, "preference-profile") {
		t.Fatalf("scaffold changed; no long skill name in:\n%s", out)
	}
	columnsAligned(t, out, "ON")
	columnsAligned(t, out, "MODEL")

	store := ledger.New(dir)
	now := time.Now().UTC()
	for _, sk := range []string{"heartbeat", "preference-profile"} {
		if err := store.Save(&ledger.Record{ID: "run_" + now.Format("20060102T150405Z") + "_" + sk + "_abc123", Skill: sk, Status: ledger.StatusCompleted, CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	_, out = captureStdout(t, func() int { return cmdStatus(nil) })
	columnsAligned(t, out, "STATUS")
}
