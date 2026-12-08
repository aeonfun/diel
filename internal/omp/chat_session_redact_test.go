package omp

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const chatSessionSecret = "sk-or-v1-0123456789abcdefghij0123456789"

func TestStreamRedactsSplitTextAndPersistedSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "omp")
	first := "key " + chatSessionSecret[:20]
	full := "key " + chatSessionSecret
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo 'omp/18.1.22'
  exit 0
fi
session=''
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--session-dir" ]; then
    session="$2"
    shift 2
    continue
  fi
  shift
done
mkdir -p "$session"
printf '%s\n' '` + full + `' > "$session/session.jsonl"
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"` + first + `"}]}}'
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"` + full + `"}]}}'
printf '%s\n' '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"` + full + `"}]}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(PathEnv, bin)
	t.Setenv("OPENROUTER_API_KEY", chatSessionSecret)
	sessionDir := filepath.Join(dir, "sessions")
	var text strings.Builder
	res, err := (Exec{}).Stream(context.Background(), StreamRequest{
		Binary:     bin,
		Workspace:  dir,
		SessionDir: sessionDir,
		EnvSpec:    EnvSpec{Providers: []string{"openrouter"}},
		Prompt:     "hello",
	}, func(ev StreamEvent) {
		if ev.Kind == "text" {
			text.WriteString(ev.Text)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text.String(), chatSessionSecret) || !strings.Contains(text.String(), Redacted) {
		t.Fatalf("streamed text was not redacted across deltas: %q", text.String())
	}
	if strings.Contains(res.Text, chatSessionSecret) {
		t.Fatalf("result contains credential: %q", res.Text)
	}
	b, err := os.ReadFile(filepath.Join(sessionDir, "session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), chatSessionSecret) || !strings.Contains(string(b), Redacted) {
		t.Fatalf("persisted session was not redacted: %q", b)
	}
}
