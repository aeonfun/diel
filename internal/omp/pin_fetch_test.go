package omp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// fakeRelease serves a fake omp asset the way GitHub does: the release address
// redirects to a signed address that only works for the redirect that issued
// it, so a client that reuses an old signed address on retry gets a 403.
type fakeRelease struct {
	asset []byte

	mu      sync.Mutex
	sig     int
	ranges  []string
	cutAt   int  // when > 0, the next blob response dies after this many bytes
	stallAt int  // when > 0, blob responses stop sending after this many bytes
	noRange bool // ignore Range and always send the whole file

	release chan struct{}
}

func newFakeRelease(t *testing.T, asset []byte) (*fakeRelease, *httptest.Server) {
	t.Helper()
	f := &fakeRelease{asset: asset, release: make(chan struct{})}
	srv := httptest.NewServer(f)
	t.Cleanup(func() {
		close(f.release)
		srv.Close()
	})
	sum := sha256.Sum256(asset)
	key := platformKey()
	old, had := pinnedSums[key]
	pinnedSums[key] = hex.EncodeToString(sum[:])
	oldBase, oldIdle, oldBackoff, oldAttempts := downloadBase, fetchIdleTimeout, fetchBackoff, fetchAttempts
	oldPoll, oldStall := fetchLockPoll, fetchLockStall
	fetchLockPoll = 5 * time.Millisecond
	downloadBase = srv.URL + "/download/"
	fetchIdleTimeout = 300 * time.Millisecond
	fetchBackoff = 10 * time.Millisecond
	fetchAttempts = 3
	t.Cleanup(func() {
		if had {
			pinnedSums[key] = old
		} else {
			delete(pinnedSums, key)
		}
		downloadBase, fetchIdleTimeout, fetchBackoff, fetchAttempts = oldBase, oldIdle, oldBackoff, oldAttempts
		fetchLockPoll, fetchLockStall = oldPoll, oldStall
	})
	isolateOMPResolution(t)
	return f, srv
}

func (f *fakeRelease) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(r.URL.Path, "/download/") {
		f.sig++
		http.Redirect(w, r, "/blob?sig="+strconv.Itoa(f.sig), http.StatusFound)
		return
	}
	if r.URL.Path != "/blob" || r.URL.Query().Get("sig") != strconv.Itoa(f.sig) {
		http.Error(w, "signature expired", http.StatusForbidden)
		return
	}
	f.sig++ // single use, like an expiring signed address
	f.ranges = append(f.ranges, r.Header.Get("Range"))
	if f.noRange {
		r.Header.Del("Range")
	}
	cutAt, stallAt := f.cutAt, f.stallAt
	f.cutAt = 0
	f.mu.Unlock()
	defer f.mu.Lock()

	tw := &throttledWriter{w: w, cutAt: cutAt, stallAt: stallAt, ctx: r, release: f.release}
	http.ServeContent(tw, r, "omp", time.Time{}, bytes.NewReader(f.asset))
}

func (f *fakeRelease) seenRanges() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ranges...)
}

// throttledWriter sends the body in small paced chunks, and can drop the
// connection or go silent partway through.
type throttledWriter struct {
	w       http.ResponseWriter
	written int
	cutAt   int
	stallAt int
	ctx     *http.Request
	release chan struct{}
}

func (t *throttledWriter) Header() http.Header { return t.w.Header() }
func (t *throttledWriter) WriteHeader(c int)   { t.w.WriteHeader(c) }

func (t *throttledWriter) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		chunk := min(len(p), 4096)
		for _, limit := range []int{t.cutAt, t.stallAt} {
			if limit > 0 && t.written < limit && t.written+chunk > limit {
				chunk = limit - t.written
			}
		}
		m, err := t.w.Write(p[:chunk])
		n += m
		t.written += m
		p = p[m:]
		if err != nil {
			return n, err
		}
		t.w.(http.Flusher).Flush()
		if t.cutAt > 0 && t.written >= t.cutAt {
			panic(http.ErrAbortHandler) // drops the connection mid-body
		}
		if t.stallAt > 0 && t.written >= t.stallAt {
			select {
			case <-t.ctx.Context().Done():
			case <-t.release:
			}
			panic(http.ErrAbortHandler)
		}
		time.Sleep(time.Millisecond)
	}
	return n, nil
}

