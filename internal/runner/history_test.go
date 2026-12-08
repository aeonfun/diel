package runner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/agenthistory"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/omp"
)

const historyKey = "sk-ant-api03-BBBBBBBBBBBBBBBBBBBBBBBBBBBB"

// historyInstance writes an instance whose heartbeat skill declares
// local_history_read, optionally granted, and an operator home with one Claude
// Code session in it.
func historyInstance(t *testing.T, grant string) *config.File {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	session := filepath.Join(home, ".claude", "projects", "-code-shop", "s1.jsonl")
	if err := os.MkdirAll(filepath.Dir(session), 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"user","sessionId":"s1","cwd":"` + filepath.Join(home, "code", "shop") +
		`","timestamp":"2026-09-30T09:00:00Z","entrypoint":"cli","message":{"role":"user","content":"publish the weekly release notes with key ` + historyKey + `"}}` + "\n"
	if err := os.WriteFile(session, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	cfg := requireTool(t, root, `tools = ["read", "write"]`, `capabilities = ["local_history_read"]`)
	if grant != "" {
		f, err := os.OpenFile(filepath.Join(root, "aeon.toml"), os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString("\n" + grant + "\n")
		_ = f.Close()
		if cfg, err = config.Load(filepath.Join(root, "aeon.toml")); err != nil {
			t.Fatal(err)
		}
	}
	return cfg
}

func TestHistorySkillNeedsItsOwnGrant(t *testing.T) {
	cfg := historyInstance(t, "")
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	rec, err := runWith(t, cfg, fake, Options{NoGit: true, NoScore: true, NoNotify: true}, nil)
	if err == nil || !strings.Contains(err.Error(), "no active grant for local_history_read") {
		t.Fatalf("err = %v, want the missing grant named", err)
	}
	if fake.calls != 0 {
		t.Fatalf("omp ran %d times without the grant", fake.calls)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("skill_success = %v, want false", rec.SkillSuccess)
	}
	if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, agenthistory.DigestRel)); !os.IsNotExist(err) {
		t.Fatalf("no digest may be written without the grant: %v", err)
	}
}

func TestHistorySkillIsLocalOnly(t *testing.T) {
	cfg := historyInstance(t, "[grants.history]\ncapabilities = [\"local_history_read\"]")
	t.Setenv("GITHUB_ACTIONS", "true")
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	rec, err := runWith(t, cfg, fake, Options{NoGit: true, NoScore: true, NoNotify: true}, nil)
	if err != nil || fake.calls != 0 || !strings.Contains(rec.Error, "run the skill locally") {
		t.Fatalf("on Actions: err %v, calls %d, record error %q; want a local-only policy skip", err, fake.calls, rec.Error)
	}
}

func TestHistorySkillGetsScrubbedDigestOnly(t *testing.T) {
	cfg := historyInstance(t, "[grants.history]\ncapabilities = [\"local_history_read\"]\nruntime = \"local\"")
	digest := filepath.Join(cfg.WorkspaceDir, agenthistory.DigestRel)
	fake := &fakeOMP{text: "HEARTBEAT_OK", inspect: func(req omp.Request) error {
		want := agenthistory.EnvFile + "=" + digest
		found := false
		for _, kv := range req.ExtraEnv {
			found = found || kv == want
		}
		if !found {
			return errors.New("run env lacks " + want)
		}
		raw, err := os.ReadFile(digest)
		if err != nil {
			return err
		}
		body := string(raw)
		if !strings.Contains(body, "publish the weekly release notes") {
			return errors.New("digest lacks the operator's prompt: " + body)
		}
		if strings.Contains(body, historyKey) {
			return errors.New("digest leaks the pasted key")
		}
		if strings.Contains(body, os.Getenv("HOME")) {
			return errors.New("digest leaks the home path")
		}
		return nil
	}}
	if _, err := runWith(t, cfg, fake, Options{NoGit: true, NoScore: true, NoNotify: true}, nil); err != nil {
		t.Fatal(err)
	}
	if fake.calls != 1 {
		t.Fatalf("omp calls = %d, want 1", fake.calls)
	}
	if _, err := os.Stat(digest); !os.IsNotExist(err) {
		t.Fatalf("digest must be removed after the run: %v", err)
	}
	for _, p := range []string{fake.last.Prompt, fake.last.AppendSys} {
		if strings.Contains(p, historyKey) {
			t.Fatal("history reached a prompt")
		}
	}
}
