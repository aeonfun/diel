// Package statesync resolves the git conflicts a bidirectional sync hits on the
// derived rollup files and the engine-owned provider pause and grant usage
// records. When a local
// run and an Actions run advance from the same base, their per-run event files
// merge cleanly (distinct files), but the rollups every run rewrites -
// cron-state, the skill-health ranking, the daily log - collide. These are all
// projections of the immutable event ledger, so the right resolution is to
// regenerate them from the merged ledger rather than three-way-merge them. The
// provider pause record is not derived from the ledger, but two writers each
// pausing a provider is not a real conflict either, so the two sides are merged
// entry by entry. The grant usage record is a set of daily counters both
// writers add to, so the merge adds both sides' increments over the common base.
// Resolver (fallback.go) wraps Resolve with a merge for any other JSON state
// file and a keep-upstream fallback for everything else, and is what the engine
// wires into gitpub.PushResolving and PullResolving, so `aeon sync`,
// `pull` and the publish path converge without a manual conflict fix.
package statesync

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitsafe"
	"github.com/aeonfun/aeon-next/internal/health"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/providerpause"
	"github.com/aeonfun/aeon-next/internal/update"
)

// Workspace-relative rollup paths this resolver owns. Everything else is a real
// content conflict that must not be auto-resolved.
const (
	cronRel     = "memory/cron-state.json"
	rankJSONRel = "memory/skill-health/ranking.json"
	rankMDRel   = "memory/skill-health/ranking.md"
	logsPrefix  = "memory/logs/"
)

// Resolve regenerates the conflicted derived rollups from the event ledger so a
// rebase can continue. cron-state and the ranking are rebuilt from the merged
// ledger (both, whenever either conflicts, since the ranking derives from cron);
// the append-only daily logs are union-merged (dedup by run_id); the provider
// pause record and its alert record are merged from the two conflict stages
// (see providerpause.Merge and MergeAlerts);
// the grant usage counters are merged from the base and both conflict stages
// (see config.MergeDailyUsage). It touches ONLY these known paths: any other conflicted path is a genuine
// content conflict, so Resolve returns an error and the caller aborts the rebase rather
// than silently dropping a side.
func Resolve(workspace string, conflicted []string) error {
	needState, needPause, needAlerts, needUsage, needNotice := false, false, false, false, false
	var logs []string
	for _, p := range conflicted {
		rel := filepath.ToSlash(p)
		switch {
		case rel == cronRel, rel == rankJSONRel, rel == rankMDRel:
			needState = true
		case rel == providerpause.File:
			needPause = true
		case rel == providerpause.AlertFile:
			needAlerts = true
		case rel == config.GrantUsageFile:
			needUsage = true
		case rel == update.NoticeFile:
			needNotice = true
		case strings.HasPrefix(rel, logsPrefix) && strings.HasSuffix(rel, ".md"):
			logs = append(logs, filepath.FromSlash(rel))
		default:
			return fmt.Errorf("unresolvable conflict in %s (not a derived rollup)", rel)
		}
	}
	if needState {
		// Rebuild cron first, then the ranking that derives from it, both from the
		// now-merged ledger - so the two stay consistent regardless of which one
		// git happened to flag as conflicted.
		if err := ledger.New(workspace).RebuildCron(); err != nil {
			return fmt.Errorf("rebuild cron-state: %w", err)
		}
		if _, err := health.Refresh(workspace); err != nil {
			return fmt.Errorf("rebuild ranking: %w", err)
		}
	}
	if needPause {
		if err := mergePause(workspace); err != nil {
			return fmt.Errorf("merge %s: %w", providerpause.File, err)
		}
	}
	if needAlerts {
		if err := mergeAlerts(workspace); err != nil {
			return fmt.Errorf("merge %s: %w", providerpause.AlertFile, err)
		}
	}
	if needUsage {
		if err := mergeUsage(workspace); err != nil {
			return fmt.Errorf("merge %s: %w", config.GrantUsageFile, err)
		}
	}
	if needNotice {
		stages, err := conflictStages(workspace, update.NoticeFile)
		if err != nil {
			return err
		}
		if err := update.MergeNotice(workspace, stages[2], stages[3]); err != nil {
			return fmt.Errorf("merge %s: %w", update.NoticeFile, err)
		}
	}
	for _, lp := range logs {
		if err := unionLog(workspace, lp); err != nil {
			return fmt.Errorf("union log %s: %w", lp, err)
		}
	}
	return nil
}

