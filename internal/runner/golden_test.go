package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

// transcript is the frozen record of one scripted run through the real pipeline:
// what policy resolved, what the runner sent the model, and what the run wrote.
// A scope, grant, tool-surface, or prompt regression shows up as a diff against
// the committed golden file rather than passing silently.
type transcript struct {
	WriteScope    string   `json:"write_scope"`
	ResolvedModel string   `json:"resolved_model"`
	Tools         []string `json:"tools_exposed"`
	StrippedCaps  []string `json:"stripped_caps"`
	SentPrompt    string   `json:"sent_prompt"`
	AppendSystem  string   `json:"append_system"`
	Status        string   `json:"status"`
	ScopeOK       bool     `json:"scope_ok"`
	SkillSuccess  bool     `json:"skill_success"`
	ResultText    string   `json:"result_text"`
}

// TestGoldenHeartbeatTranscript drives the heartbeat skill through Run with a
// capturing fake model at the omp seam and compares the frozen transcript to the
// committed golden. Set UPDATE_GOLDEN=1 to regenerate after an intended change.
func TestGoldenHeartbeatTranscript(t *testing.T) {
	// Pin the executor so the frozen transcript is identical on a laptop and on
	// GitHub Actions (where GITHUB_ACTIONS=true would otherwise resolve the
	// envelope executor to "actions" and diverge from the golden).
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{writeOK: filepath.Join(root, "output", "heartbeat", "status.txt"), text: "HEARTBEAT_OK"}
	now := time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC)
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	got := transcript{
		WriteScope:    rec.WriteScope,
		ResolvedModel: fake.last.Model,
		Tools:         fake.last.Tools,
		StrippedCaps:  rec.StrippedCaps,
		SentPrompt:    normalize(fake.last.Prompt, root, rec.ID),
		AppendSystem:  normalize(fake.last.AppendSys, root, rec.ID),
		Status:        rec.Status,
		ScopeOK:       rec.ScopeOK != nil && *rec.ScopeOK,
		SkillSuccess:  rec.SkillSuccess != nil && *rec.SkillSuccess,
		ResultText:    "HEARTBEAT_OK",
	}
	gotJSON, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	gotJSON = append(gotJSON, '\n')

	goldenPath := filepath.Join("testdata", "golden", "heartbeat.json")
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenPath, gotJSON, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Skip("golden updated")
	}
	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read golden (run with UPDATE_GOLDEN=1 to create): %v", err)
	}
	if string(gotJSON) != string(want) {
		t.Fatalf("transcript diverged from golden.\n--- got ---\n%s\n--- want ---\n%s", gotJSON, want)
	}
}

// normalize replaces the volatile run id and workspace root with stable tokens
// so the frozen transcript is reproducible across machines and runs.
func normalize(s, root, runID string) string {
	s = strings.ReplaceAll(s, root, "<ws>")
	if runID != "" {
		s = strings.ReplaceAll(s, runID, "<run-id>")
	}
	return s
}
