package health

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/usage"
)

// Row is one skill's health over the ledger window. Rank orders only the
// skills with at least one score (1 = best); a skill with no score in the
// window (every run quiet, skipped or failed before grading) is Unscored, has
// Rank 0 and sorts after every ranked skill. Its AvgScore of 0 means "no
// score", never "scored 0", so nothing may read it as the worst skill.
type Row struct {
	Skill      string  `json:"skill"`
	Rank       int     `json:"rank"`
	Unscored   bool    `json:"unscored"`
	Runs       int     `json:"runs"`
	Successes  int     `json:"successes"`
	Failures   int     `json:"failures"`
	AvgScore   float64 `json:"avg_score"`
	ScoredRuns int     `json:"scored_runs"`
	// QuietRuns counts the quiet successes the runner did not score (a
	// one-line all-clear, ledger.ScoreFlagQuiet).
	QuietRuns        int    `json:"quiet_runs"`
	LastScore        int    `json:"last_score"`
	LastStatus       string `json:"last_status"`
	LastRunID        string `json:"last_run_id"`
	ConsecutiveFails int    `json:"consecutive_fails"`
	// AvgCostUSD (scorer included) and AvgTokens (every prompt and output
	// token) are per completed run that invoked a model; a skip is left out.
	AvgCostUSD float64  `json:"avg_cost_usd"`
	AvgTokens  int      `json:"avg_tokens"`
	Flags      []string `json:"flags"`
}

func Rank(recs []*ledger.Record, cron map[string]ledger.CronEntry) []Row {
	type agg struct {
		row       Row
		scoreSum  int
		lastSet   bool
		metered   int
		costSum   float64
		tokensSum int
	}
	by := map[string]*agg{}
	for _, rec := range recs {
		if rec == nil || rec.Skill == "" {
			continue
		}
		a := by[rec.Skill]
		if a == nil {
			a = &agg{row: Row{Skill: rec.Skill, Flags: []string{}}}
			by[rec.Skill] = a
		}
		if rec.Status == ledger.StatusLost {
			a.row.Runs++
			a.row.Failures++
			if !a.lastSet {
				a.row.LastStatus = rec.Status
				a.row.LastRunID = rec.ID
				a.lastSet = true
			}
			continue
		}
		if rec.Status != ledger.StatusCompleted {
			if !a.lastSet {
				a.row.LastStatus = rec.Status
				a.row.LastRunID = rec.ID
				a.lastSet = true
			}
			continue
		}
		a.row.Runs++
		if u := rec.Usage; len(rec.AttemptLog) > 0 || rec.TotalCostUSD() > 0 || u.Prompt()+u.OutputTokens > 0 {
			a.metered++
			a.costSum += rec.TotalCostUSD()
			a.tokensSum += u.Prompt() + u.OutputTokens
		}
		ok := rec.SkillSuccess != nil && *rec.SkillSuccess && (rec.ScopeOK == nil || *rec.ScopeOK)
		if ok {
			a.row.Successes++
		} else if !ledger.IsPolicySkip(rec.Error) {
			a.row.Failures++
		}
		if rec.Score == nil && ok && containsFlag(rec.ScoreFlags, ledger.ScoreFlagQuiet) {
			a.row.QuietRuns++
		}
		if rec.Score != nil {
			a.scoreSum += *rec.Score
			a.row.ScoredRuns++
			if a.row.LastScore == 0 {
				a.row.LastScore = *rec.Score
			}
		}
		if !a.lastSet {
			a.row.LastStatus = rec.Status
			a.row.LastRunID = rec.ID
			a.lastSet = true
		}
	}
	var rows []Row
	for name, a := range by {
		if a.row.ScoredRuns > 0 {
			a.row.AvgScore = float64(a.scoreSum) / float64(a.row.ScoredRuns)
		} else {
			a.row.Unscored = true
		}
		if a.metered > 0 {
			a.row.AvgCostUSD = a.costSum / float64(a.metered)
			a.row.AvgTokens = a.tokensSum / a.metered
		}
		if e, ok := cron[name]; ok {
			a.row.ConsecutiveFails = e.ConsecutiveFails
		}
		if a.row.ConsecutiveFails >= 2 {
			a.row.Flags = append(a.row.Flags, "failing")
		}
		if a.row.ScoredRuns > 0 && a.row.AvgScore < 3 {
			a.row.Flags = append(a.row.Flags, "low_score")
		}
		if a.row.LastScore > 0 && a.row.LastScore < 3 && !containsFlag(a.row.Flags, "low_score") {
			a.row.Flags = append(a.row.Flags, "low_score")
		}
		if a.row.Runs == 0 {
			a.row.Flags = append(a.row.Flags, "no_completed_run")
		}
		rows = append(rows, a.row)
	}
	sort.Slice(rows, func(i, j int) bool {
		// Scored skills first: an unscored skill has no average to compare,
		// so it never lands at the bottom of the score order.
		if rows[i].Unscored != rows[j].Unscored {
			return !rows[i].Unscored
		}
		if rows[i].AvgScore != rows[j].AvgScore {
			return rows[i].AvgScore > rows[j].AvgScore
		}
		si, sj := rate(rows[i]), rate(rows[j])
		if si != sj {
			return si > sj
		}
		return rows[i].Skill < rows[j].Skill
	})
	for i := range rows {
		if !rows[i].Unscored {
			rows[i].Rank = i + 1
		}
	}
	return rows
}

