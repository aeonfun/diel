package statesync

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitsafe"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/outbound"
	"github.com/aeonfun/aeon-next/internal/providerpause"
	"github.com/aeonfun/aeon-next/internal/update"
)

// ConflictsDir holds the local side of every conflict the Resolver settled by
// keeping upstream: memory/conflicts/<UTC stamp>/<original path>, with a
// manifest at memory/conflicts/<UTC stamp>.json naming the files. A second
// batch in the same second gets <UTC stamp>-2 (then -3, ...).
const ConflictsDir = "memory/conflicts"

// Batch is one sync's conflicts the Resolver could not merge: upstream's
// version was kept and the local one saved under Dir.
type Batch struct {
	// Dir is the workspace-relative backup directory, ConflictsDir/<stamp>.
	Dir string `json:"dir"`
	// Paths are the conflicted files, workspace-relative.
	Paths []string `json:"paths"`
	At    string   `json:"at"`
}

// Manifest is the batch's record, workspace-relative.
func (b Batch) Manifest() string { return b.Dir + ".json" }

// Resolver settles every conflict a pull or push rebase hits, so a checkout
// never stays wedged on one. The derived rollups and engine records go through
// Resolve; any other JSON file is merged with MergeJSON; anything left (a
// non-JSON file, or JSON that does not parse) keeps the upstream version and
// saves the local one under ConflictsDir, committed with the rebase. One
// Resolver serves one sync, so every fallback across its rebase stops and push
// retries lands in one batch. In the rebase gitpub runs, stage 2 is upstream
// and stage 3 the local commit being replayed.
type Resolver struct {
	// Now stamps the batch; nil means time.Now.
	Now func() time.Time

	batch  Batch
	merged []string
	notes  []string
}

// Resolve is the gitpub.ConflictResolver.
func (r *Resolver) Resolve(workspace string, conflicted []string) error {
	var derived []string
	for _, p := range conflicted {
		rel := filepath.ToSlash(p)
		if isDerived(rel) {
			derived = append(derived, p)
			continue
		}
		stages, err := conflictStages(workspace, rel)
		if err != nil {
			return err
		}
		if outbound.IsRecordPath(rel) && stages[2] != nil && stages[3] != nil {
			// A disclosure decision is not merged key by key: a key merge
			// could keep one side's approval beside the other's decline.
			if merged, note, merr := outbound.MergeRecord(stages[2], stages[3]); merr == nil {
				if err := ledger.WriteFileAtomic(filepath.Join(workspace, filepath.FromSlash(rel)), merged, 0o644); err != nil {
					return err
				}
				r.merged = appendOnce(r.merged, rel)
				if note != "" {
					r.notes = appendOnce(r.notes, note)
				}
				continue
			}
		}
		if strings.HasSuffix(rel, ".json") && stages[2] != nil && stages[3] != nil {
			if merged, merr := MergeJSON(stages[1], stages[2], stages[3]); merr == nil {
				if err := ledger.WriteFileAtomic(filepath.Join(workspace, filepath.FromSlash(rel)), merged, 0o644); err != nil {
					return err
				}
				r.merged = appendOnce(r.merged, rel)
				continue
			}
		}
		if err := r.keepUpstream(workspace, rel, stages); err != nil {
			return fmt.Errorf("keep upstream %s: %w", rel, err)
		}
	}
	if len(derived) > 0 {
		return Resolve(workspace, derived)
	}
	return nil
}

// Batch returns the batch of files that fell back to upstream, if any.
func (r *Resolver) Batch() (Batch, bool) {
	return r.batch, len(r.batch.Paths) > 0
}

// Merged lists the JSON files merged key by key.
func (r *Resolver) Merged() []string { return r.merged }

// Notes are the merges the operator should hear about: an outbound draft
// approved on one machine and declined on the other.
func (r *Resolver) Notes() []string { return r.notes }

// keepUpstream resolves rel to upstream's side (or its deletion) and saves the
// local side, when there is one, under the batch directory.
func (r *Resolver) keepUpstream(workspace, rel string, stages [4][]byte) error {
	if r.batch.Dir == "" {
		now := time.Now
		if r.Now != nil {
			now = r.Now
		}
		t := now().UTC()
		r.batch.At = t.Format(time.RFC3339)
		// Another resolve in the same second (a pull then a push, or two
		// unpublished bundles) may have written a batch with this stamp: take
		// the next free <stamp>-N, so its backups and its alert stay its own.
		stamp := t.Format("20060102T150405Z")
		r.batch.Dir = path.Join(ConflictsDir, stamp)
		for n := 2; batchTaken(workspace, r.batch); n++ {
			r.batch.Dir = path.Join(ConflictsDir, fmt.Sprintf("%s-%d", stamp, n))
		}
	}
	if stages[3] != nil {
		bak := filepath.Join(workspace, filepath.FromSlash(path.Join(r.batch.Dir, rel)))
		if err := os.MkdirAll(filepath.Dir(bak), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(bak, stages[3], 0o644); err != nil {
			return err
		}
	}
	if stages[2] != nil {
		if err := git(workspace, "checkout", "--ours", "--", rel); err != nil {
			return err
		}
	} else if err := git(workspace, "rm", "-q", "-f", "--", rel); err != nil {
		return err
	}
	r.batch.Paths = appendOnce(r.batch.Paths, rel)
	raw, err := json.MarshalIndent(r.batch, "", "  ")
	if err != nil {
		return err
	}
	if err := ledger.WriteFileAtomic(filepath.Join(workspace, filepath.FromSlash(r.batch.Manifest())), append(raw, '\n'), 0o644); err != nil {
		return err
	}
	// The rebase stages tracked files only, so the new backup files are added
	// here. -f: a workspace may ignore memory/.
	return git(workspace, "add", "-f", "--", r.batch.Dir, r.batch.Manifest())
}

// batchTaken reports whether an earlier resolve already wrote batch b's
// directory or manifest.
func batchTaken(workspace string, b Batch) bool {
	for _, rel := range []string{b.Dir, b.Manifest()} {
		if _, err := os.Lstat(filepath.Join(workspace, filepath.FromSlash(rel))); err == nil {
			return true
		}
	}
	return false
}

// isDerived reports whether Resolve owns rel.
func isDerived(rel string) bool {
	switch rel {
	case cronRel, rankJSONRel, rankMDRel, providerpause.File, providerpause.AlertFile, config.GrantUsageFile, update.NoticeFile:
		return true
	}
	return strings.HasPrefix(rel, logsPrefix) && strings.HasSuffix(rel, ".md")
}

func appendOnce(list []string, s string) []string {
	for _, v := range list {
		if v == s {
			return list
		}
	}
	return append(list, s)
}

// git runs a git command in the workspace with hooks and fsmonitor off, as
// every engine-owned git call is (see gitpub.gitCommand).
func git(workspace string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := gitsafe.Command(ctx, args...)
	cmd.Dir = workspace
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return nil
}
