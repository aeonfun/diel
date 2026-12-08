package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestNearRenewalHonorsSubscriptionTimezone: the renewal wall-clock is read in
// the subscription's own zone (§4 line 278), so the near-renewal window is not
// skewed by the tz offset the way a hardcoded-UTC read would be.
func TestNearRenewalHonorsSubscriptionTimezone(t *testing.T) {
	// Renewal at 00:00 on 2026-09-15 in America/Toronto (UTC-4 in September) is
	// 04:00 UTC. At 02:00 UTC on the 15th the renewal is 2h AHEAD, so a 72h window
	// is near; read as UTC it would already be 2h PAST and wrongly report false.
	sub := Subscription{RenewalDate: "2026-09-15", RenewalTime: "00:00", Timezone: "America/Toronto"}
	now := time.Date(2026, 9, 15, 2, 0, 0, 0, time.UTC)
	if !NearRenewal(sub, now, 72*time.Hour) {
		t.Fatal("renewal in the plan's zone is still ahead; want near-renewal true")
	}
	// The same instant read as UTC (renewal already past) is not near renewal,
	// proving the zone actually changes the answer.
	utc := Subscription{RenewalDate: "2026-09-15", RenewalTime: "00:00", Timezone: "UTC"}
	if NearRenewal(utc, now, 72*time.Hour) {
		t.Fatal("a UTC renewal at 00:00 is already past at 02:00 UTC; want false")
	}
}

// TestLoadDefaultsSubscriptionTimezone: an unset subscription timezone follows
// the scheduler; an invalid one is rejected at load.
func TestLoadDefaultsSubscriptionTimezone(t *testing.T) {
	f := &File{
		Version:       1,
		Scheduler:     Scheduler{Timezone: "America/Toronto"},
		Subscriptions: map[string]Subscription{"primary": {RenewalDate: "2026-09-15"}},
	}
	if err := f.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := f.Subscriptions["primary"].Timezone; got != "America/Toronto" {
		t.Fatalf("subscription tz should default to scheduler tz, got %q", got)
	}

	bad := &File{
		Version:       1,
		Scheduler:     Scheduler{Timezone: "UTC"},
		Subscriptions: map[string]Subscription{"primary": {Timezone: "Mars/Olympus"}},
	}
	if err := bad.Validate(); err == nil {
		t.Fatal("an invalid subscription timezone must be rejected at load")
	}
}

// TestValidateRejectsBadSchedulerTimezone: run-due loads [scheduler] timezone
// before it schedules anything, so a bad zone must fail at load and name that
// key, with or without a subscription that inherits it (#547).
func TestValidateRejectsBadSchedulerTimezone(t *testing.T) {
	for _, tc := range []struct {
		name string
		subs map[string]Subscription
	}{
		{"no subscriptions", nil},
		{"inheriting subscription", map[string]Subscription{"primary": {RenewalDate: "2026-09-15"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &File{Version: 1, Scheduler: Scheduler{Timezone: "Mars/Olympus"}, Subscriptions: tc.subs}
			err := f.Validate()
			if err == nil {
				t.Fatal("an invalid scheduler timezone must be rejected at load")
			}
			if msg := err.Error(); !strings.Contains(msg, `scheduler.timezone "Mars/Olympus"`) || strings.Contains(msg, "subscriptions.") {
				t.Fatalf("error must name scheduler.timezone, got %q", msg)
			}
		})
	}
}

// readUsage returns the grant-usage counters in ws, failing the test if the
// file is missing or is not the flat counter map.
func readUsage(t *testing.T, ws string) map[string]int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(GrantUsageFile)))
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]int{}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("merged grant-usage is not a counter map: %v\n%s", err, raw)
	}
	return m
}

