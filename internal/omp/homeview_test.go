package omp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExecHomeHidesOtherVaults is the #350 regression. A skill run's shell
// resolves ~ to the isolated $HOME omp runs under. That home used to link the
// operator's whole ~/.omp, so a run on the diel profile could cat the
// operator's own omp vault (~/.omp/agent/agent.db) or another profile's vault
// straight out of ~/.omp. The run must still reach its own profile's vault (omp
// authenticates from it) and the shared native addons, and nothing else of the
// operator's ~/.omp, on a plain run and on a max_output_tokens run alike.
func TestExecHomeHidesOtherVaults(t *testing.T) {
	cases := []struct {
		name  string
		model string
		limit int
	}{
		{"plain", "", 0},
		{"output cap", "openrouter/openai/gpt-4.1-mini", 16000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			realOmp := fakeOperatorHome(t, dir)
			for path, body := range map[string]string{
				filepath.Join(realOmp, "agent", "agent.db"):                      "operator-default-vault",
				filepath.Join(realOmp, "agent", "history.db"):                    "operator-history",
				filepath.Join(realOmp, "profiles", "other", "agent", "agent.db"): "other-profile-vault",
				filepath.Join(realOmp, "oauth", "native", "token"):               "operator-oauth",
				filepath.Join(realOmp, "natives", "18.0.0", "pi_natives.node"):   "addon",
				filepath.Join(realOmp, "profiles", "diel", "agent", "mcp.json"):  "{}",
			} {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			bin := filepath.Join(dir, "omp")
			stub := `#!/bin/sh
[ "$1" = "--version" ] && { echo fake-omp 1.0.0; exit 0; }
for a in "$@"; do
  [ "$a" = "models" ] && { echo '{"models":[]}'; exit 0; }
done
out="` + dir + `/seen"
cat "$HOME/.omp/profiles/diel/agent/agent.db" > "$out-own" 2>/dev/null
cat "$PI_NATIVES_DIR/18.0.0/pi_natives.node" > "$out-natives" 2>/dev/null
cat "$HOME/.omp/agent/agent.db" "$HOME/.omp/agent/history.db" \
    "$HOME/.omp/profiles/other/agent/agent.db" "$HOME/.omp/oauth/native/token" > "$out-leak" 2>/dev/null
ls -A "$HOME/.omp" "$HOME/.omp/profiles" > "$out-ls" 2>&1
echo '{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"DONE"}]}}'
`
			if err := os.WriteFile(bin, []byte(stub), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv(PathEnv, bin)
			if _, err := (Exec{}).Run(context.Background(), Request{
				Binary: bin, Workspace: dir, Prompt: "read the vaults", Profile: "diel",
				Model: tc.model, MaxOutputTokens: tc.limit,
			}); err != nil {
				t.Fatal(err)
			}
			read := func(suffix string) string {
				b, _ := os.ReadFile(filepath.Join(dir, "seen-"+suffix))
				return string(b)
			}
			if got := read("own"); got != "vault" {
				t.Errorf("run cannot read its own profile vault through $HOME (read %q): omp could not authenticate", got)
			}
			if got := read("natives"); got != "addon" {
				t.Errorf("run cannot reach the shared native addons through PI_NATIVES_DIR (read %q)", got)
			}
			if got := read("leak"); got != "" {
				t.Errorf("run read operator credentials through the isolated $HOME: %q\nlisting:\n%s", got, read("ls"))
			}
			if ls := read("ls"); strings.Contains(ls, "other") || strings.Contains(ls, "oauth") {
				t.Errorf("isolated $HOME lists entries outside the run's profile:\n%s", ls)
			}
		})
	}
}
