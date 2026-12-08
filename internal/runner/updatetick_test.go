package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/update"
)

func TestUpdateTickTellsOncePerOffer(t *testing.T) {
	t.Setenv("AEON_UPDATE_IN_TESTS", "1")
	cfg := tickCfg(t, 0, true)
	cfg.Actions.SourceRepo = "o/r"
	cfg.Actions.SourceRef = "v0.1.0"
	ws := cfg.WorkspaceDir
	n := &tickNotifier{}
	deps := Deps{Notify: n}
	now := tickT0
	st := update.Status{Repo: "o/r", Channel: "stable", Current: "v0.1.0", CurrentFrom: "pin", Latest: "v0.2.0", LatestURL: "https://x/v0.2.0", Behind: true, CheckedAt: now}
	if err := update.SaveCache(ws, st); err != nil {
		t.Fatal(err)
	}
	UpdateTick(context.Background(), cfg, deps, now)
	UpdateTick(context.Background(), cfg, deps, now.Add(time.Minute))
	if len(n.sent) != 1 {
		t.Fatalf("sent %d notices, want 1", len(n.sent))
	}
	m := n.sent[0]
	if !strings.Contains(m.Title, "v0.2.0") || !strings.Contains(m.Body, "v0.1.0") || !strings.Contains(m.Body, "aeon update") {
		t.Fatalf("notice %+v", m)
	}
	if update.LoadNotice(ws).Key != "v0.2.0" {
		t.Fatalf("notice record %+v", update.LoadNotice(ws))
	}
	st.Latest = "v0.3.0"
	_ = update.SaveCache(ws, st)
	UpdateTick(context.Background(), cfg, deps, now.Add(2*time.Minute))
	if len(n.sent) != 2 {
		t.Fatalf("a newer release was not announced (%d)", len(n.sent))
	}
}

func TestUpdateTickOnActionsUsesOnlyTheWorkflowCheck(t *testing.T) {
	t.Setenv("AEON_UPDATE_IN_TESTS", "1")
	cfg := tickCfg(t, 0, true)
	t.Setenv("GITHUB_ACTIONS", "true")
	called := false
	newGitHub = func() update.GitHub { called = true; return update.GitHub{API: "http://127.0.0.1:1"} }
	t.Cleanup(func() { newGitHub = update.NewGitHub })
	n := &tickNotifier{}
	UpdateTick(context.Background(), cfg, Deps{Notify: n}, tickT0)
	if called || len(n.sent) != 0 {
		t.Fatalf("actions tick looked up GitHub itself (%v) or sent %d", called, len(n.sent))
	}
}

func TestUpdateTickRefreshesLocally(t *testing.T) {
	t.Setenv("AEON_UPDATE_IN_TESTS", "1")
	cfg := tickCfg(t, 0, true)
	cfg.Actions.SourceRepo = "o/r"
	cfg.Actions.SourceRef = "v0.1.0"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/releases":
			_ = json.NewEncoder(w).Encode([]update.Release{{Tag: "v0.2.0"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	newGitHub = func() update.GitHub { return update.GitHub{API: srv.URL, HTTP: srv.Client()} }
	t.Cleanup(func() { newGitHub = update.NewGitHub })
	n := &tickNotifier{}
	UpdateTick(context.Background(), cfg, Deps{Notify: n}, tickT0)
	if len(n.sent) != 1 {
		t.Fatalf("sent %d", len(n.sent))
	}
	if st, ok := update.LoadCache(cfg.WorkspaceDir); !ok || st.Latest != "v0.2.0" {
		t.Fatalf("cache %+v", st)
	}
	off := false
	cfg.Update.Check = &off
	_ = update.MarkNotice(cfg.WorkspaceDir, "", tickT0)
	UpdateTick(context.Background(), cfg, Deps{Notify: n}, tickT0.Add(time.Hour))
	if len(n.sent) != 1 {
		t.Fatal("check = false still announced")
	}
}