// Split returns the ranked rows (in rank order) and the unscored ones.
func Split(rows []Row) (ranked, unscored []Row) {
	for _, r := range rows {
		if r.Unscored {
			unscored = append(unscored, r)
		} else {
			ranked = append(ranked, r)
		}
	}
	return ranked, unscored
}

func containsFlag(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func rate(r Row) float64 {
	if r.Runs == 0 {
		return 0
	}
	return float64(r.Successes) / float64(r.Runs)
}

// LastQuiet names the skills whose newest run with a say on the score gate (a
// scored run, or a quiet one the runner did not score) is a quiet success: a
// one-line all-clear with nothing to grade (ledger.ScoreFlagQuiet). The gate
// lets it pass like a good score, or a required skill that only ever reports
// all-clear (skill-health with no ranking yet) would hold its dependents back.
func LastQuiet(recs []*ledger.Record) map[string]bool {
	out := map[string]bool{}
	seen := map[string]bool{}
	for _, rec := range recs {
		if rec == nil || rec.Status != ledger.StatusCompleted || seen[rec.Skill] {
			continue
		}
		quiet := rec.Score == nil && rec.ScoreStatus == ledger.ScoreSkipped &&
			rec.SkillSuccess != nil && *rec.SkillSuccess && containsFlag(rec.ScoreFlags, ledger.ScoreFlagQuiet)
		if rec.Score == nil && !quiet {
			continue
		}
		seen[rec.Skill] = true
		if quiet {
			out[rec.Skill] = true
		}
	}
	return out
}

func LastScores(recs []*ledger.Record) map[string]int {
	out := map[string]int{}
	for _, rec := range recs {
		if rec == nil || rec.Status != ledger.StatusCompleted || rec.Score == nil {
			continue
		}
		if _, ok := out[rec.Skill]; ok {
			continue
		}
		out[rec.Skill] = *rec.Score
	}
	return out
}

func Dir(workspace string) string {
	return filepath.Join(workspace, "memory", "skill-health")
}

func Write(workspace string, rows []Row) error {
	dir := Dir(workspace)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		return err
	}
	if err := ledger.WriteFileAtomic(filepath.Join(dir, "ranking.json"), append(raw, '\n'), 0o644); err != nil {
		return err
	}
	return ledger.WriteFileAtomic(filepath.Join(dir, "ranking.md"), []byte(Markdown(rows)), 0o644)
}

func Markdown(rows []Row) string {
	var b strings.Builder
	b.WriteString("# Skill health\n\n")
	if len(rows) == 0 {
		b.WriteString("No completed runs yet.\n")
		return b.String()
	}
	ranked, unscored := Split(rows)
	if len(ranked) == 0 {
		b.WriteString("No scored runs yet.\n")
	} else {
		b.WriteString("| rank | skill | runs | ok | fail | avg | last | avg $ | avg tok | flags |\n")
		b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
		for _, r := range ranked {
			cost, tok := costTok(r)
			fmt.Fprintf(&b, "| %d | %s | %d | %d | %d | %.1f | %s | %s | %s | %s |\n",
				r.Rank, r.Skill, r.Runs, r.Successes, r.Failures, r.AvgScore, lastCell(r), cost, tok, flagsCell(r))
		}
	}
	if len(unscored) > 0 {
		b.WriteString("\n## Unscored\n\n")
		b.WriteString("No score in this window (quiet all-clear runs are not graded). Not ranked, and not a low score.\n\n")
		b.WriteString("| skill | runs | ok | fail | quiet | avg $ | avg tok | flags |\n")
		b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- |\n")
		for _, r := range unscored {
			cost, tok := costTok(r)
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %s | %s | %s |\n",
				r.Skill, r.Runs, r.Successes, r.Failures, r.QuietRuns, cost, tok, flagsCell(r))
		}
	}
	b.WriteByte('\n')
	return b.String()
}

func lastCell(r Row) string {
	if r.LastScore > 0 {
		return fmt.Sprintf("%d", r.LastScore)
	}
	return "-"
}

func costTok(r Row) (cost, tok string) {
	cost, tok = "-", "-"
	if r.AvgCostUSD > 0 {
		cost = fmt.Sprintf("$%.4f", r.AvgCostUSD)
	}
	if r.AvgTokens > 0 {
		tok = usage.FormatTokens(r.AvgTokens)
	}
	return cost, tok
}

func flagsCell(r Row) string {
	if len(r.Flags) > 0 {
		return strings.Join(r.Flags, ",")
	}
	return "-"
}

// Compute ranks the workspace's skills from its ledger without writing
// anything: the read for a caller that does not hold the run lock (a live run
// would see ranking.* change under it and be blamed for it).
func Compute(workspace string) ([]Row, error) {
	store := ledger.New(workspace)
	recs, err := store.List()
	if err != nil {
		return nil, err
	}
	cron, err := store.LoadCron()
	if err != nil {
		return nil, err
	}
	return Rank(recs, cron), nil
}

// Refresh is Compute that also writes memory/skill-health/ranking.*. The caller
// holds the workspace run lock.
func Refresh(workspace string) ([]Row, error) {
	rows, err := Compute(workspace)
	if err != nil {
		return nil, err
	}
	if err := Write(workspace, rows); err != nil {
		return rows, err
	}
	return rows, nil
}
