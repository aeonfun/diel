package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/diel/internal/config"
)

const (
	shaA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// fakeAPI serves the release, commit and compare endpoints for repo o/r.
func fakeAPI(t *testing.T, rels []Release, head string, extra http.HandlerFunc) GitHub {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/releases":
			_ = json.NewEncoder(w).Encode(rels)
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/releases/tags/"):
			tag := strings.TrimPrefix(r.URL.Path, "/repos/o/r/releases/tags/")
			for _, rel := range rels {
				if rel.Tag == tag {
					_ = json.NewEncoder(w).Encode(rel)
					return
				}
			}
			http.NotFound(w, r)
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/commits/"):
			fmt.Fprint(w, head)
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/compare/"):
			fmt.Fprint(w, `{"status":"ahead","ahead_by":3}`)
		default:
			if extra != nil {
				extra(w, r)
				return
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return GitHub{API: srv.URL, HTTP: srv.Client()}
}

func cfgWith(t *testing.T, ws, body string) *config.File {
	t.Helper()
	f, err := config.ParseBytes([]byte("version = 1\n"+body), ws)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestCheckStable(t *testing.T) {
	ws := t.TempDir()
	rels := []Release{
		{Tag: "v0.3.0-rc.1", Prerelease: true},
		{Tag: "v0.2.0", HTMLURL: "https://x/v0.2.0", Body: "Faster."},
		{Tag: "v0.1.0"},
		{Tag: "v9.9.9", Draft: true},
	}
	gh := fakeAPI(t, rels, shaB, nil)
	cfg := cfgWith(t, ws, "[actions]\nsource_repo = \"o/r\"\nsource_ref = \"v0.1.0\"\n")
	st := Check(context.Background(), ws, cfg, gh, time.Now())
	if st.Error != "" || st.Current != "v0.1.0" || st.CurrentFrom != "pin" || st.Latest != "v0.2.0" || !st.Behind || st.Notes != "Faster." || st.Ahead != 3 {
		t.Fatalf("%+v", st)
	}
	if !strings.Contains(st.Summary(), "v0.2.0 is available") {
		t.Fatal(st.Summary())
	}
	// Already on a prerelease: newer prereleases count.
	cfg = cfgWith(t, ws, "[actions]\nsource_repo = \"o/r\"\nsource_ref = \"v0.2.1-rc.1\"\n")
	rels = append(rels, Release{Tag: "v0.2.1-rc.2", Prerelease: true})
	st = Check(context.Background(), ws, cfg, fakeAPI(t, rels, shaB, nil), time.Now())
	if st.Latest != "v0.3.0-rc.1" || !st.Behind {
		t.Fatalf("prerelease line: %+v", st)
	}
	// Up to date.
	cfg = cfgWith(t, ws, "[actions]\nsource_repo = \"o/r\"\nsource_ref = \"v0.2.0\"\n")
	st = Check(context.Background(), ws, cfg, gh, time.Now())
	if st.Behind || st.Pending() {
		t.Fatalf("up to date reads behind: %+v", st)
	}
}

func TestCheckSkipsPreDielReleases(t *testing.T) {
	ws := t.TempDir()
	rels := []Release{{Tag: "v0.1.0"}, {Tag: "v0.7.3"}, {Tag: "v0.7.2"}}
	gh := fakeAPI(t, rels, shaB, nil)
	// A Diel workspace is never offered an older aeon build.
	cfg := cfgWith(t, ws, "[actions]\nsource_repo = \"o/r\"\nsource_ref = \"v0.1.0\"\n")
	st := Check(context.Background(), ws, cfg, gh, time.Now())
	if st.Latest != "v0.1.0" || st.Behind {
		t.Fatalf("diel on v0.1.0: %+v", st)
	}
	// A migrated workspace still pinned to an Aeon Next release is behind Diel.
	cfg = cfgWith(t, ws, "[actions]\nsource_repo = \"o/r\"\nsource_ref = \"v0.7.3\"\n")
	st = Check(context.Background(), ws, cfg, gh, time.Now())
	if st.Latest != "v0.1.0" || !st.Behind {
		t.Fatalf("migrated on v0.7.3: %+v", st)
	}
}

func TestCheckStableCommitPastRelease(t *testing.T) {
	ws := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/releases":
			_ = json.NewEncoder(w).Encode([]Release{{Tag: "v0.1.0"}})
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/compare/"):
			// base (the pinned commit) is 2 commits past head (v0.1.0).
			fmt.Fprint(w, `{"status":"behind","ahead_by":0}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	gh := GitHub{API: srv.URL, HTTP: srv.Client()}
	cfg := cfgWith(t, ws, "[actions]\nsource_repo = \"o/r\"\nsource_ref = \""+shaA+"\"\n")
	st := Check(context.Background(), ws, cfg, gh, time.Now())
	if st.Error != "" || st.Latest != "v0.1.0" || st.Behind || st.Pending() || !st.PastLatest {
		t.Fatalf("a commit past the latest release reads behind: %+v", st)
	}
}

func TestCheckEdgeAndUnpinned(t *testing.T) {
	ws := t.TempDir()
	gh := fakeAPI(t, nil, shaB, nil)
	cfg := cfgWith(t, ws, "[update]\nchannel = \"edge\"\n[actions]\nsource_repo = \"o/r\"\nsource_ref = \""+shaA+"\"\n")
	st := Check(context.Background(), ws, cfg, gh, time.Now())
	if st.Latest != shaB || !st.Behind || !strings.Contains(st.LatestURL, "/compare/"+shaA+"..."+shaB) {
		t.Fatalf("%+v", st)
	}
	cfg = cfgWith(t, ws, "[actions]\nsource_repo = \"o/r\"\nsource_ref = \"main\"\n")
	st = Check(context.Background(), ws, cfg, fakeAPI(t, []Release{{Tag: "v0.1.0"}}, shaB, nil), time.Now())
	if st.CurrentFrom != "unpinned" || !st.Behind || st.Latest != "v0.1.0" {
		t.Fatalf("unpinned: %+v", st)
	}
}

func TestCheckSelfSource(t *testing.T) {
	ws := t.TempDir()
	write(t, filepath.Join(ws, "go.mod"), "module github.com/aeonfun/diel\n\ngo 1.24\n")
	st := Check(context.Background(), ws, cfgWith(t, ws, ""), GitHub{API: "http://127.0.0.1:1"}, time.Now())
	if !st.SelfSource || st.Error != "" {
		t.Fatalf("%+v", st)
	}
}

func TestCacheRoundTrip(t *testing.T) {
	ws := t.TempDir()
	st := Status{Current: "v1.0.0", Latest: "v1.1.0", Behind: true, CheckedAt: time.Now().UTC().Truncate(time.Second)}
	if err := SaveCache(ws, st); err != nil {
		t.Fatal(err)
	}
	got, ok := LoadCache(ws)
	if !ok || got.Latest != "v1.1.0" || !got.CheckedAt.Equal(st.CheckedAt) {
		t.Fatalf("%+v", got)
	}
}

// A check made before an update must not keep offering the version the
// workspace now runs: doctor, the TUI and the tick read only a fresh one.
func TestFreshCacheDropsCheckFromAnotherVersion(t *testing.T) {
	ws := t.TempDir()
	old := Status{Current: "v0.1.0", CurrentFrom: "pin", Latest: "v0.1.1", Behind: true, CheckedAt: time.Now().UTC()}
	if err := SaveCache(ws, old); err != nil {
		t.Fatal(err)
	}
	pinned := func(ref string) *config.File {
		return cfgWith(t, ws, "[actions]\nsource_repo = \"o/r\"\nsource_ref = \""+ref+"\"\n")
	}
	if got, ok := FreshCache(ws, pinned("v0.1.0")); !ok || !got.Behind {
		t.Fatalf("same version: ok=%v %+v", ok, got)
	}
	if got, ok := FreshCache(ws, pinned("v0.1.1")); ok {
		t.Fatalf("after update the old check is stale, got %+v", got)
	}
}

func tarball(t *testing.T, bin []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, f := range []struct {
		name string
		body []byte
	}{{"README.md", []byte("hi")}, {"diel", bin}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(f.body); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

func TestObtainDownloadsAndVerifiesRelease(t *testing.T) {
	bin := []byte("#!/bin/sh\necho fake\n")
	name := fmt.Sprintf("diel_0.2.0_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	arc := tarball(t, bin)
	sum := sha256.Sum256(arc)
	good := hex.EncodeToString(sum[:])
	for _, tc := range []struct {
		name, sums string
		ok         bool
	}{
		{"good", good + "  " + name + "\n", true},
		{"tampered", strings.Repeat("0", 64) + "  " + name + "\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/o/r/releases/tags/v0.2.0":
					_ = json.NewEncoder(w).Encode(Release{Tag: "v0.2.0", Assets: []Asset{
						{Name: name, URL: srv.URL + "/assets/arc"},
						{Name: "checksums.txt", URL: srv.URL + "/assets/sums"},
					}})
				case "/assets/arc":
					if r.Header.Get("Accept") != "application/octet-stream" {
						http.Error(w, "want octet-stream", http.StatusBadRequest)
						return
					}
					_, _ = w.Write(arc)
				case "/assets/sums":
					fmt.Fprint(w, tc.sums)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			gh := GitHub{API: srv.URL, HTTP: srv.Client()}
			dst := filepath.Join(t.TempDir(), "diel")
			err := downloadRelease(context.Background(), gh, "o/r", "v0.2.0", dst, io.Discard)
			if tc.ok != (err == nil) {
				t.Fatalf("err = %v", err)
			}
			if tc.ok {
				if got, _ := os.ReadFile(dst); !bytes.Equal(got, bin) {
					t.Fatal("wrong binary")
				}
			}
		})
	}
}

// Right after migrate the plan names the MiniAeon commit the files came from,
// not the release migrate already wrote to source_ref.
func TestNowLabelNamesMiniAeonBase(t *testing.T) {
	l := Lock{Version: "9dac9dc47674081094663c8d3a617f3ff230bfdd", BaseRepo: "aeonfun/miniaeon", Repo: DefaultRepo}
	if got := NowLabel("v0.2.0", l); got != "commit 9dac9dc (MiniAeon, aeonfun/miniaeon)" {
		t.Fatalf("migrated: %q", got)
	}
	if got := NowLabel("v0.2.0", Lock{Version: "v0.2.0", Repo: DefaultRepo}); got != "v0.2.0" {
		t.Fatalf("plain: %q", got)
	}
}