// unionLog rewrites a conflicted daily-log file as the union of both sides. The
// log is append-only human text ("### <skill>" blocks: the engine's marked entry
// per run, and the notes a skill writes, which often carry no run_id), so the
// correct merge is every unique block, not a three-way text merge. The sides
// are read whole from the index stages: git moves lines the two sides share
// (a heading, "- status: failed") out of the conflict hunk, so the marked file
// cannot be split back into its blocks. Blocks are matched by key (the engine's
// entry by run_id, any other block by its text) and each key keeps as many
// copies as the side holding more of it, so a copy one side added is not lost
// to one the other side already had. A block in the merge base that one side
// no longer holds was edited or removed there, so that change wins and the
// stale copy is dropped. The result is our order, then theirs.
func unionLog(workspace, rel string) error {
	path := filepath.Join(workspace, rel)
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var sides [][]byte
	var base []byte
	// Stage sides are each a log of their own, so a block repeated within one is
	// kept; the single marker-stripped copy holds both sides and is deduped whole.
	dedupWithinSide := false
	if stages, err := conflictStages(workspace, filepath.ToSlash(rel)); err == nil && (stages[2] != nil || stages[3] != nil) {
		sides = [][]byte{stages[2], stages[3]}
		base = stages[1]
	} else {
		// No index stages (a file conflicted outside git): fall back to the
		// working copy with the markers dropped, keeping both sides' lines.
		var kept []string
		for _, ln := range strings.Split(string(raw), "\n") {
			t := strings.TrimSpace(ln)
			if strings.HasPrefix(t, "<<<<<<<") || strings.HasPrefix(t, "=======") ||
				strings.HasPrefix(t, ">>>>>>>") || strings.HasPrefix(t, "|||||||") {
				continue
			}
			kept = append(kept, ln)
		}
		sides = [][]byte{[]byte(strings.Join(kept, "\n"))}
		dedupWithinSide = true
	}

	countKeys := func(blocks [][]string) map[string]int {
		n := map[string]int{}
		for _, lines := range blocks {
			n[logBlockKey(lines)]++
		}
		return n
	}
	var head []string
	sideBlocks := make([][][]string, len(sides))
	counts := make([]map[string]int, len(sides))
	for i, side := range sides {
		pre, blocks := splitLogBlocks(string(side))
		if head == nil && len(pre) > 0 {
			head = pre
		}
		sideBlocks[i], counts[i] = blocks, countKeys(blocks)
	}
	_, baseBlocks := splitLogBlocks(string(base))
	baseCount := countKeys(baseBlocks)
	// want is how many copies of a key the merge keeps: the most either side
	// holds, or, when a side dropped below the base count (it edited or removed
	// the block), the fewest.
	want := func(key string) int {
		if dedupWithinSide {
			return 1
		}
		ours, theirs := counts[0][key], counts[1][key]
		if b := baseCount[key]; b > 0 && min(ours, theirs) < b {
			return min(ours, theirs)
		}
		return max(ours, theirs)
	}
	kept := map[string]int{}
	var uniq [][]string
	for _, blocks := range sideBlocks {
		for _, lines := range blocks {
			key := logBlockKey(lines)
			if kept[key] >= want(key) {
				continue
			}
			kept[key]++
			uniq = append(uniq, lines)
		}
	}

	var b strings.Builder
	if len(head) > 0 {
		b.WriteString(strings.Join(head, "\n"))
		b.WriteByte('\n')
	}
	// A blank line goes between blocks, and before the first one only when
	// there is a head or our side opened with one (an engine entry first).
	lead := len(head) > 0 || strings.HasPrefix(string(sides[0]), "\n")
	for i, blk := range uniq {
		if i > 0 || lead {
			b.WriteByte('\n')
		}
		b.WriteString(strings.Join(blk, "\n"))
		b.WriteByte('\n')
	}
	return ledger.WriteFileAtomic(path, []byte(b.String()), 0o644)
}

