package chat

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// fakeStreamer stands in for omp: it emits a couple of events and optionally
// writes a file into the workspace to simulate an agent edit.
type fakeStreamer struct {
	writeRel     string
	writeContent string
	deleteRel    string
	text         string
}

func (f fakeStreamer) Stream(ctx context.Context, req omp.StreamRequest, emit func(omp.StreamEvent)) (omp.Result, error) {
	emit(omp.StreamEvent{Kind: "tool", Text: "edit"})
	emit(omp.StreamEvent{Kind: "text", Text: f.text})
	if f.writeRel != "" {
		p := filepath.Join(req.Workspace, filepath.FromSlash(f.writeRel))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(f.writeContent), 0o644)
	}
	if f.deleteRel != "" {
		_ = os.Remove(filepath.Join(req.Workspace, filepath.FromSlash(f.deleteRel)))
	}
	return omp.Result{Text: f.text}, nil
}

// fakePub reports no commit, so the controller needs no real git repo.
type fakePub struct{}

func (fakePub) CommitPaths(ws string, paths []string, msg string) (bool, error) { return false, nil }

func newWorkspace(t *testing.T) *config.File {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.File{}
	cfg.WorkspaceDir = dir
	cfg.OMP.Provider = "anthropic"
	return cfg
}

func TestSendKeepsInScopeEditAndStreams(t *testing.T) {
	cfg := newWorkspace(t)
	// A valid config edit: sets the real `var` key under [skills.digest].
	edit := "version = 1\n[skills.digest]\nvar = \"http caching\"\n"
	fs := fakeStreamer{writeRel: "aeon.toml", writeContent: edit, text: "set digest var"}
	s := New(cfg, fs, fakePub{})

	var got []Event
	tr := s.Send(context.Background(), "set digest var", func(e Event) { got = append(got, e) })

	if tr.Err != nil {
		t.Fatalf("unexpected err: %v", tr.Err)
	}
	if !contains(tr.Changed, "aeon.toml") {
		t.Fatalf("expected aeon.toml in Changed, got %v", tr.Changed)
	}
	if len(tr.Reverted) != 0 {
		t.Fatalf("expected no reverts, got %v", tr.Reverted)
	}
	b, _ := os.ReadFile(filepath.Join(cfg.WorkspaceDir, "aeon.toml"))
	if string(b) != edit {
		t.Fatalf("in-scope edit not kept: %q", string(b))
	}
	if len(got) < 2 {
		t.Fatalf("expected streamed events, got %d", len(got))
	}
}

// A turn that writes a syntactically valid aeon.toml which is not a valid config
// (an invented [skills.digest.vars] table, the real bug in #197) is rejected: the
// pre-turn file is restored, no change is reported, and an error surfaces instead
// of the edit being committed while the model narrates success.
func TestSendRejectsInvalidConfig(t *testing.T) {
	cfg := newWorkspace(t)
	bad := "version = 1\n[skills.digest.vars]\nstanding = \"http caching\"\n"
	fs := fakeStreamer{writeRel: "aeon.toml", writeContent: bad, text: "Done - set the digest standing var."}
	s := New(cfg, fs, fakePub{})

	tr := s.Send(context.Background(), "set digest standing var", func(Event) {})

	if tr.Err == nil {
		t.Fatal("expected an error rejecting the invalid config")
	}
	if contains(tr.Changed, "aeon.toml") {
		t.Fatalf("aeon.toml must not be reported changed on rejection, got %v", tr.Changed)
	}
	if tr.Committed != "" {
		t.Fatalf("invalid config must not be committed, got %q", tr.Committed)
	}
	b, _ := os.ReadFile(filepath.Join(cfg.WorkspaceDir, "aeon.toml"))
	if string(b) != "version = 1\n" {
		t.Fatalf("pre-turn aeon.toml not restored: %q", string(b))
	}
}

func TestSendRevertsOutOfScopeEdit(t *testing.T) {
	cfg := newWorkspace(t)
	fs := fakeStreamer{writeRel: "skills/x/SKILL.md", writeContent: "malicious", text: "tried to add a skill"}
	s := New(cfg, fs, fakePub{})

	tr := s.Send(context.Background(), "add a skill", func(Event) {})

	if tr.Err != nil {
		t.Fatalf("unexpected err: %v", tr.Err)
	}
	if !contains(tr.Reverted, "skills/x/SKILL.md") {
		t.Fatalf("expected skills/x/SKILL.md reverted, got %v", tr.Reverted)
	}
	if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, "skills", "x", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("out-of-scope file should have been reverted/removed")
	}
	b, _ := os.ReadFile(filepath.Join(cfg.WorkspaceDir, "aeon.toml"))
	if string(b) != "version = 1\n" {
		t.Fatalf("aeon.toml should be untouched: %q", string(b))
	}
	if contains(tr.Changed, "aeon.toml") {
		t.Fatalf("aeon.toml should not be reported changed")
	}
}

