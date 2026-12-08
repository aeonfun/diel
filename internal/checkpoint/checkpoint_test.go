package checkpoint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSaveLoad(t *testing.T) {
	ws := t.TempDir()
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	artifactPath := "output/scan/clone.json"
	if err := os.MkdirAll(filepath.Dir(filepath.Join(ws, artifactPath)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, artifactPath), []byte("done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	artifact, err := CaptureArtifact(ws, artifactPath)
	if err != nil {
		t.Fatal(err)
	}
	want := &State{RunID: "run_20260928T120000Z_scan_a1b2c3", Skill: "scan", Sequence: 2, Stage: "clone.complete", Artifacts: []Artifact{artifact}, CreatedAt: now, UpdatedAt: now}
	if err := Save(ws, want); err != nil {
		t.Fatal(err)
	}
	got, err := Load(ws, want.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Stage != want.Stage || got.Sequence != 2 || len(got.Artifacts) != 1 {
		t.Fatalf("loaded checkpoint = %+v", got)
	}
	fi, err := os.Stat(Path(ws, want.RunID))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("checkpoint mode = %v, want 0600", fi.Mode().Perm())
	}
}

func TestValidateRejectsUnsafeState(t *testing.T) {
	base := State{RunID: "run_20260928T120000Z_scan_a1b2c3", Skill: "scan", Sequence: 1, Stage: "clone.complete", Artifacts: []Artifact{{Path: "output/scan/result.json", SHA256: strings.Repeat("a", 64)}}, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	tests := []struct {
		name string
		edit func(*State)
		want string
	}{
		{"run traversal", func(s *State) { s.RunID = "../run_bad" }, "run id"},
		{"bad stage", func(s *State) { s.Stage = "Clone Complete" }, "lowercase dotted"},
		{"missing artifact", func(s *State) { s.Artifacts = nil }, "at least one artifact"},
		{"artifact traversal", func(s *State) { s.Artifacts = []Artifact{{Path: "../secret", SHA256: strings.Repeat("a", 64)}} }, "artifact"},
		{"duplicate artifact", func(s *State) {
			s.Artifacts = []Artifact{{Path: "output/a", SHA256: strings.Repeat("a", 64)}, {Path: "output/a", SHA256: strings.Repeat("b", 64)}}
		}, "duplicate"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := base
			tc.edit(&s)
			if err := s.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate error = %v, want %q", err, tc.want)
			}
		})
	}
}

// A skill name is checked with the skill package's own rule, so every valid
// skill can checkpoint - including one that starts with a digit.
func TestValidateAcceptsAnyValidSkillName(t *testing.T) {
	for _, name := range []string{"1inch-watch", "scan", "a-b-c"} {
		s := State{RunID: "run_20260928T120000Z_x_a1b2c3", Skill: name, Sequence: 1, Stage: "clone.complete", Artifacts: []Artifact{{Path: "output/x/result.json", SHA256: strings.Repeat("a", 64)}}}
		if err := s.Validate(); err != nil {
			t.Errorf("skill %q: %v", name, err)
		}
	}
	s := State{RunID: "run_20260928T120000Z_x_a1b2c3", Skill: "Bad_Name", Sequence: 1, Stage: "clone.complete", Artifacts: []Artifact{{Path: "output/x/result.json", SHA256: strings.Repeat("a", 64)}}}
	if err := s.Validate(); err == nil {
		t.Error("invalid skill name accepted")
	}
}

// A state that names engine state, the ledger or the agent's own config is
// refused on load as well as by the tool, since the file can be written
// directly.
func TestValidateRejectsReservedArtifacts(t *testing.T) {
	for _, path := range []string{
		".aeon/daemon.env", ".git/config", ".omp/mcp.json",
		"memory/events/run_20260928T120000Z_scan_a1b2c3.json",
		"aeon.toml", "AGENTS.md", "agents.md", "skills/scan/SKILL.md", "scripts/x.sh", "soul/voice.md",
	} {
		s := State{RunID: "run_20260928T120000Z_scan_a1b2c3", Skill: "scan", Sequence: 1, Stage: "clone.complete", Artifacts: []Artifact{{Path: path, SHA256: strings.Repeat("a", 64)}}}
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "cannot be a checkpoint artifact") {
			t.Errorf("artifact %s: Validate = %v, want refused", path, err)
		}
	}
}

func TestVerifyArtifacts(t *testing.T) {
	ws := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("output/scan/result.json", "v1\n")
	a, err := CaptureArtifact(ws, "output/scan/result.json")
	if err != nil {
		t.Fatal(err)
	}
	state := &State{RunID: "run_20260928T120000Z_scan_a1b2c3", Skill: "scan", Sequence: 1, Stage: "scan.complete", Artifacts: []Artifact{a}}
	if err := VerifyArtifacts(ws, state); err != nil {
		t.Fatalf("unchanged artifact: %v", err)
	}
	write("output/scan/result.json", "v2\n")
	if err := VerifyArtifacts(ws, state); err == nil || !strings.Contains(err.Error(), "changed after checkpoint") {
		t.Fatalf("changed artifact: %v", err)
	}
	if err := os.Remove(filepath.Join(ws, "output", "scan", "result.json")); err != nil {
		t.Fatal(err)
	}
	if err := VerifyArtifacts(ws, state); err == nil {
		t.Fatal("missing artifact verified")
	}

	// Replaced by a symlink to engine state: refused even with a matching hash.
	write(".aeon/daemon.env", "v1\n")
	if err := os.Symlink(filepath.Join(ws, ".aeon", "daemon.env"), filepath.Join(ws, "output", "scan", "result.json")); err != nil {
		t.Fatal(err)
	}
	if err := VerifyArtifacts(ws, state); err == nil || !strings.Contains(err.Error(), "cannot be a checkpoint artifact") {
		t.Fatalf("artifact linked to .aeon: %v", err)
	}
}

func TestCaptureArtifactRefusesSymlinkOutsideWorkspace(t *testing.T) {
	ws := t.TempDir()
	external := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(external, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "output", "scan"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(ws, "output", "scan", "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := CaptureArtifact(ws, "output/scan/link"); err == nil || !strings.Contains(err.Error(), "outside the workspace") {
		t.Fatalf("symlink out of the workspace: %v", err)
	}
	if _, err := CaptureArtifact(ws, "../secret"); err == nil {
		t.Fatal("traversal captured")
	}
}

func TestLockSerializesAndBreaksStaleLock(t *testing.T) {
	ws := t.TempDir()
	runID := "run_20260928T120000Z_scan_a1b2c3"
	oldWait := lockWait
	lockWait = 50 * time.Millisecond
	t.Cleanup(func() { lockWait = oldWait })

	unlock, err := Lock(ws, runID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(ws, runID); err == nil || !strings.Contains(err.Error(), "being recorded") {
		t.Fatalf("second lock while held: %v", err)
	}
	unlock()
	unlock, err = Lock(ws, runID)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	// Leave the lock behind as a killed call would, aged past lockStale.
	lockPath := filepath.Join(ws, ".aeon", runID, "checkpoint.lock")
	old := time.Now().Add(-2 * lockStale)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(ws, runID); err != nil {
		t.Fatalf("stale lock not broken: %v", err)
	}
	_ = unlock
}
