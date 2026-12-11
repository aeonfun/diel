package ledger

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ClaimStale bounds how long a slot claim is trusted before it is treated as an
// abandoned crash and reclaimed. It is well above any real dispatch window (a run
// saves its dispatched record in milliseconds), so a claim older than this can
// only belong to a process that died between claiming and recording.
const ClaimStale = 5 * time.Minute

// ClaimSlot atomically claims an idempotency key (a skill plus its scheduled
// slot, §11 Phase A). It exists to kill the concurrent-resume race: the
// ByIdempotency check is a read, so two dispatches for the same slot can both
// read "no twin" in the window before either has written its record, and both
// proceed. A compare-and-set claim closes that window - the marker is created
// with O_EXCL, so exactly one caller wins and any concurrent caller gets
// claimed=false and must defer.
//
// The durable dedup is still the committed ledger (the idempotency key on the
// record); this is the fine-grained guard for the write window on one host.
// release removes the marker; callers defer it. A claim older than ClaimStale is
// reclaimed so a crash between claim and record cannot wedge the slot forever.
func (s *Store) ClaimSlot(key string, now time.Time, ttl time.Duration) (release func(), claimed bool, err error) {
	if key == "" {
		return func() {}, true, nil
	}
	if ttl <= 0 {
		ttl = ClaimStale
	}
	dir := filepath.Join(s.Root, ".diel", "claims")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, false, err
	}
	sum := sha256.Sum256([]byte(key))
	path := filepath.Join(dir, hex.EncodeToString(sum[:])+".claim")

	try := func() (bool, error) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			fmt.Fprintf(f, "key=%s\npid=%d\nclaimed=%s\n", key, os.Getpid(), now.UTC().Format(time.RFC3339))
			_ = f.Close()
			return true, nil
		}
		if os.IsExist(err) {
			return false, nil
		}
		return false, err
	}

	ok, err := try()
	if err != nil {
		return nil, false, err
	}
	if !ok {
		// A claim exists. Reclaim it only if it is stale (a crashed holder), then
		// retry once; otherwise a live dispatch owns the slot. Staleness is judged
		// against the timestamp recorded inside the claim (the same logical clock
		// the caller passes), falling back to the file mtime.
		if now.Sub(claimAge(path)) > ttl {
			_ = os.Remove(path)
			if ok, err = try(); err != nil {
				return nil, false, err
			}
		}
	}
	if !ok {
		return nil, false, nil
	}
	return func() { _ = os.Remove(path) }, true, nil
}

// claimAge returns the time a claim was taken, read from its recorded "claimed="
// line so staleness uses the same clock the caller passes. It falls back to the
// file mtime, and to the zero time (treated as infinitely old) if neither is
// available, so a corrupt claim is reclaimed rather than wedging the slot.
func claimAge(path string) time.Time {
	if raw, err := os.ReadFile(path); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "claimed="); ok {
				if t, perr := time.Parse(time.RFC3339, strings.TrimSpace(v)); perr == nil {
					return t
				}
			}
		}
	}
	if st, err := os.Stat(path); err == nil {
		return st.ModTime()
	}
	return time.Time{}
}
