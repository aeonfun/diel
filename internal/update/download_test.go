package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/resumable"
)

// releaseServer serves a release whose archive is arc. archiveHandler answers
// /assets/arc; everything else is the release API and the checksums.
func releaseServer(t *testing.T, arc []byte, sums string, archiveHandler http.HandlerFunc) *httptest.Server {
	t.Helper()
	name := fmt.Sprintf("aeon_0.2.0_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/releases/tags/v0.2.0":
			_ = json.NewEncoder(w).Encode(Release{Tag: "v0.2.0", Assets: []Asset{
				{Name: name, URL: srv.URL + "/assets/arc"},
				{Name: "checksums.txt", URL: srv.URL + "/assets/sums"},
			}})
		case "/assets/arc":
			archiveHandler(w, r)
		case "/assets/sums":
			fmt.Fprintf(w, sums, name)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func shrinkDownloads(t *testing.T, idle time.Duration) {
	t.Helper()
	old := downloadOptions
	downloadOptions = resumable.Options{HeaderTimeout: time.Second, IdleTimeout: idle, Attempts: 3, Backoff: time.Millisecond}
	t.Cleanup(func() { downloadOptions = old })
}

// The archive arrives over several seconds, longer than the 100ms whole-request
// timeout the client carries: only a stall may end the download.
func TestDownloadIsNotBoundedByTheWholeRequestTimeout(t *testing.T) {
	bin := bytes.Repeat([]byte("aeon-binary\n"), 4096)
	arc := tarball(t, bin)
	sum := sha256.Sum256(arc)
	srv := releaseServer(t, arc, hex.EncodeToString(sum[:])+"  %s\n", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(arc)))
		chunk := len(arc)/5 + 1
		for i := 0; i < len(arc); i += chunk {
			end := min(i+chunk, len(arc))
			w.Write(arc[i:end])
			w.(http.Flusher).Flush()
			time.Sleep(60 * time.Millisecond)
		}
	})
	shrinkDownloads(t, time.Second)
	gh := GitHub{API: srv.URL, HTTP: &http.Client{Timeout: 100 * time.Millisecond}}
	dst := filepath.Join(t.TempDir(), "aeon")
	if err := downloadRelease(context.Background(), gh, "o/r", "v0.2.0", dst, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, bin) {
		t.Fatal("wrong binary")
	}
	if _, err := os.Stat(dst + ".part"); !os.IsNotExist(err) {
		t.Error("the .part file should be gone after a successful install")
	}
}

// A connection that dies halfway keeps its bytes; the next attempt asks for the rest.
func TestDownloadResumesAfterAConnectionCut(t *testing.T) {
	bin := bytes.Repeat([]byte("aeon-binary\n"), 8192)
	arc := tarball(t, bin)
	sum := sha256.Sum256(arc)
	var mu sync.Mutex
	var ranges []string
	srv := releaseServer(t, arc, hex.EncodeToString(sum[:])+"  %s\n", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ranges = append(ranges, r.Header.Get("Range"))
		first := len(ranges) == 1
		mu.Unlock()
		start := 0
		if rg := r.Header.Get("Range"); rg != "" {
			start, _ = strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"))
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(arc)-1, len(arc)))
			w.Header().Set("Content-Length", strconv.Itoa(len(arc)-start))
			w.WriteHeader(http.StatusPartialContent)
		} else {
			w.Header().Set("Content-Length", strconv.Itoa(len(arc)))
		}
		body := arc[start:]
		if first {
			w.Write(body[:len(body)/2])
			w.(http.Flusher).Flush()
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return
		}
		w.Write(body)
	})
	shrinkDownloads(t, time.Second)
	gh := GitHub{API: srv.URL, HTTP: srv.Client()}
	dst := filepath.Join(t.TempDir(), "aeon")
	var out bytes.Buffer
	if err := downloadRelease(context.Background(), gh, "o/r", "v0.2.0", dst, &out); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, bin) {
		t.Fatal("wrong binary after a resumed download")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ranges) != 2 || ranges[0] != "" || !strings.HasPrefix(ranges[1], "bytes=") {
		t.Errorf("Range headers = %q, want [\"\" \"bytes=<offset>-\"]", ranges)
	}
	if !strings.Contains(out.String(), "downloading aeon_0.2.0") {
		t.Errorf("no progress was printed: %q", out.String())
	}
}

