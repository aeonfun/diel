package runner

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// runDirKeep is how long a run's private dir (.aeon/<run-id>/: the omp
// stream, overlay, turns, checkpoints, quarantined reverts) is kept. Its trace
// is exported within hours (the export retries for 72 h) and Actions keeps a
// run's uploaded copy for 14 days, so nothing reads an older one.
const runDirKeep = 14 * 24 * time.Hour

// pruneRunDirs removes run dirs older than runDirKeep. A dir is kept while its
// run may still need it: the record is not terminal, is partial (resume reads
// its checkpoint) or still waits to publish. A dir whose record is gone is
// removed by age alone. Only real directories named like a run id are touched.
// It returns how many it removed.
func pruneRunDirs(workspace string, store *ledger.Store, now time.Time) int {
	dir := filepath.Join(workspace, ".aeon")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents {
		name := e.Name()
		if !e.IsDir() {
			continue
		}
		if _, ok := ledger.SkillFromID(name); !ok {
			continue
		}
		stamp, _, _ := strings.Cut(strings.TrimPrefix(name, "run_"), "_")
		started, err := time.Parse("20060102T150405Z", stamp)
		if err != nil || now.Sub(started) < runDirKeep {
			continue
		}
		if info, err := e.Info(); err != nil || now.Sub(info.ModTime()) < runDirKeep {
			continue // touched lately (fetched, resumed)
		}
		if rec, err := store.Load(name); err == nil && keepRunDir(rec) {
			continue
		}
		if os.RemoveAll(filepath.Join(dir, name)) == nil {
			n++
		}
	}
	return n
}

func keepRunDir(rec *ledger.Record) bool {
	switch rec.Status {
	case ledger.StatusCompleted, ledger.StatusLost:
		return rec.Publish == ledger.PublishPending
	}
	return true
}
