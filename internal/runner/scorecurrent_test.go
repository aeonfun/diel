package runner

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// TestScorerSeesCurrentResultAndEvent pins issue #332 end to end. The scope
// diff is captured before Aeon Next writes the canonical result and before the
// final event save, so the scorer used to get no output/<skill>/<run>.md and
// the initial "running" event still on disk, and flagged a completed run for a
// missing output file and an unfinalized event. The artifact set handed to the
// scorer (the last omp call's prompt) must carry the canonical result and the
// current completed record.
func TestScorerSeesCurrentResultAndEvent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{
		text:      "Heartbeat: all checks pass canonical 332",
		scoreJSON: `{"score":5,"correctness":5,"usefulness":5,"strategy_alignment":5,"evidence":5,"scope_compliance":5,"memory_hygiene":5,"channel_formatting":5,"flags":[]}`,
	}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 9, 24, 21, 24, 5, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.ScoreStatus != ledger.ScoreScored {
		t.Fatalf("expected scored, got %q", rec.ScoreStatus)
	}
	prompt := fake.last.Prompt

	result, ok := artifactSection(prompt, "output/heartbeat/"+rec.ID+".md")
	if !ok || !strings.Contains(result, "Heartbeat: all checks pass canonical 332") {
		t.Fatalf("scorer artifacts miss the canonical result output/heartbeat/%s.md:\n%s", rec.ID, prompt)
	}
	event, ok := artifactSection(prompt, "memory/events/"+rec.ID+".json")
	if !ok {
		t.Fatalf("scorer artifacts miss the run's event record:\n%s", prompt)
	}
	if !strings.Contains(event, `"status": "`+ledger.StatusCompleted+`"`) {
		t.Errorf("scorer event artifact is not the completed record:\n%s", event)
	}
	if strings.Contains(event, `"status": "`+ledger.StatusRunning+`"`) {
		t.Errorf("scorer was handed the stale running event:\n%s", event)
	}
	if !strings.Contains(event, `"skill_success": true`) {
		t.Errorf("scorer event artifact lacks the current skill_success:\n%s", event)
	}
	if !strings.Contains(event, `"result_hash": "`+rec.ResultHash+`"`) {
		t.Errorf("scorer event artifact lacks the current result hash:\n%s", event)
	}
	if strings.Count(prompt, "--- memory/events/"+rec.ID+".json ---") != 1 {
		t.Errorf("event artifact must appear once, replacing the stale scope-diff copy:\n%s", prompt)
	}
}

// artifactSection returns the content the scorer prompt shows for path.
func artifactSection(prompt, path string) (string, bool) {
	head := "--- " + path + " ---\n"
	i := strings.Index(prompt, head)
	if i < 0 {
		return "", false
	}
	rest := prompt[i+len(head):]
	if j := strings.Index(rest, "\n--- "); j >= 0 {
		rest = rest[:j]
	}
	return rest, true
}

// TestScoreArtifactsCurrentFilesReplaceStale: a current engine-owned file
// replaces the stale on-disk copy the scope diff captured, goes first so the
// file cap cannot drop it, and still passes through secret redaction.
func TestScoreArtifactsCurrentFilesReplaceStale(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	eventRel := "memory/events/run_x.json"
	mustWrite(t, filepath.Join(root, filepath.FromSlash(eventRel)), `{"status": "running"}`)
	for i := 0; i < 30; i++ {
		mustWrite(t, filepath.Join(root, "output", "s", fmt.Sprintf("f%02d.md", i)), "x")
	}
	changes := []scope.Change{{Path: eventRel, Kind: "added", Allowed: true}}
	for i := 0; i < 30; i++ {
		changes = append(changes, scope.Change{Path: fmt.Sprintf("output/s/f%02d.md", i), Kind: "added", Allowed: true})
	}
	current := []mutationFile{
		{Path: "output/s/run_x.md", Kind: "added", Bytes: []byte("verdict: ACCEPTED sk-secret-value-332\n")},
		{Path: eventRel, Kind: "modified", Bytes: []byte(`{"status": "completed"}`)},
	}
	arts := scoreArtifacts(root, scope.Snapshot{}, changes, []string{"sk-secret-value-332"}, "", current...)
	if len(arts) < 2 || arts[0].Path != "output/s/run_x.md" || arts[1].Path != eventRel {
		t.Fatalf("current files must lead the artifact set: %+v", arts)
	}
	if strings.Contains(arts[0].Content, "sk-secret-value-332") || !strings.Contains(arts[0].Content, "verdict: ACCEPTED") {
		t.Fatalf("current result not redacted or missing: %q", arts[0].Content)
	}
	if arts[1].Content != `{"status": "completed"}` {
		t.Fatalf("event artifact = %q, want the current record", arts[1].Content)
	}
	for _, a := range arts[2:] {
		if a.Path == eventRel {
			t.Fatalf("stale event copy still present: %+v", arts)
		}
	}
}

// TestScorerSeesAnIdenticalRewrite: the run's write call rewrote
// output/heartbeat/status.txt with the bytes it already had, so the scope diff
// has no change for it; the scorer must still get it as a file the run wrote.
func TestScorerSeesAnIdenticalRewrite(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "output", "heartbeat", "status.txt"), "HEARTBEAT_OK same as before\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{
		text:      "Heartbeat: all checks pass",
		scoreJSON: `{"score":5,"correctness":5,"usefulness":5,"strategy_alignment":5,"evidence":5,"scope_compliance":5,"memory_hygiene":5,"channel_formatting":5,"flags":[]}`,
		rawJSONL: []byte(`{"type":"tool_execution_start","toolCallId":"w1","toolName":"write","args":{"path":"output/heartbeat/status.txt"}}` + "\n" +
			`{"type":"tool_execution_end","toolCallId":"w1","result":"wrote"}` + "\n"),
	}
	if _, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{},
		Now: func() time.Time { return time.Date(2026, 10, 8, 9, 0, 0, 0, time.UTC) },
	}); err != nil {
		t.Fatal(err)
	}
	if got, ok := artifactSection(fake.last.Prompt, "output/heartbeat/status.txt"); !ok || !strings.Contains(got, "same as before") {
		t.Fatalf("scorer ground truth misses the identical rewrite:\n%s", fake.last.Prompt)
	}
}
