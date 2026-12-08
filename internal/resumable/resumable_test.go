package resumable

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fast() Options {
	return Options{HeaderTimeout: time.Second, IdleTimeout: 300 * time.Millisecond, Attempts: 3, Backoff: time.Millisecond}
}

func get(url string) NewRequest {
	return func() (*http.Request, error) { return http.NewRequest(http.MethodGet, url, nil) }
}

func payload(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i * 7)
	}
	return b
}

// serve answers like a file server that honours Range. cutAt > 0 makes the first
// response end after that many bytes (a cut connection); ignoreRange sends 200
// with the whole file whatever was asked.
func serve(t *testing.T, data []byte, cutAt int, ignoreRange bool, ranges *[]string) *httptest.Server {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		*ranges = append(*ranges, r.Header.Get("Range"))
		start := 0
		if rg := r.Header.Get("Range"); rg != "" && !ignoreRange {
			v, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"))
			start = v
			w.Header().Set("Content-Range", "bytes "+strconv.Itoa(start)+"-"+strconv.Itoa(len(data)-1)+"/"+strconv.Itoa(len(data)))
			w.Header().Set("Content-Length", strconv.Itoa(len(data)-start))
			w.WriteHeader(http.StatusPartialContent)
		} else {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		}
		body := data[start:]
		if n == 1 && cutAt > 0 {
			w.Write(body[:cutAt])
			w.(http.Flusher).Flush()
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return
		}
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDownloadResumesAfterACutConnection(t *testing.T) {
	data := payload(100 << 10)
	var ranges []string
	srv := serve(t, data, 40<<10, false, &ranges)
	part := filepath.Join(t.TempDir(), "f.part")
	var last, total int64
	err := Download(context.Background(), fast(), get(srv.URL), part, func(d, tot int64) { last, total = d, tot })
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(part)
	if !bytes.Equal(got, data) {
		t.Fatalf("file has %d bytes, want %d identical ones", len(got), len(data))
	}
	if len(ranges) != 2 || ranges[0] != "" || !strings.HasPrefix(ranges[1], "bytes=") {
		t.Errorf("Range headers = %q, want [\"\" \"bytes=<offset>-\"]", ranges)
	}
	if last != int64(len(data)) || total != int64(len(data)) {
		t.Errorf("progress ended at %d of %d, want %d of %d", last, total, len(data), len(data))
	}
}

func TestDownloadStartsOverWhenRangeIsIgnored(t *testing.T) {
	data := payload(64 << 10)
	var ranges []string
	srv := serve(t, data, 0, true, &ranges)
	part := filepath.Join(t.TempDir(), "f.part")
	if err := os.WriteFile(part, data[:10<<10], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Download(context.Background(), fast(), get(srv.URL), part, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(part)
	if !bytes.Equal(got, data) {
		t.Fatalf("file has %d bytes, want the %d of a clean restart", len(got), len(data))
	}
}

func TestDownloadStopsOnAPermanentError(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	err := Download(context.Background(), fast(), get(srv.URL), filepath.Join(t.TempDir(), "f.part"), nil)
	var perm PermanentError
	if !errors.As(err, &perm) || calls.Load() != 1 {
		t.Fatalf("err = %v after %d requests, want one request and a PermanentError", err, calls.Load())
	}
}

// 403 is what an expired signed address answers: the request is rebuilt, so the
// next attempt can carry a fresh address.
func TestDownloadRebuildsTheRequestForEveryAttempt(t *testing.T) {
	data := payload(8 << 10)
	var built atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("sig") != "2" {
			http.Error(w, "expired", http.StatusForbidden)
			return
		}
		w.Write(data)
	}))
	defer srv.Close()
	newReq := func() (*http.Request, error) {
		n := built.Add(1)
		return http.NewRequest(http.MethodGet, srv.URL+"?sig="+strconv.Itoa(int(n)), nil)
	}
	part := filepath.Join(t.TempDir(), "f.part")
	if err := Download(context.Background(), fast(), newReq, part, nil); err != nil {
		t.Fatal(err)
	}
	if built.Load() != 2 {
		t.Errorf("request built %d times, want 2", built.Load())
	}
}