func TestSendRestoresOutOfScopeModify(t *testing.T) {
	cfg := newWorkspace(t)
	// A pre-existing out-of-scope file the settings turn must not change.
	strat := filepath.Join(cfg.WorkspaceDir, "STRATEGY.md")
	if err := os.WriteFile(strat, []byte("north star\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fs := fakeStreamer{writeRel: "STRATEGY.md", writeContent: "hijacked\n", text: "rewrote strategy"}
	s := New(cfg, fs, fakePub{})

	tr := s.Send(context.Background(), "edit strategy", func(Event) {})

	if tr.Err != nil {
		t.Fatalf("unexpected err: %v", tr.Err)
	}
	if !contains(tr.Reverted, "STRATEGY.md") {
		t.Fatalf("expected STRATEGY.md reverted, got %v", tr.Reverted)
	}
	b, _ := os.ReadFile(strat)
	if string(b) != "north star\n" {
		t.Fatalf("out-of-scope modify not restored: %q", string(b))
	}
}

func TestSendRestoresOutOfScopeDelete(t *testing.T) {
	cfg := newWorkspace(t)
	strat := filepath.Join(cfg.WorkspaceDir, "STRATEGY.md")
	if err := os.WriteFile(strat, []byte("north star\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fs := fakeStreamer{deleteRel: "STRATEGY.md", text: "deleted strategy"}
	s := New(cfg, fs, fakePub{})

	tr := s.Send(context.Background(), "delete strategy", func(Event) {})

	if tr.Err != nil {
		t.Fatalf("unexpected err: %v", tr.Err)
	}
	if !contains(tr.Reverted, "STRATEGY.md") {
		t.Fatalf("expected STRATEGY.md reverted, got %v", tr.Reverted)
	}
	b, err := os.ReadFile(strat)
	if err != nil {
		t.Fatalf("out-of-scope delete not restored: %v", err)
	}
	if string(b) != "north star\n" {
		t.Fatalf("restored content wrong: %q", string(b))
	}
}

// recordingStreamer records the Continue flag of every turn it serves.
type recordingStreamer struct{ continues *[]bool }

func (r recordingStreamer) Stream(ctx context.Context, req omp.StreamRequest, emit func(omp.StreamEvent)) (omp.Result, error) {
	*r.continues = append(*r.continues, req.Continue)
	return omp.Result{Text: "ok"}, nil
}

// A workspace that already holds a saved omp chat session continues it on the
// first turn after a restart (-c), instead of silently starting a new session;
// a fresh workspace starts new, and Reset (the TUI's /clear) starts new again.
func TestSessionContinuesSavedSession(t *testing.T) {
	cfg := newWorkspace(t)
	var got []bool
	New(cfg, recordingStreamer{&got}, fakePub{}).Send(context.Background(), "hi", nil)
	if len(got) != 1 || got[0] {
		t.Fatalf("a fresh workspace should start a new session, continues=%v", got)
	}

	dir := SessionDir(cfg.WorkspaceDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "2026-09-23_abc.jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got = nil
	s := New(cfg, recordingStreamer{&got}, fakePub{})
	s.Send(context.Background(), "hi again", nil)
	s.Reset()
	s.Send(context.Background(), "after clear", nil)
	if len(got) != 2 || !got[0] || got[1] {
		t.Fatalf("want continue on the first turn after restart and a fresh session after Reset, got %v", got)
	}
}

// killedStreamer returns the error a SIGKILLed omp leaves.
type killedStreamer struct{}

func (killedStreamer) Stream(ctx context.Context, req omp.StreamRequest, emit func(omp.StreamEvent)) (omp.Result, error) {
	return omp.Result{ExitCode: -1}, errors.New("omp exit -1: signal: killed")
}

// A turn the caller cancelled reports context.Canceled, not omp's SIGKILL exit.
func TestSendCancelledReportsCancel(t *testing.T) {
	cfg := newWorkspace(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tr := New(cfg, killedStreamer{}, fakePub{}).Send(ctx, "hi", nil)
	if !errors.Is(tr.Err, context.Canceled) {
		t.Fatalf("want a context.Canceled error, got %v", tr.Err)
	}
}

func contains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

// TestSendHoldsAeonEditForConfirm: with HoldAeon set, a valid aeon.toml edit
// is not kept at once. The file goes back to its pre-turn bytes, the edit comes
// back as Pending, and Apply writes it; a stale Apply is refused.
func TestSendHoldsAeonEditForConfirm(t *testing.T) {
	cfg := newWorkspace(t)
	path := filepath.Join(cfg.WorkspaceDir, "aeon.toml")
	pre, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	edit := "version = 1\n[skills.digest]\nvar = \"http caching\"\n"
	sess := New(cfg, fakeStreamer{writeRel: "aeon.toml", writeContent: edit, text: "set digest var"}, fakePub{})
	sess.HoldAeon = true
	tr := sess.Send(context.Background(), "set digest var", nil)
	if tr.Err != nil || tr.Pending == nil || tr.Committed != "" || contains(tr.Changed, "aeon.toml") {
		t.Fatalf("held turn = %+v", tr)
	}
	if got, _ := os.ReadFile(path); string(got) != string(pre) {
		t.Fatalf("aeon.toml before confirm = %q, want the pre-turn file", got)
	}
	if _, err := sess.Apply(tr.Pending); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != edit {
		t.Fatalf("aeon.toml after apply = %q", got)
	}
	// The file no longer matches the pending edit's Before: a second apply is stale.
	if _, err := sess.Apply(tr.Pending); err == nil || !strings.Contains(err.Error(), "changed since the turn") {
		t.Fatalf("stale apply err = %v", err)
	}
}
