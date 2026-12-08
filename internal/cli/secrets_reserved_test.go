package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/secrets"
)

// A skill that lists reserved env names (#516) gets none of them pushed by
// `secrets push --missing` (the operator's own PATH or HOME would become repo
// secrets) or mapped into the workflow, while an engine secret named on the
// command line, AEON_UPDATE_TOKEN, is still pushed.
func TestSecretsPushSkipsReservedSkillSecrets(t *testing.T) {
	cfg := secretsWorkspace(t, "")
	manifest := `name = "mailer"
entrypoint = "SKILL.md"
runtime = "actions"
role = "verifier"
risk = "low"
model = "small"
write_scope = "own-memory"
feedback_mode = "none"
on_missed_run = "catch_up"
capabilities = []
tools = ["read"]
secrets = ["FAKE_API_KEY", "PATH", "HOME", "RUNNER_TEMP", "AEON_JOB_DEADLINE", "GIT_DIR", "NODE_OPTIONS"]
`
	if err := os.WriteFile(filepath.Join(cfg.WorkspaceDir, "skills", "mailer", "skill.toml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	gh := fakeGH(t)
	t.Setenv("FAKE_API_KEY", "placeholder-fake")
	t.Setenv("RUNNER_TEMP", "/tmp/placeholder-runner")
	t.Setenv("AEON_JOB_DEADLINE", "1700000000")
	t.Setenv("GIT_DIR", "/tmp/placeholder-git")
	t.Setenv("NODE_OPTIONS", "--placeholder")
	var out bytes.Buffer
	// It exits 1 for the engine and login keys this machine has no value
	// for; what it pushed is what counts.
	code, stderr := captureStderr(t, func() int {
		return secretsPush(cfg, []string{"--missing", "--repo", "acme/inst", "--yes"}, strings.NewReader(""), &out)
	})
	if code > 1 {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, out.String(), stderr)
	}
	argv := readFile(t, filepath.Join(gh, "argv"))
	for _, n := range []string{"PATH", "HOME", "RUNNER_TEMP", "AEON_JOB_DEADLINE", "GIT_DIR", "NODE_OPTIONS"} {
		if strings.Contains(argv, "secret set "+n+" ") {
			t.Fatalf("pushed reserved %s:\n%s", n, argv)
		}
	}
	if !strings.Contains(argv, "secret set FAKE_API_KEY ") {
		t.Fatalf("the skill's own secret was not pushed:\n%s", argv)
	}
	wf := readFile(t, secrets.WorkflowPath(cfg.WorkspaceDir))
	for _, n := range []string{"PATH", "HOME", "RUNNER_TEMP", "AEON_JOB_DEADLINE", "GIT_DIR", "NODE_OPTIONS"} {
		if strings.Contains(wf, n+": ${{ secrets."+n+" }}") {
			t.Fatalf("workflow maps reserved %s", n)
		}
	}
	if !strings.Contains(wf, "FAKE_API_KEY: ${{ secrets.FAKE_API_KEY }}") {
		t.Fatal("workflow does not map FAKE_API_KEY")
	}

	t.Setenv("AEON_UPDATE_TOKEN", "placeholder-update")
	code, stderr = captureStderr(t, func() int {
		return secretsPush(cfg, []string{"AEON_UPDATE_TOKEN", "--repo", "acme/inst", "--yes"}, strings.NewReader(""), &out)
	})
	if code != 0 {
		t.Fatalf("engine secret: exit %d\nstdout: %s\nstderr: %s", code, out.String(), stderr)
	}
	if got := readFile(t, filepath.Join(gh, "stdin.AEON_UPDATE_TOKEN")); got != "placeholder-update" {
		t.Fatalf("gh stdin = %q", got)
	}
}