// splitLogBlocks splits a daily log at each "### " heading. pre is what comes
// before the first heading (a title, say), trailing blank lines trimmed off
// both it and every block.
func splitLogBlocks(s string) (pre []string, blocks [][]string) {
	trim := func(l []string) []string {
		for len(l) > 0 && strings.TrimSpace(l[len(l)-1]) == "" {
			l = l[:len(l)-1]
		}
		return l
	}
	for _, ln := range strings.Split(s, "\n") {
		if strings.HasPrefix(ln, "### ") {
			blocks = append(blocks, nil)
		}
		if len(blocks) == 0 {
			pre = append(pre, ln)
			continue
		}
		blocks[len(blocks)-1] = append(blocks[len(blocks)-1], ln)
	}
	for i := range blocks {
		blocks[i] = trim(blocks[i])
	}
	return trim(pre), blocks
}

// logBlockKey identifies a log block across the two sides: the run_id for the
// engine's marked entry, the block's text for anything else. A skill can write
// several blocks under one run_id (one per repo scanned), so the run_id alone
// does not tell them apart.
func logBlockKey(lines []string) string {
	if strings.Contains(lines[0], ledger.EngineLogMarker) {
		for _, ln := range lines {
			if id := strings.TrimSpace(strings.TrimPrefix(ln, "- run_id:")); id != ln && id != "" {
				return "run " + id + " engine"
			}
		}
	}
	var t []string
	for _, ln := range lines {
		t = append(t, strings.TrimRight(ln, " \t"))
	}
	return "text " + strings.Join(t, "\n")
}

// mergePause rewrites the conflicted provider pause record as the merge of the
// two sides git left in the index. The working-tree copy holds conflict markers
// and is not JSON, so the sides are read from stages 2 and 3 instead; a stage
// that is absent (one side deleted the record) counts as an empty record.
func mergePause(workspace string) error {
	stages, err := conflictStages(workspace, providerpause.File)
	if err != nil {
		return err
	}
	if stages[2] == nil && stages[3] == nil {
		return fmt.Errorf("no conflict stages in the index")
	}
	return providerpause.Merge(workspace, stages[2], stages[3], time.Now())
}

// mergeAlerts rewrites the conflicted provider alert record as the union of the
// two sides, read from the stages for the same reason as mergePause.
func mergeAlerts(workspace string) error {
	stages, err := conflictStages(workspace, providerpause.AlertFile)
	if err != nil {
		return err
	}
	if stages[2] == nil && stages[3] == nil {
		return fmt.Errorf("no conflict stages in the index")
	}
	return providerpause.MergeAlerts(workspace, stages[2], stages[3])
}

// mergeUsage rewrites the conflicted grant usage counters as the merge of the
// sides git left in the index, read from the stages for the same reason as
// mergePause. The merge is symmetric, so it does not matter which side is
// which: in the rebase PushResolving runs, stage 2 is the upstream and stage 3
// the local commit being replayed, and stage 1 is that commit's parent, so each
// side's increment over it is exactly what that side added. A stage that is
// absent counts as an empty record (stage 1 is absent when both sides created
// the file).
func mergeUsage(workspace string) error {
	stages, err := conflictStages(workspace, config.GrantUsageFile)
	if err != nil {
		return err
	}
	if stages[2] == nil && stages[3] == nil {
		return fmt.Errorf("no conflict stages in the index")
	}
	return config.MergeDailyUsage(workspace, stages[1], stages[2], stages[3])
}

// conflictStages returns the content of each unmerged index stage of rel
// (1 base, 2 ours, 3 theirs), nil for a stage that is absent.
func conflictStages(workspace, rel string) ([4][]byte, error) {
	var stages [4][]byte
	cmd := exec.Command("git", gitsafe.With("ls-files", "-u", "--", rel)...)
	cmd.Dir = workspace
	o, err := cmd.Output()
	if err != nil {
		return stages, fmt.Errorf("git ls-files -u: %w", err)
	}
	for _, ln := range strings.Split(string(o), "\n") {
		// "<mode> <object> <stage>\t<path>"
		meta, _, ok := strings.Cut(ln, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 || len(f[2]) != 1 || f[2][0] < '1' || f[2][0] > '3' {
			continue
		}
		show := exec.Command("git", gitsafe.With("cat-file", "blob", f[1])...)
		show.Dir = workspace
		blob, err := show.Output()
		if err != nil {
			return stages, fmt.Errorf("git cat-file %s: %w", f[1], err)
		}
		stages[f[2][0]-'0'] = blob
	}
	return stages, nil
}