func fakeAsset() []byte {
	b := make([]byte, 256<<10)
	for i := range b {
		b[i] = byte(i * 7)
	}
	return b
}

func cachePaths(t *testing.T) (final, part string) {
	t.Helper()
	dir, err := CacheDir(PinnedVersion)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "omp"), filepath.Join(dir, "omp.part")
}

// A connection cut partway through must not throw the download away: the next
// attempt asks for the rest with a Range request against a fresh redirect, and
// the result is the verified binary with no .part left behind (#548).
func TestFetchResumesAfterConnectionCut(t *testing.T) {
	asset := fakeAsset()
	f, _ := newFakeRelease(t, asset)
	f.cutAt = 100 << 10

	path, err := fetchPinned(nil)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, asset) {
		t.Fatalf("installed %d bytes, not the asset (%d bytes)", len(got), len(asset))
	}
	ranges := f.seenRanges()
	if len(ranges) != 2 || ranges[0] != "" || ranges[1] != "bytes=102400-" {
		t.Errorf("requests saw Range headers %q, want [\"\" \"bytes=102400-\"]", ranges)
	}
	_, part := cachePaths(t)
	if _, err := os.Stat(part); !os.IsNotExist(err) {
		t.Errorf(".part still present after a successful fetch: %v", err)
	}
}

// A server that stops sending is cut by the idle timeout, not by a whole-request
// deadline. The bytes already received are kept, the error says how to get out,
// and the next setup resumes from where it stopped.
func TestFetchStallKeepsPartAndNextCallResumes(t *testing.T) {
	asset := fakeAsset()
	f, _ := newFakeRelease(t, asset)
	f.stallAt = 64 << 10
	fetchAttempts = 1

	_, err := fetchPinned(nil)
	if err == nil {
		t.Fatal("fetch against a stalled server succeeded")
	}
	msg := err.Error()
	for _, want := range []string{"no data received", assetURL(PinnedVersion), pinnedSums[platformKey()], PathEnv} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not mention %q", msg, want)
		}
	}
	final, part := cachePaths(t)
	st, err := os.Stat(part)
	if err != nil {
		t.Fatalf(".part was not kept after a stall: %v", err)
	}
	if st.Size() != 64<<10 {
		t.Errorf(".part holds %d bytes, want %d", st.Size(), 64<<10)
	}
	if _, err := os.Stat(final); !os.IsNotExist(err) {
		t.Errorf("binary installed after a failed fetch: %v", err)
	}

	f.mu.Lock()
	f.stallAt = 0
	f.mu.Unlock()
	var last, total int64
	path, err := fetchPinned(func(d, tot int64) { last, total = d, tot })
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, asset) {
		t.Fatal("resumed binary is not the asset")
	}
	ranges := f.seenRanges()
	if r := ranges[len(ranges)-1]; r != "bytes=65536-" {
		t.Errorf("second setup sent Range %q, want bytes=65536-", r)
	}
	if last != int64(len(asset)) || total != int64(len(asset)) {
		t.Errorf("progress ended at %d of %d, want %d of %d", last, total, len(asset), len(asset))
	}
}

// A server that ignores Range sends the whole file with 200; the stale part is
// replaced, not appended to.
func TestFetchRestartsWhenRangeIgnored(t *testing.T) {
	asset := fakeAsset()
	f, _ := newFakeRelease(t, asset)
	f.noRange = true
	_, part := cachePaths(t)
	if err := os.MkdirAll(filepath.Dir(part), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part, asset[:1000], 0o644); err != nil {
		t.Fatal(err)
	}
	path, err := fetchPinned(nil)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, asset) {
		t.Fatal("binary is not the asset after a 200 restart")
	}
}

