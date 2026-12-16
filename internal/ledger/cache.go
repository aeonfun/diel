package ledger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// One run lists the ledger many times (the idempotency check, the score gate,
// the spend cap, delegation, reconcile, the publish scan) and every listing
// used to read and decode every record. recordCache keeps each decoded record
// with the stat it was read at, per events dir, so a listing re-reads only the
// files that changed since. A Save renames a fresh file into place, so a new
// record always has a new inode; a file modified within racyWindow of being
// read is not kept, since a second write inside the filesystem's timestamp
// granularity could leave its size and times unchanged. Without a kernel
// change time to compare (changeTime) nothing is cached.
var recordCache = struct {
	sync.Mutex
	dirs map[string]map[string]cachedRecord
}{dirs: map[string]map[string]cachedRecord{}}

type cachedRecord struct {
	info os.FileInfo
	rec  *Record
}

const racyWindow = 2 * time.Second

// loadCached decodes the record file name in dir, from the cache when its stat
// is the one the cached copy was read at. It returns a copy the caller owns.
func loadCached(dir, name string, info os.FileInfo) (*Record, error) {
	recordCache.Lock()
	c, ok := recordCache.dirs[dir][name]
	recordCache.Unlock()
	if ok && sameStat(c.info, info) {
		return cloneRecord(c.rec), nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	if ct, ok := changeTime(info); ok && time.Since(ct) > racyWindow {
		recordCache.Lock()
		m := recordCache.dirs[dir]
		if m == nil {
			m = map[string]cachedRecord{}
			recordCache.dirs[dir] = m
		}
		m[name] = cachedRecord{info: info, rec: cloneRecord(&r)}
		recordCache.Unlock()
	}
	return &r, nil
}

// forgetMissing drops the cached records of dir whose files are gone, so the
// cache never outgrows the directory.
func forgetMissing(dir string, present map[string]bool) {
	recordCache.Lock()
	defer recordCache.Unlock()
	for name := range recordCache.dirs[dir] {
		if !present[name] {
			delete(recordCache.dirs[dir], name)
		}
	}
}

func sameStat(a, b os.FileInfo) bool {
	ca, ok1 := changeTime(a)
	cb, ok2 := changeTime(b)
	return ok1 && ok2 && ca.Equal(cb) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && a.Mode() == b.Mode() && os.SameFile(a, b)
}

// cloneRecord deep-copies r, so a caller that edits a listed record (and maybe
// never saves it) cannot change what the next listing returns.
func cloneRecord(r *Record) *Record {
	if r == nil {
		return nil
	}
	c := *r
	if r.EventInput != nil {
		e := *r.EventInput
		if r.EventInput.Issue != nil {
			issue := *r.EventInput.Issue
			issue.Labels = slices.Clone(issue.Labels)
			e.Issue = &issue
		}
		c.EventInput = &e
	}
	if r.Handoff != nil {
		h := *r.Handoff
		h.Payload = slices.Clone(h.Payload)
		c.Handoff = &h
	}
	if r.FollowUp != nil {
		f := *r.FollowUp
		c.FollowUp = &f
	}
	if r.AttemptLog != nil {
		c.AttemptLog = make([]Attempt, len(r.AttemptLog))
		for i, a := range r.AttemptLog {
			a.Usage = clonePtr(a.Usage)
			c.AttemptLog[i] = a
		}
	}
	c.SkillSuccess = clonePtr(r.SkillSuccess)
	c.ScopeOK = clonePtr(r.ScopeOK)
	c.Score = clonePtr(r.Score)
	c.ScoreFlags = slices.Clone(r.ScoreFlags)
	c.ScoreUsage = clonePtr(r.ScoreUsage)
	if r.Quota != nil {
		q := *r.Quota
		if q.Providers != nil {
			q.Providers = make(map[string]float64, len(r.Quota.Providers))
			for k, v := range r.Quota.Providers {
				q.Providers[k] = v
			}
		}
		c.Quota = &q
	}
	c.ScopeViolations = slices.Clone(r.ScopeViolations)
	c.ToolCalls = slices.Clone(r.ToolCalls)
	c.StrippedCaps = slices.Clone(r.StrippedCaps)
	c.WithheldSecrets = slices.Clone(r.WithheldSecrets)
	c.OutboundAttempts = slices.Clone(r.OutboundAttempts)
	c.ScrubbedFiles = slices.Clone(r.ScrubbedFiles)
	c.Reaction = clonePtr(r.Reaction)
	c.Approval = clonePtr(r.Approval)
	c.VariantAScore = clonePtr(r.VariantAScore)
	c.VariantBScore = clonePtr(r.VariantBScore)
	c.ScheduledAt = clonePtr(r.ScheduledAt)
	c.Deadline = clonePtr(r.Deadline)
	c.CompletedAt = clonePtr(r.CompletedAt)
	c.NestedRuns = slices.Clone(r.NestedRuns)
	return &c
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
