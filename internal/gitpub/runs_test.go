package gitpub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// WorkflowRunsPage asks for one page of a workflow's runs with the token and
// decodes the fields the tick check reads.
func TestWorkflowRunsPage(t *testing.T) {
	var gotPath, gotQuery, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, gotAuth = r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"total_count": 2, "workflow_runs": [
			{"id": 12, "event": "repository_dispatch", "status": "in_progress", "conclusion": null, "created_at": "2026-10-03T12:00:05Z", "repository": {"full_name": "o/r"}},
			{"id": 11, "event": "schedule", "status": "completed", "conclusion": "success", "created_at": "2026-10-03T11:47:00Z"}
		]}`))
	}))
	defer srv.Close()
	t.Setenv("GITHUB_API_URL", srv.URL)
	t.Setenv("GH_TOKEN", "tok-runs")
	runs, err := Git{}.WorkflowRunsPage(context.Background(), "o/r", "aeon.yml", 2, 100)
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/repos/o/r/actions/workflows/aeon.yml/runs" || !strings.Contains(gotQuery, "per_page=100") || !strings.Contains(gotQuery, "page=2") || gotAuth != "Bearer tok-runs" {
		t.Fatalf("request %s?%s auth %q", gotPath, gotQuery, gotAuth)
	}
	if len(runs) != 2 || runs[0].ID != 12 || runs[0].Event != "repository_dispatch" || runs[1].Conclusion != "success" ||
		!runs[1].CreatedAt.Equal(time.Date(2026, 10, 3, 11, 47, 0, 0, time.UTC)) {
		t.Fatalf("runs = %+v", runs)
	}
}

func TestWorkflowRunsPageFailsClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
	}))
	defer srv.Close()
	t.Setenv("GITHUB_API_URL", srv.URL)
	t.Setenv("GH_TOKEN", "tok")
	if _, err := (Git{}).WorkflowRunsPage(context.Background(), "o/r", "aeon.yml", 1, 100); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("a 403 must be an error: %v", err)
	}
	if _, err := (Git{}).WorkflowRunsPage(context.Background(), "not-a-slug", "aeon.yml", 1, 100); err == nil {
		t.Fatal("a bad repo must be refused")
	}
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_GLOBAL", "")
	if _, err := (Git{}).WorkflowRunsPage(context.Background(), "o/r", "aeon.yml", 1, 100); err == nil {
		t.Fatal("no token must be an error")
	}
}
