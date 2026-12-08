package ledger

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

func TestCompactArchivesOnlySettledOldRecords(t *testing.T) {
	s := New(t.TempDir())
	now := time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)
	old := now.Add(-ArchiveAfter - 24*time.Hour)
	mk := func(id, skill, status string, at time.Time, edit func(*Record)) {
		t.Helper()
		done := at
		r := &Record{ID: id, Skill: skill, Status: status, CreatedAt: at, CompletedAt: &done,
			SkillSuccess: Bool(true), Publish: PublishPublished, Notify: NotifyDelivered, ScoreStatus: ScoreScored}
		if edit != nil {
			edit(r)
		}
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
		// Save stamps UpdatedAt with the real clock; put it back in the past.
		raw, _ := os.ReadFile(s.Path(id))
		var back Record
		_ = json.Unmarshal(raw, &back)
		back.UpdatedAt = at
		enc, _ := encodeRecord(&back)
		_ = os.WriteFile(s.Path(id), enc, 0o644)
	}
	mk("run_20260701T000000Z_digest_000001", "digest", StatusCompleted, old.Add(-time.Hour), nil) // archived
	mk("run_20260701T010000Z_digest_000002", "digest", StatusCompleted, old.Add(-30*time.Minute), func(r *Record) { r.Publish = PublishPending })
	mk("run_20260701T020000Z_digest_000003", "digest", StatusPartial, old.Add(-20*time.Minute), nil)
	mk("run_20260701T030000Z_digest_000004", "digest", StatusCompleted, old.Add(-10*time.Minute), func(r *Record) { r.Approval = &Approval{State: ApprovalPending} })
	mk("run_20260801T000000Z_digest_000005", "digest", StatusCompleted, old, func(r *Record) { r.SkillSuccess = Bool(false) }) // archived
	mk("run_20261101T000000Z_digest_000006", "digest", StatusCompleted, now.Add(-time.Hour), func(r *Record) { r.SkillSuccess = Bool(false) })
	// news ran once, long ago: its only record is its newest, newest success
	// and newest graded run, which the score and idle gates still read.
	score := 4
	mk("run_20260601T000000Z_news_000007", "news", StatusCompleted, old.Add(-24*time.Hour), func(r *Record) { r.Score = &score })

	n, err := s.Compact(now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("archived %d, want 2", n)
	}
	hot, _ := s.List()
	if len(hot) != 5 {
		t.Fatalf("hot ledger has %d records, want 5", len(hot))
	}
	for _, r := range hot {
		if r.ID == "run_20260701T000000Z_digest_000001" || r.ID == "run_20260801T000000Z_digest_000005" {
			t.Fatalf("%s is still hot", r.ID)
		}
	}
	all, _, _ := s.ListAll()
	if len(all) != 7 {
		t.Fatalf("ListAll = %d, want 7", len(all))
	}
	got, err := s.Load("run_20260801T000000Z_digest_000005")
	if err != nil || got.Skill != "digest" {
		t.Fatalf("archived record not loadable: %v", err)
	}
	if _, err := os.Stat(s.archivePath(got.ID)); err != nil {
		t.Fatalf("not under archive/2026-08: %v", err)
	}
	// The cron rebuild still counts archived runs.
	if err := s.RebuildCron(); err != nil {
		t.Fatal(err)
	}
	cron, _ := s.LoadCron()
	if cron["digest"].TotalRuns != 6 {
		t.Fatalf("rebuilt digest total_runs = %d, want 6", cron["digest"].TotalRuns)
	}
	// A late change brings the record back to the hot ledger, once.
	got.Reaction = &Reaction{Rank: "up"}
	if err := s.Save(got); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.archivePath(got.ID)); !os.IsNotExist(err) {
		t.Fatal("record is both hot and archived")
	}
	if all, _, _ := s.ListAll(); len(all) != 7 {
		t.Fatalf("ListAll = %d after the move back, want 7", len(all))
	}
}
