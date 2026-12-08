package omp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A token omp refreshes during a chat turn was not in the pre-turn redaction
// list, so it reached the saved session transcript and the returned text in the
// clear (#397). The post-turn union masks it.
func TestStreamRedactsTokenRefreshedDuringTurn(t *testing.T) {
	for name, old := range map[string]string{"vault had a token": "vault-token-before-turn-1234", "vault was empty": ""} {
		t.Run(name, func(t *testing.T) { streamRefreshCase(t, old) })
	}
}

func streamRefreshCase(t *testing.T, old string) {
	refreshEvery = 0
	t.Cleanup(func() { refreshEvery = 500 * time.Millisecond })
	const fresh = "vault-token-refreshed-mid-turn-5678"
	dir := t.TempDir()
	isolateOMPResolution(t)
	home := filepath.Join(dir, "home")
	agent := filepath.Join(home, ".omp", "profiles", "aeon", "agent")
	if err := os.MkdirAll(agent, 0o755); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(agent, "agent.db")
	if err := os.WriteFile(db, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "current-token")
	if err := os.WriteFile(token, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", filepath.Join(dir, "tmp"))
	if err := os.MkdirAll(filepath.Join(dir, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The fake sqlite3 reports whatever token the vault currently holds.
	sqlite := "#!/bin/sh\nprintf '[{\"data\":\"{\\\\\"access_token\\\\\":\\\\\"%s\\\\\"}\"}]\\n' \"$(cat " + token + ")\"\n"
	writeFakeSQLite(t, filepath.Join(dir, "sqlite3"), sqlite)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	sessions := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	// The fake omp refreshes the token mid-turn (new vault value, agent.db
	// rewritten so the cache sees the change), then echoes it in the session
	// file and in its reply.
	bin := filepath.Join(dir, "omp")
	stub := `#!/bin/sh
[ "$1" = "--version" ] && { echo fake-omp; exit 0; }
printf '%s' '` + fresh + `' > '` + token + `'
printf 'v2-longer' > '` + db + `'
printf '{"role":"assistant","text":"%s"}\n' '` + fresh + `' > '` + sessions + `/turn.jsonl'
printf '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"refreshed %s"}]}}\n' '` + fresh + `'
printf '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"token is %s"}]}]}\n' '` + fresh + `'
`
	if err := os.WriteFile(bin, []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	var streamed strings.Builder
	res, err := (Exec{}).Stream(context.Background(), StreamRequest{
		Binary:     bin,
		Workspace:  dir,
		Profile:    "aeon",
		Prompt:     "hi",
		SessionDir: sessions,
	}, func(ev StreamEvent) { streamed.WriteString(ev.Text) })
	if err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(filepath.Join(sessions, "turn.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(streamed.String(), Redacted) {
		t.Fatalf("no streamed text carried the token, so the live path was not exercised: %q", streamed.String())
	}
	// A turn saved from its streamed draft (no final answer) must be masked too.
	for name, got := range map[string]string{"result": res.Text, "raw": string(res.RawJSONL), "session": string(saved), "streamed": streamed.String()} {
		if strings.Contains(got, fresh) || !strings.Contains(got, Redacted) {
			t.Fatalf("%s kept the refreshed token: %q", name, got)
		}
	}
}