func TestDownloadCutsAConnectionThatGoesQuiet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.Write([]byte("abc"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	o := fast()
	o.Attempts = 1
	part := filepath.Join(t.TempDir(), "f.part")
	err := Download(context.Background(), o, get(srv.URL), part, nil)
	if err == nil || !strings.Contains(err.Error(), "no data received") {
		t.Fatalf("err = %v, want a no-data timeout", err)
	}
	if st, serr := os.Stat(part); serr != nil || st.Size() != 3 {
		t.Errorf("the 3 bytes that arrived should be kept in the part file")
	}
}

func TestLockGivesUpWhenTheHolderStopsMoving(t *testing.T) {
	dir := t.TempDir()
	lock, part := filepath.Join(dir, "f.lock"), filepath.Join(dir, "f.part")
	release, err := Lock(lock, part, time.Millisecond, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	_, err = Lock(lock, part, time.Millisecond, 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "has not moved") {
		t.Fatalf("err = %v, want a stuck-holder error", err)
	}
}

func TestParseContentRange(t *testing.T) {
	for in, want := range map[string][4]int64{
		"bytes 10-99/100": {10, 99, 100, 1},
		"bytes 0-9/*":     {0, 9, -1, 1},
		"items 0-9/10":    {0, 0, 0, 0},
		"bytes x-9/10":    {0, 0, 0, 0},
		"bytes 5-4/10":    {0, 0, 0, 0},
		"bytes 0-x/10":    {0, 0, 0, 0},
	} {
		s, e, sz, ok := parseContentRange(in)
		var okv int64
		if ok {
			okv = 1
		}
		if s != want[0] || e != want[1] || sz != want[2] || okv != want[3] {
			t.Errorf("parseContentRange(%q) = %d, %d, %d, %v", in, s, e, sz, ok)
		}
	}
}

// Ctrl-C during the backoff ends the download at once instead of sleeping
// through the remaining attempts, and says it was cancelled.
func TestDownloadStopsRetryingWhenTheContextEnds(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "busy", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	o := fast()
	o.Attempts, o.Backoff = 5, 10*time.Second
	time.AfterFunc(100*time.Millisecond, cancel)
	began := time.Now()
	err := Download(ctx, o, get(srv.URL), filepath.Join(t.TempDir(), "f.part"), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want one wrapping context.Canceled", err)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("took %s after the cancel, want an immediate return", took)
	}
	if calls.Load() != 1 {
		t.Errorf("made %d requests, want 1", calls.Load())
	}
}

// A context cancelled mid-body keeps the bytes and does not retry.
func TestDownloadCancelledMidBodyKeepsThePart(t *testing.T) {
	var calls atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Length", "1000")
		w.Write([]byte("abcde"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	part := filepath.Join(t.TempDir(), "f.part")
	o := fast()
	o.IdleTimeout = 5 * time.Second
	err := Download(ctx, o, get(srv.URL), part, func(done, _ int64) {
		if done >= 5 {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) || calls.Load() != 1 {
		t.Fatalf("err = %v after %d requests, want one request and context.Canceled", err, calls.Load())
	}
	if st, serr := os.Stat(part); serr != nil || st.Size() != 5 {
		t.Errorf("the 5 bytes that arrived should be kept in the part file")
	}
}

// A 200 with no Content-Length cannot write past MaxBytes; the part is dropped.
func TestDownloadFailsPastTheSizeLimit(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.(http.Flusher).Flush() // chunked: no Content-Length
		for range 8 {
			w.Write(payload(1 << 10))
		}
	}))
	defer srv.Close()
	o := fast()
	o.MaxBytes = 4 << 10
	part := filepath.Join(t.TempDir(), "f.part")
	err := Download(context.Background(), o, get(srv.URL), part, nil)
	var perm PermanentError
	if !errors.As(err, &perm) || !strings.Contains(err.Error(), "limit") || calls.Load() != 1 {
		t.Fatalf("err = %v after %d requests, want one request and a size-limit PermanentError", err, calls.Load())
	}
	if _, serr := os.Stat(part); !os.IsNotExist(serr) {
		t.Error("the oversize part file should have been removed")
	}
}

// A declared Content-Length over MaxBytes fails before any byte is written.
func TestDownloadRefusesADeclaredOversizeFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(8<<10))
		w.Write(payload(8 << 10))
	}))
	defer srv.Close()
	o := fast()
	o.MaxBytes = 4 << 10
	err := Download(context.Background(), o, get(srv.URL), filepath.Join(t.TempDir(), "f.part"), nil)
	var perm PermanentError
	if !errors.As(err, &perm) || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("err = %v, want a size-limit PermanentError", err)
	}
}

// A 206 that sends bytes past the END it declared gets only the declared range
// appended; the extra bytes never reach the file.
func TestDownloadIgnoresBytesPastTheDeclaredRange(t *testing.T) {
	data := payload(16 << 10)
	held := 4 << 10
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", held, len(data)-1, len(data)))
		w.WriteHeader(http.StatusPartialContent) // chunked, so the extra bytes go out
		w.Write(data[held:])
		w.Write([]byte("trailing junk past the range"))
	}))
	defer srv.Close()
	part := filepath.Join(t.TempDir(), "f.part")
	if err := os.WriteFile(part, data[:held], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Download(context.Background(), fast(), get(srv.URL), part, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(part)
	if !bytes.Equal(got, data) {
		t.Fatalf("file has %d bytes, want exactly the %d of the file", len(got), len(data))
	}
}

// A 206 whose total disagrees with the size an earlier response gave means the
// file changed: the part is dropped and the download starts over.
func TestDownloadStartsOverWhenTheTotalChanges(t *testing.T) {
	data := payload(16 << 10)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.Write(data[:4<<10])
			w.(http.Flusher).Flush()
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		case 2:
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", 4<<10, 2*len(data)-1, 2*len(data)))
			w.WriteHeader(http.StatusPartialContent)
			w.Write(payload(2 * len(data))[4<<10:])
		default:
			if r.Header.Get("Range") != "" {
				t.Errorf("attempt %d asked for %q, want a clean start", calls.Load(), r.Header.Get("Range"))
			}
			w.Write(data)
		}
	}))
	defer srv.Close()
	part := filepath.Join(t.TempDir(), "f.part")
	if err := Download(context.Background(), fast(), get(srv.URL), part, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(part); !bytes.Equal(got, data) || calls.Load() != 3 {
		t.Fatalf("file has %d bytes after %d requests, want %d after 3", len(got), calls.Load(), len(data))
	}
}

// A 206 that covers only part of the rest is followed at once by a request for
// what comes next, without spending an attempt.
func TestDownloadFollowsShortRanges(t *testing.T) {
	data := payload(10 << 10)
	chunk := 1 << 10
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		start := 0
		if rg := r.Header.Get("Range"); rg != "" {
			start, _ = strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"))
		}
		end := min(start+chunk, len(data)) - 1
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(data[start : end+1])
	}))
	defer srv.Close()
	o := fast()
	o.Attempts = 1
	part := filepath.Join(t.TempDir(), "f.part")
	if err := Download(context.Background(), o, get(srv.URL), part, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(part); !bytes.Equal(got, data) || calls.Load() != 10 {
		t.Fatalf("file has %d bytes after %d requests, want %d after 10", len(got), calls.Load(), len(data))
	}
}