// A stalled download leaves its bytes for the next `aeon update` and says so.
func TestDownloadStallKeepsThePartFile(t *testing.T) {
	arc := tarball(t, []byte("bin"))
	srv := releaseServer(t, arc, strings.Repeat("0", 64)+"  %s\n", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(arc)+1000))
		w.Write(arc[:20])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	shrinkDownloads(t, 150*time.Millisecond)
	downloadOptions.Attempts = 1
	gh := GitHub{API: srv.URL, HTTP: srv.Client()}
	dst := filepath.Join(t.TempDir(), "aeon")
	err := downloadRelease(context.Background(), gh, "o/r", "v0.2.0", dst, nil)
	if err == nil || !strings.Contains(err.Error(), "no data received") || !strings.Contains(withResumeHint(err).Error(), "resume") {
		t.Fatalf("err = %v, want a no-data error that says the update can be resumed", err)
	}
	if st, serr := os.Stat(dst + ".part"); serr != nil || st.Size() != 20 {
		t.Errorf("the 20 bytes that arrived should be kept in %s.part", dst)
	}
}

// A wrong checksum deletes the part so a corrupt file is never resumed.
func TestDownloadChecksumMismatchRemovesThePart(t *testing.T) {
	arc := tarball(t, []byte("bin"))
	srv := releaseServer(t, arc, strings.Repeat("0", 64)+"  %s\n", func(w http.ResponseWriter, r *http.Request) { w.Write(arc) })
	shrinkDownloads(t, time.Second)
	gh := GitHub{API: srv.URL, HTTP: srv.Client()}
	dst := filepath.Join(t.TempDir(), "aeon")
	err := downloadRelease(context.Background(), gh, "o/r", "v0.2.0", dst, nil)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v, want a checksum mismatch", err)
	}
	if _, serr := os.Stat(dst + ".part"); !os.IsNotExist(serr) {
		t.Error("the corrupt .part file should have been removed")
	}
	if _, serr := os.Stat(dst); !os.IsNotExist(serr) {
		t.Error("nothing should be installed on a mismatch")
	}
}

// Ctrl-C mid-download returns at once with the cancel and the resume hint, and
// never falls back to a source build on the dead context.
func TestObtainStopsOnCancelWithoutASourceBuild(t *testing.T) {
	arc := tarball(t, []byte("bin"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := releaseServer(t, arc, strings.Repeat("0", 64)+"  %s\n", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(arc)+1000))
		w.Write(arc[:20])
		w.(http.Flusher).Flush()
		time.AfterFunc(50*time.Millisecond, cancel)
		<-r.Context().Done()
	})
	shrinkDownloads(t, 5*time.Second)
	downloadOptions.Backoff = 10 * time.Second
	gh := GitHub{API: srv.URL, HTTP: srv.Client()}
	var out bytes.Buffer
	began := time.Now()
	_, _, err := Obtain(ctx, gh, "o/r", "v0.2.0", t.TempDir(), &out)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "resume") {
		t.Fatalf("err = %v, want context.Canceled with the resume hint", err)
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("Obtain took %s after the cancel, want an immediate return", took)
	}
	if strings.Contains(out.String(), "source") || strings.Contains(out.String(), "fetching") {
		t.Errorf("a cancelled update must not fall back to a source build: %q", out.String())
	}
}

// A failed archive download is reported as a download failure, not as a
// missing release binary, and the resume hint shows only when the source build
// fails too, since the kept bytes are then the way forward.
func TestObtainReportsADownloadFailureAsSuch(t *testing.T) {
	t.Setenv("AEON_GIT_BASE", "file://"+t.TempDir())
	arc := tarball(t, []byte("bin"))
	srv := releaseServer(t, arc, strings.Repeat("0", 64)+"  %s\n", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(arc)+1000))
		w.Write(arc[:20])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	shrinkDownloads(t, 150*time.Millisecond)
	downloadOptions.Attempts = 1
	gh := GitHub{API: srv.URL, HTTP: srv.Client()}
	var out bytes.Buffer
	_, _, err := Obtain(context.Background(), gh, "o/r", "v0.2.0", t.TempDir(), &out)
	if !strings.Contains(out.String(), "could not download the release binary") || strings.Contains(out.String(), "no release binary") {
		t.Errorf("output = %q, want it to name a download failure", out.String())
	}
	if err == nil || !strings.Contains(err.Error(), "release download also failed") || !strings.Contains(err.Error(), "run the update again to resume") {
		t.Fatalf("err = %v, want the source failure plus the kept download and how to resume", err)
	}
}