// TestMergeDailyUsageAddsBothSidesIncrements pins the conflict merge two
// writers (a local daemon and an Actions run) need on the per-grant daily
// counters: each side's increments over the common base are added, so an
// action counted on either side still counts against max_daily_actions, and
// the record is written exactly as IncrDaily writes it.
func TestMergeDailyUsageAddsBothSidesIncrements(t *testing.T) {
	base := []byte(`{"notify:2026-10-03": 1, "github:2026-10-03": 5, "notify:2026-10-02": 2}`)
	ours := []byte(`{"notify:2026-10-03": 3, "github:2026-10-03": 5, "notify:2026-10-02": 2, "slack:2026-10-03": 1}`)
	theirs := []byte(`{"notify:2026-10-03": 2, "github:2026-10-03": 6, "notify:2026-10-02": 2, "deploy:2026-10-03": 4}`)
	ws := t.TempDir()
	if err := MergeDailyUsage(ws, base, ours, theirs); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{
		"notify:2026-10-03": 4, // 1 + 2 (ours) + 1 (theirs)
		"github:2026-10-03": 6, // only theirs counted one more
		"notify:2026-10-02": 2, // untouched on both sides: kept, not doubled
		"slack:2026-10-03":  1, // only on ours
		"deploy:2026-10-03": 4, // only on theirs
	}
	raw, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(GrantUsageFile)))
	if err != nil {
		t.Fatal(err)
	}
	wantRaw, _ := json.MarshalIndent(want, "", "  ")
	if string(raw) != string(wantRaw)+"\n" {
		t.Fatalf("merged record =\n%s\nwant\n%s", raw, wantRaw)
	}
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	if got := DailyUsed(ws, "notify", now); got != 4 {
		t.Fatalf("DailyUsed(notify) = %d after merge, want 4", got)
	}
}

// TestMergeDailyUsageWithoutBaseSumsBothSides pins the add/add case: no base
// stage means neither side's record existed at the fork point, so every count
// on each side was made after it and the two are summed without double
// counting anything.
func TestMergeDailyUsageWithoutBaseSumsBothSides(t *testing.T) {
	ws := t.TempDir()
	ours := []byte(`{"notify:2026-10-03": 2}`)
	theirs := []byte(`{"notify:2026-10-03": 3, "github:2026-10-03": 1}`)
	if err := MergeDailyUsage(ws, nil, ours, theirs); err != nil {
		t.Fatal(err)
	}
	got := readUsage(t, ws)
	if got["notify:2026-10-03"] != 5 || got["github:2026-10-03"] != 1 || len(got) != 2 {
		t.Fatalf("merged = %v, want notify 5 and github 1", got)
	}
}

// TestMergeDailyUsageNeverBelowEitherSide pins that the merge never counts a
// grant lower than either side read it, whatever the base: a side that lost
// counts (deleted the record, or IncrDaily reset a corrupt one), a side that
// does not parse, and a base above both sides all leave every counter at or
// above both sides. Over-counting only throttles; under-counting would let a
// grant run past its daily cap.
func TestMergeDailyUsageNeverBelowEitherSide(t *testing.T) {
	cases := []struct {
		name               string
		base, ours, theirs []byte
	}{
		{"ours deleted", []byte(`{"a:2026-10-03": 5}`), nil, []byte(`{"a:2026-10-03": 6}`)},
		{"ours reset", []byte(`{"a:2026-10-03": 5}`), []byte(`{"a:2026-10-03": 1}`), []byte(`{"a:2026-10-03": 6}`)},
		{"theirs corrupt", []byte(`{"a:2026-10-03": 5}`), []byte(`{"a:2026-10-03": 7}`), []byte(`{broken`)},
		{"base corrupt", []byte(`{broken`), []byte(`{"a:2026-10-03": 7}`), []byte(`{"a:2026-10-03": 6}`)},
		{"base above both", []byte(`{"a:2026-10-03": 9}`), []byte(`{"a:2026-10-03": 2}`), []byte(`{"a:2026-10-03": 3}`)},
		{"no base, one side", nil, nil, []byte(`{"a:2026-10-03": 4}`)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ws := t.TempDir()
			if err := MergeDailyUsage(ws, c.base, c.ours, c.theirs); err != nil {
				t.Fatal(err)
			}
			got := readUsage(t, ws)
			for _, side := range [][]byte{c.ours, c.theirs} {
				m := map[string]int{}
				_ = json.Unmarshal(side, &m)
				for k, v := range m {
					if got[k] < v {
						t.Fatalf("merged %s = %d, below a side's %d (merged %v)", k, got[k], v, got)
					}
				}
			}
		})
	}
}
