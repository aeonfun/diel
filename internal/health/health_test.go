package health

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

func TestRankOrdersByScore(t *testing.T) {
	ok := ledger.Bool(true)
	s5, s2 := 5, 2
	rows := Rank([]*ledger.Record{
		{Skill: "digest", Status: ledger.StatusCompleted, SkillSuccess: ok, Score: &s2},
		{Skill: "heartbeat", Status: ledger.StatusCompleted, SkillSuccess: ok, Score: &s5},
		{Skill: "heartbeat", Status: ledger.StatusCompleted, SkillSuccess: ok, Score: &s5},
	}, map[string]ledger.CronEntry{"digest": {ConsecutiveFails: 2}})
	if len(rows) != 2 {
		t.Fatalf("rows %d", len(rows))
	}
	if rows[0].Skill != "heartbeat" || rows[0].Rank != 1 || rows[0].AvgScore != 5 {
		t.Fatalf("top %+v", rows[0])
	}
	if rows[1].Skill != "digest" || !contains(rows[1].Flags, "low_score") || !contains(rows[1].Flags, "failing") {
		t.Fatalf("digest %+v", rows[1])
	}
}

func TestLastScoreFlagsLow(t *testing.T) {
	ok := ledger.Bool(true)
	s5, s2 := 5, 2
	rows := Rank([]*ledger.Record{
		{Skill: "github-monitor", Status: ledger.StatusCompleted, SkillSuccess: ok, Score: &s2},
		{Skill: "github-monitor", Status: ledger.StatusCompleted, SkillSuccess: ok, Score: &s5},
	}, nil)
	if len(rows) != 1 || rows[0].LastScore != 2 || rows[0].AvgScore < 3 {
		t.Fatalf("%+v", rows)
	}
	if !contains(rows[0].Flags, "low_score") {
		t.Fatalf("last score 2 should flag low_score: %+v", rows[0])
	}
}

func TestLastScoresTakesNewest(t *testing.T) {
	s4, s1 := 4, 1
	got := LastScores([]*ledger.Record{
		{Skill: "digest", Status: ledger.StatusCompleted, Score: &s4},
		{Skill: "digest", Status: ledger.StatusCompleted, Score: &s1},
	})
	if got["digest"] != 4 {
		t.Fatalf("%v", got)
	}
}

// A quiet success the runner did not score passes the score gate when it is
// the newest run that has a say; an older quiet run under a newer low score,
// a skipped failure, or a skip for another reason does not.
func TestLastQuietTakesNewest(t *testing.T) {
	s1, s4 := 1, 4
	ok, failed := true, false
	quietRec := func(skill string) *ledger.Record {
		return &ledger.Record{Skill: skill, Status: ledger.StatusCompleted, ScoreStatus: ledger.ScoreSkipped,
			ScoreFlags: []string{ledger.ScoreFlagQuiet}, SkillSuccess: &ok}
	}
	got := LastQuiet([]*ledger.Record{
		// heartbeat: a no-score manual run, then quiet, then an older low score.
		{Skill: "heartbeat", Status: ledger.StatusCompleted, ScoreStatus: ledger.ScoreSkipped, SkillSuccess: &ok},
		quietRec("heartbeat"),
		{Skill: "heartbeat", Status: ledger.StatusCompleted, Score: &s1},
		// digest: a newer low score above an older quiet run.
		{Skill: "digest", Status: ledger.StatusCompleted, Score: &s1},
		quietRec("digest"),
		// skill-health: a quiet-flagged run that failed after it was recorded.
		{Skill: "skill-health", Status: ledger.StatusCompleted, ScoreStatus: ledger.ScoreSkipped,
			ScoreFlags: []string{ledger.ScoreFlagQuiet}, SkillSuccess: &failed},
		{Skill: "skill-health", Status: ledger.StatusCompleted, Score: &s4},
	})
	if !got["heartbeat"] || got["digest"] || got["skill-health"] {
		t.Fatalf("LastQuiet = %v, want only heartbeat", got)
	}
}

