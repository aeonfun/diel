package ledger

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// ArchiveAfter is how old a settled run record must be before Compact moves it
// out of the hot ledger. Every engine gate reads a much shorter window (the
// daily spend cap, the 72 h trace export, the 7 day idle check, the 30 day
// ingest record), and Compact keeps each skill's newest records of every kind
// the gates look up, so archiving changes no decision.
const ArchiveAfter = 90 * 24 * time.Hour

// ArchiveDir holds the records Compact moved out of memory/events, one
// directory per month of the run id's timestamp. List and every gate read only
// the hot ledger; Load, ListAll and RebuildCron read the archive too.
func (s *Store) ArchiveDir() string { return filepath.Join(s.EventsDir(), "archive") }

// archivePath is where id lives once archived: archive/<YYYY-MM>/<id>.json.
// The month comes from the id, so the file is found without a scan; an id
// NewID did not make goes under archive/other.
func (s *Store) archivePath(id string) string {
	month := "other"
	if rest, ok := strings.CutPrefix(id, "run_"); ok && len(rest) >= 6 {
		if t, err := time.Parse("200601", rest[:6]); err == nil {
			month = t.Format("2006-01")
		}
	}
	return filepath.Join(s.ArchiveDir(), month, id+".json")
}

// ListAll is List plus every archived record, newest first: the full history,
// for the cron rebuild and reports that look back further than ArchiveAfter.
func (s *Store) ListAll() ([]*Record, []BadRecord, error) {
	recs, bad, err := s.ListWithErrors()
	if err != nil {
		return nil, nil, err
	}
	months, err := os.ReadDir(s.ArchiveDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, err
	}
	for _, m := range months {
		if !m.IsDir() {
			continue
		}
		r, b, err := listDir(filepath.Join(s.ArchiveDir(), m.Name()))
		if err != nil {
			return nil, nil, err
		}
		recs = append(recs, r...)
		bad = append(bad, b...)
	}
	sort.SliceStable(recs, func(i, j int) bool { return recs[i].CreatedAt.After(recs[j].CreatedAt) })
	return recs, bad, nil
}

// Compact moves settled records older than keep (ArchiveAfter when keep <= 0)
// into ArchiveDir and returns how many it moved. A record stays hot while
// anything can still change it or a gate can still read it: it is not
// terminal, or partial (an operator resolves it), its publish, notify, score
// or approval is pending, or it is its skill's newest run, newest successful
// run or newest graded run (the score gate, the idle check and the follow-up
// rules read those however old they are). The move is a rename of the same
// bytes, so two checkouts that both compact the same record merge cleanly.
func (s *Store) Compact(now time.Time, keep time.Duration) (int, error) {
	if keep <= 0 {
		keep = ArchiveAfter
	}
	recs, _, err := s.ListWithErrors()
	if err != nil {
		return 0, err
	}
	pinned := map[string]bool{}
	newest := map[string]bool{}
	pin := func(kind string, r *Record) {
		if k := kind + "\x00" + r.Skill; !newest[k] {
			newest[k] = true
			pinned[r.ID] = true
		}
	}
	for _, r := range recs { // newest first
		pin("any", r)
		if r.SkillSuccess != nil && *r.SkillSuccess {
			pin("success", r)
		}
		if r.Status == StatusCompleted && (r.Score != nil || slices.Contains(r.ScoreFlags, ScoreFlagQuiet)) {
			pin("scored", r)
		}
	}
	moved := 0
	for _, r := range recs {
		if pinned[r.ID] || !archivable(r, now, keep) {
			continue
		}
		dst := s.archivePath(r.ID)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return moved, err
		}
		if err := os.Rename(s.Path(r.ID), dst); err != nil {
			return moved, err
		}
		moved++
	}
	return moved, nil
}

func archivable(r *Record, now time.Time, keep time.Duration) bool {
	stamp := r.CreatedAt
	if r.CompletedAt != nil && r.CompletedAt.After(stamp) {
		stamp = *r.CompletedAt
	}
	if r.UpdatedAt.After(stamp) {
		stamp = r.UpdatedAt
	}
	if now.Sub(stamp) < keep {
		return false
	}
	switch r.Status {
	case StatusCompleted, StatusLost:
	default:
		return false
	}
	if r.Publish == PublishPending || r.Notify == NotifyPending || r.Notify == NotifyPartial || r.ScoreStatus == ScorePending {
		return false
	}
	return r.Approval == nil || r.Approval.State != ApprovalPending
}
