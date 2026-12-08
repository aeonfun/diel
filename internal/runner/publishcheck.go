package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/providerpause"
	"github.com/aeonfun/aeon-next/internal/scope"
	"github.com/aeonfun/aeon-next/internal/skill"
	"github.com/aeonfun/aeon-next/internal/update"
)

// A process omp leaves behind can keep writing after omp exits. The reaper
// kills every process group the tracker saw omp's tree make (see omp's
// groupTracker), but it samples the tree every 0.5 to 2 seconds, so a job
// that detaches into a new session and orphans itself between two samples is
// never seen, and no portable API finds it once it is reparented. Killing
// cannot close that gap, so the publish step checks the result instead: the
// content it is about to commit must still be what the scope check accepted.
// A write that landed after the check skipped the scope revert, the secret
// scrub and the scorer, so it is never published.

// verifiedPublishPaths are the committed paths a skill writes and the engine
// does not touch between the scope check and the commit. The engine's own
// bookkeeping (the ledger record, logs, outbox, threads, health, proposals,
// counters) is committed too but rewritten in that window, so it is not
// compared; publishIgnore covers it wherever it appears.
func verifiedPublishPaths(cfg *config.File, sk *skill.Skill) []string {
	paths := []string{
		"memory/skills/" + sk.Name,
		"memory/" + sk.Name,
		"output/" + sk.Name,
		"memory/MEMORY.md",
		"memory/topics",
		"memory/candidates",
	}
	for _, p := range cleanRelPaths(cfg.Skill(sk.Name).Permissions.Write) {
		paths = append(paths, filepath.ToSlash(p))
	}
	return paths
}

// engineBookkeeping are the committed paths the engine itself writes after
// the scope check.
var engineBookkeeping = []string{
	"memory/events", "memory/logs", "memory/cron-state.json", "memory/outbox",
	"memory/threads", "memory/skill-health", "memory/proposals",
	"memory/grant-usage.json", "memory/intentions", "memory/next-wake.json", ImproveInboxDir,
	"memory/monolith", "memory/computer-use", "memory/dedupe", providerpause.File,
	providerpause.AlertFile, update.NoticeFile,
}

// publishIgnore reports the paths the engine legitimately writes between the
// scope check and the commit: its bookkeeping, the run's output files
// (latest.md and every <run id>* result, variant or score file), and the
// source mutations restorePreMutation puts back.
func publishIgnore(skillName, runID string, muts []mutationFile) func(string) bool {
	restored := map[string]bool{}
	for _, m := range muts {
		restored[filepath.ToSlash(m.Path)] = true
	}
	out := "output/" + skillName + "/"
	return func(p string) bool {
		for _, b := range engineBookkeeping {
			if p == b || strings.HasPrefix(p, b+"/") {
				return true
			}
		}
		if name, ok := strings.CutPrefix(p, out); ok && (name == "latest.md" || strings.HasPrefix(name, runID)) {
			return true
		}
		return restored[p]
	}
}

// scrubbedFile is one file scrubFiles rewrote, with the sha256 of its content
// before and after (the form scope.Snapshot records).
type scrubbedFile struct {
	Path, From, To string
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// acceptScrubbed records the engine's own scrub in settled: a file whose
// settled content is what scrubFiles read is expected to hold what it wrote.
// A file that already differed when it was scrubbed keeps its settled hash,
// so the later write is still caught.
func acceptScrubbed(settled scope.Snapshot, scrubbed []scrubbedFile) {
	for _, s := range scrubbed {
		if scope.ContentSum(settled[s.Path]) == s.From {
			settled[s.Path] = scope.WithContent(settled[s.Path], s.To)
		}
	}
}

// checkPublishSettled re-snapshots the verified publish paths and returns the
// entries that changed since the scope check settled the workspace. Each one
// is put back as it was before the run (its current bytes kept in the run's
// quarantine), and returned as a "changed-after-scope:<path>" violation.
func checkPublishSettled(workspace string, paths []string, settled scope.Snapshot, ignore func(string) bool, before scope.Snapshot, backup *scope.Backup, quarantine string, redact func([]byte) []byte) ([]string, error) {
	now, err := scope.TakeUnder(workspace, paths)
	if err != nil {
		return nil, fmt.Errorf("re-check publish set: %w", err)
	}
	drift := scope.Drift(settled, now, paths, ignore)
	if len(drift) == 0 {
		return nil, nil
	}
	// Revert each drifted path to its pre-run state: restored when the run
	// started with it, removed when it did not.
	undo := make([]scope.Change, 0, len(drift))
	viol := make([]string, 0, len(drift))
	for _, c := range drift {
		kind := "added"
		if _, ok := before[c.Path]; ok {
			kind = "modified"
		}
		undo = append(undo, scope.Change{Path: c.Path, Kind: kind})
		viol = append(viol, "changed-after-scope:"+c.Path)
	}
	sort.Strings(viol)
	err = scope.RevertWithOptions(workspace, backup, before, undo, scope.RevertOptions{Quarantine: quarantine, Redact: redact})
	return viol, err
}