func TestWriteRanking(t *testing.T) {
	dir := t.TempDir()
	if err := Write(dir, []Row{{Skill: "heartbeat", Rank: 1, Runs: 1, Successes: 1, AvgScore: 5, ScoredRuns: 1, LastScore: 5}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "memory", "skill-health", "ranking.json")); err != nil {
		t.Fatal(err)
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// A provider's rate limit or pause is not the skill's failure, in the ranking as
// in the cron reducer.
func TestRankIgnoresProviderLimits(t *testing.T) {
	now := time.Now().UTC()
	no := false
	var recs []*ledger.Record
	for i, msg := range []string{"provider limited: 429", "provider paused: x is rate_limited until y", "spend cap: today $1 >= $1", "real failure"} {
		recs = append(recs, &ledger.Record{ID: "run_" + string(rune('a'+i)), Skill: "digest", Status: ledger.StatusCompleted, SkillSuccess: &no, CreatedAt: now.Add(time.Duration(i) * time.Minute), CompletedAt: &now, Error: msg})
	}
	rows := Rank(recs, nil)
	if len(rows) != 1 || rows[0].Failures != 1 {
		t.Fatalf("rows = %+v, want exactly the one real failure counted", rows)
	}
}

// TestRankAveragesCostAndTokens: average cost (scorer included) and tokens are
// per run that invoked a model; a policy skip does not drag them down.
func TestRankAveragesCostAndTokens(t *testing.T) {
	ok := ledger.Bool(true)
	rows := Rank([]*ledger.Record{
		{Skill: "digest", Status: ledger.StatusCompleted, SkillSuccess: ok, AttemptLog: []ledger.Attempt{{}},
			Usage: ledger.Usage{InputTokens: 1000, CacheRead: 3000, OutputTokens: 200, CostUSD: 0.30}, ScoreUsage: &ledger.Usage{CostUSD: 0.02}},
		{Skill: "digest", Status: ledger.StatusCompleted, SkillSuccess: ok, AttemptLog: []ledger.Attempt{{}},
			Usage: ledger.Usage{InputTokens: 600, OutputTokens: 0, CostUSD: 0.10}},
		{Skill: "digest", Status: ledger.StatusCompleted, SkillSuccess: ledger.Bool(false), Error: "spend cap: today $5 >= daily cap $5"},
	}, nil)
	if len(rows) != 1 {
		t.Fatalf("rows %+v", rows)
	}
	r := rows[0]
	if r.Runs != 3 || r.AvgTokens != 2400 || r.AvgCostUSD < 0.2099 || r.AvgCostUSD > 0.2101 {
		t.Fatalf("averages %+v, want 2400 tokens and $0.21 over the two metered runs", r)
	}
	if md := Markdown(rows); !strings.Contains(md, "| avg $ | avg tok |") || !strings.Contains(md, "$0.2100 | 2.4k |") {
		t.Fatalf("markdown:\n%s", md)
	}
}

// TestRankLeavesUnscoredOutOfScoreOrder: a skill with no score in the window
// (heartbeat, whose quiet all-clears the runner does not grade) is not ranked at
// the bottom as an average of 0. It sorts after every scored skill with Rank 0,
// no low_score flag, and its own Unscored section in ranking.md, so the worst
// ranked skill (what evolve picks from) is always one that was really scored.
func TestRankLeavesUnscoredOutOfScoreOrder(t *testing.T) {
	ok, no := ledger.Bool(true), ledger.Bool(false)
	s2, s4 := 2, 4
	quiet := func() *ledger.Record {
		return &ledger.Record{Skill: "heartbeat", Status: ledger.StatusCompleted, SkillSuccess: ok,
			ScoreStatus: ledger.ScoreSkipped, ScoreFlags: []string{ledger.ScoreFlagQuiet}}
	}
	rows := Rank([]*ledger.Record{
		quiet(), quiet(), quiet(),
		{Skill: "digest", Status: ledger.StatusCompleted, SkillSuccess: ok, Score: &s2},
		{Skill: "research", Status: ledger.StatusCompleted, SkillSuccess: ok, Score: &s4},
		{Skill: "feed", Status: ledger.StatusCompleted, SkillSuccess: no},
		{Skill: "feed", Status: ledger.StatusCompleted, SkillSuccess: no},
	}, map[string]ledger.CronEntry{"feed": {ConsecutiveFails: 2}})
	var order []string
	for _, r := range rows {
		order = append(order, r.Skill)
	}
	if strings.Join(order, ",") != "research,digest,heartbeat,feed" {
		t.Fatalf("order = %v, want scored skills first, then the unscored ones", order)
	}
	ranked, unscored := Split(rows)
	if len(ranked) != 2 || ranked[0].Rank != 1 || ranked[1].Rank != 2 || ranked[len(ranked)-1].Skill != "digest" {
		t.Fatalf("ranked = %+v, want research 1, digest 2 (the worst scored skill)", ranked)
	}
	if len(unscored) != 2 {
		t.Fatalf("unscored = %+v", unscored)
	}
	for _, r := range unscored {
		if !r.Unscored || r.Rank != 0 || r.ScoredRuns != 0 || contains(r.Flags, "low_score") {
			t.Fatalf("unscored row %+v: want Unscored, Rank 0 and no low_score", r)
		}
	}
	hb, feed := unscored[0], unscored[1]
	if hb.Skill != "heartbeat" || hb.QuietRuns != 3 || hb.Successes != 3 || len(hb.Flags) != 0 {
		t.Fatalf("heartbeat %+v, want 3 quiet successes and no flags", hb)
	}
	if feed.Skill != "feed" || !contains(feed.Flags, "failing") {
		t.Fatalf("feed %+v: an unscored skill still keeps its failing flag", feed)
	}
	if contains(ranked[0].Flags, "low_score") || !contains(ranked[1].Flags, "low_score") {
		t.Fatalf("ranked flags %+v", ranked)
	}

	md := Markdown(rows)
	table, section, found := strings.Cut(md, "## Unscored")
	if !found {
		t.Fatalf("markdown has no Unscored section:\n%s", md)
	}
	if strings.Contains(table, "heartbeat") || strings.Contains(table, "feed") {
		t.Fatalf("an unscored skill sits in the rank table:\n%s", md)
	}
	if !strings.Contains(table, "| 2 | digest |") || !strings.Contains(section, "| heartbeat | 3 | 3 | 0 | 3 |") ||
		!strings.Contains(section, "| feed | 2 | 0 | 2 | 0 |") || !strings.Contains(section, "failing") {
		t.Fatalf("markdown:\n%s", md)
	}
}

// With only unscored skills there is no rank table, only the Unscored list.
func TestMarkdownAllUnscored(t *testing.T) {
	ok := ledger.Bool(true)
	rows := Rank([]*ledger.Record{{Skill: "heartbeat", Status: ledger.StatusCompleted, SkillSuccess: ok,
		ScoreStatus: ledger.ScoreSkipped, ScoreFlags: []string{ledger.ScoreFlagQuiet}}}, nil)
	md := Markdown(rows)
	if !strings.Contains(md, "No scored runs yet.") || strings.Contains(md, "| rank |") || !strings.Contains(md, "| heartbeat | 1 | 1 | 0 | 1 |") {
		t.Fatalf("markdown:\n%s", md)
	}
}

// ranking.json carries the unscored marker so the skill-health narrator can
// tell "no score" from a score of 0.
func TestWriteRankingMarksUnscored(t *testing.T) {
	dir := t.TempDir()
	if err := Write(dir, []Row{{Skill: "heartbeat", Runs: 2, Successes: 2, QuietRuns: 2, Unscored: true}}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "memory", "skill-health", "ranking.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"unscored": true`, `"quiet_runs": 2`, `"rank": 0`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("ranking.json missing %s:\n%s", want, raw)
		}
	}
}
