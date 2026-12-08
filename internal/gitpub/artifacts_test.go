package gitpub_test

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/gitpub"
)

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestArtifactsListDownloadDelete(t *testing.T) {
	archive := zipOf(t, map[string]string{"run_a/omp.jsonl": "{}\n"})
	var deleted string
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r/actions/artifacts", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		if r.URL.Query().Get("name") == "runs-7-1" {
			w.Write([]byte(`{"artifacts":[{"id":3,"name":"runs-7-1","created_at":"2026-10-09T12:00:00Z","workflow_run":{"id":7}}]}`))
			return
		}
		w.Write([]byte(`{"artifacts":[
			{"id":1,"name":"unpublished-5-1","created_at":"2026-10-09T11:00:00Z","workflow_run":{"id":5}},
			{"id":2,"name":"unpublished-6-1","expired":true,"created_at":"2026-10-09T11:30:00Z"},
			{"id":3,"name":"runs-7-1","created_at":"2026-10-09T12:00:00Z"}
		]}`))
	})
	mux.HandleFunc("/repos/o/r/actions/artifacts/3/zip", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/blob/3", http.StatusFound)
	})
	mux.HandleFunc("/blob/3", func(w http.ResponseWriter, r *http.Request) {
		w.Write(archive)
	})
	mux.HandleFunc("/repos/o/r/actions/artifacts/1", func(w http.ResponseWriter, r *http.Request) {
		deleted = r.Method
		w.WriteHeader(http.StatusNoContent)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	t.Setenv("GITHUB_API_URL", srv.URL)
	t.Setenv("GH_TOKEN", "tok")
	g := gitpub.Git{}
	ctx := context.Background()

	arts, err := g.ListArtifacts(ctx, "o/r", "unpublished-*")
	if err != nil {
		t.Fatal(err)
	}
	if len(arts) != 1 || arts[0].ID != 1 || arts[0].WorkflowRun.ID != 5 {
		t.Fatalf("prefix listing must keep unexpired matches only: %+v", arts)
	}
	exact, err := g.ListArtifacts(ctx, "o/r", "runs-7-1")
	if err != nil || len(exact) != 1 || exact[0].ID != 3 {
		t.Fatalf("exact listing = %+v, %v", exact, err)
	}
	got, err := g.DownloadArtifact(ctx, "o/r", 3)
	if err != nil || !bytes.Equal(got, archive) {
		t.Fatalf("download = %d bytes, %v", len(got), err)
	}
	if err := g.DeleteArtifact(ctx, "o/r", 1); err != nil || deleted != http.MethodDelete {
		t.Fatalf("delete = %v (method %q)", err, deleted)
	}
	if _, err := g.ListArtifacts(ctx, "not-a-slug", "x"); err == nil {
		t.Fatal("a bad repo must be refused")
	}
}

func TestExtractZipKeepsInsideDest(t *testing.T) {
	t.Parallel()
	dest := t.TempDir()
	files, err := gitpub.ExtractZip(zipOf(t, map[string]string{
		"run_a/omp.jsonl":  "trace\n",
		"run_a/secret.txt": "nope\n",
	}), dest, func(n string) bool { return strings.HasSuffix(n, "/omp.jsonl") })
	if err != nil || len(files) != 1 || files[0] != "run_a/omp.jsonl" {
		t.Fatalf("extract = %v, %v", files, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "run_a", "secret.txt")); err == nil {
		t.Fatal("an entry keep refused was written")
	}
	for _, bad := range []string{"../escape.txt", "/abs.txt", "a/../../escape.txt"} {
		if _, err := gitpub.ExtractZip(zipOf(t, map[string]string{bad: "x"}), dest, nil); err == nil {
			t.Fatalf("entry %q must be refused", bad)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dest), "escape.txt")); err == nil {
		t.Fatal("an entry escaped the destination")
	}
}

func TestArtifactRunReadsProvenance(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r/actions/runs/7", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"id":7,"event":"schedule","path":".github/workflows/aeon.yml","head_branch":"main","repository":{"full_name":"o/r"},"head_repository":{"full_name":"o/r"}}`))
	})
	mux.HandleFunc("/repos/o/r", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"default_branch":"main"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	t.Setenv("GITHUB_API_URL", srv.URL)
	t.Setenv("GH_TOKEN", "tok")
	got, err := gitpub.Git{}.ArtifactRun(context.Background(), "o/r", 7)
	want := gitpub.RunProvenance{Event: "schedule", Path: ".github/workflows/aeon.yml", HeadBranch: "main", HeadRepo: "o/r", Repo: "o/r"}
	if err != nil || got != want {
		t.Fatalf("ArtifactRun = %+v, %v; want %+v", got, err, want)
	}
	if b, err := (gitpub.Git{}).DefaultBranch(context.Background(), "o/r"); err != nil || b != "main" {
		t.Fatalf("DefaultBranch = %q, %v; want main", b, err)
	}
	if _, err := (gitpub.Git{}).ArtifactRun(context.Background(), "o/r", 8); err == nil {
		t.Fatal("a missing run must be an error")
	}
}