// A file that does not hash to the pinned sum is deleted, so the next setup
// starts clean instead of resuming a corrupt download forever.
func TestFetchChecksumMismatchRemovesPart(t *testing.T) {
	newFakeRelease(t, fakeAsset())
	pinnedSums[platformKey()] = strings.Repeat("0", 64)

	_, err := fetchPinned(nil)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v, want a checksum mismatch", err)
	}
	final, part := cachePaths(t)
	if _, err := os.Stat(part); !os.IsNotExist(err) {
		t.Errorf(".part kept after a checksum mismatch: %v", err)
	}
	if _, err := os.Stat(final); !os.IsNotExist(err) {
		t.Errorf("binary installed despite a checksum mismatch: %v", err)
	}
}

// EnsureWith reports progress through to the caller; Ensure stays the plain
// form. PATH is emptied so no real omp on this host is ever resolved or run.
func TestEnsureWithReportsProgress(t *testing.T) {
	asset := fakeAsset()
	newFakeRelease(t, asset)
	t.Setenv("PATH", t.TempDir())

	var calls atomic.Int64
	var last int64
	path, err := EnsureWith("", true, func(d, tot int64) {
		calls.Add(1)
		last = d
		if tot != int64(len(asset)) {
			t.Errorf("total = %d, want %d", tot, len(asset))
		}
	})
	if err != nil {
		t.Fatalf("EnsureWith: %v", err)
	}
	final, _ := cachePaths(t)
	if path != final {
		t.Errorf("path = %q, want %q", path, final)
	}
	if calls.Load() < 2 || last != int64(len(asset)) {
		t.Errorf("progress called %d times ending at %d, want several ending at %d", calls.Load(), last, len(asset))
	}
}

// Two setups at once must not write the same omp.part. The second waits on the
// download lock, then finds the verified binary the first installed and
// returns it, so the server sees exactly one full download and no Range.
func TestConcurrentFetchesDownloadOnce(t *testing.T) {
	asset := fakeAsset()
	f, _ := newFakeRelease(t, asset)

	var wg sync.WaitGroup
	paths := make([]string, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			paths[i], errs[i] = fetchPinned(nil)
		}()
	}
	wg.Wait()
	for i := range 2 {
		if errs[i] != nil {
			t.Fatalf("fetch %d: %v", i, errs[i])
		}
		if got, _ := os.ReadFile(paths[i]); !bytes.Equal(got, asset) {
			t.Fatalf("fetch %d returned %s, which is not the asset", i, paths[i])
		}
	}
	if paths[0] != paths[1] {
		t.Errorf("paths differ: %q and %q", paths[0], paths[1])
	}
	if ranges := f.seenRanges(); len(ranges) != 1 || ranges[0] != "" {
		t.Errorf("asset requests = %q, want one full download", ranges)
	}
}

// A lock held by a setup whose download is not moving is not waited on
// forever: the waiter gives up and says why.
func TestFetchGivesUpOnStuckLockHolder(t *testing.T) {
	f, _ := newFakeRelease(t, fakeAsset())
	fetchLockStall = 100 * time.Millisecond
	final, _ := cachePaths(t)
	dir := filepath.Dir(final)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lf, err := os.OpenFile(filepath.Join(dir, "omp.part.lock"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	_, err = fetchPinned(nil)
	if err == nil || !strings.Contains(err.Error(), "has not moved") || !strings.Contains(err.Error(), PathEnv) {
		t.Fatalf("err = %v, want a stuck-lock error naming %s", err, PathEnv)
	}
	if n := len(f.seenRanges()); n != 0 {
		t.Errorf("downloaded %d times while another setup held the lock", n)
	}
}
