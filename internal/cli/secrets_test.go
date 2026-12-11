package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/daemon"
	"github.com/aeonfun/diel/internal/scaffold"
	"github.com/aeonfun/diel/internal/secrets"
)

// fakeGH puts a gh on PATH that records each call's argv (one line per call)
// in <dir>/argv and the stdin of `gh secret set NAME` in <dir>/stdin.NAME,
// lists the repo secrets named in have, and says acme/engine is private.
func fakeGH(t *testing.T, have ...string) string {
	t.Helper()
	dir := t.TempDir()
	var list []string
	for _, n := range have {
		list = append(list, `{"name":"`+n+`"}`)
	}
	script := `#!/bin/sh
d="$(dirname "$0")"
echo "$*" >> "$d/argv"
case "$1 $2" in
  "secret list") echo '[` + strings.Join(list, ",") + `]' ;;
  "secret set") cat > "$d/stdin.$3" ;;
  "api repos/acme/engine") echo true ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

// secretsWorkspace scaffolds a workspace with an enabled Actions skill that
// lists POSTHOG_KEY (required) and RESEND_API_KEY (optional), and points the
// user config dir (daemon.env) at a temp dir.
func secretsWorkspace(t *testing.T, extraToml string) *config.File {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GITHUB_ACTIONS", "")
	for _, k := range []string{"POSTHOG_KEY", "RESEND_API_KEY", "DIEL_UPDATE_TOKEN", "DIEL_LANGFUSE_PUBLIC_KEY", "DIEL_LANGFUSE_SECRET_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_OAUTH_TOKEN", "ANTHROPIC_API_KEY"} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, true); err != nil {
		t.Fatal(err)
	}
	sd := filepath.Join(dir, "skills", "mailer")
	if err := os.MkdirAll(sd, 0o755); err != nil {
		t.Fatal(err)
	}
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
secrets = ["POSTHOG_KEY", "RESEND_API_KEY?", "TELEGRAM_BOT_TOKEN"]
`
	if err := os.WriteFile(filepath.Join(sd, "skill.toml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "SKILL.md"), []byte("# mailer\n\n## Do not\n\n- send mail\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "diel.toml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\n[skills.mailer]\nenabled = true\n" + extraToml); err != nil {
		t.Fatal(err)
	}
	f.Close()
	chdir(t, dir)
	cfg, err := loadCfg()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// push pipes each value to `gh secret set` on stdin: the value is never in
// gh's argv and never printed. The workflow then maps the skill's secrets.
func TestSecretsPushUsesStdinNeverArgv(t *testing.T) {
	cfg := secretsWorkspace(t, "")
	gh := fakeGH(t)
	const value = "placeholder-posthog-value"
	t.Setenv("POSTHOG_KEY", value)
	var out bytes.Buffer
	code, stderr := captureStderr(t, func() int {
		return secretsPush(cfg, []string{"POSTHOG_KEY", "--repo", "acme/inst", "--yes"}, strings.NewReader(""), &out)
	})
	if code != 0 {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, out.String(), stderr)
	}
	argv := readFile(t, filepath.Join(gh, "argv"))
	if strings.TrimSpace(argv) != "secret set POSTHOG_KEY --repo acme/inst" {
		t.Fatalf("gh argv = %q", argv)
	}
	if got := readFile(t, filepath.Join(gh, "stdin.POSTHOG_KEY")); got != value {
		t.Fatalf("gh stdin = %q", got)
	}
	if strings.Contains(argv+out.String()+stderr, value) {
		t.Fatal("the value reached argv or the output")
	}
	wf := readFile(t, secrets.WorkflowPath(cfg.WorkspaceDir))
	for _, want := range []string{"POSTHOG_KEY: ${{ secrets.POSTHOG_KEY }}", "RESEND_API_KEY: ${{ secrets.RESEND_API_KEY }}"} {
		if !strings.Contains(wf, want) {
			t.Fatalf("workflow does not map %q", want)
		}
	}
	if strings.Contains(wf, "TELEGRAM_BOT_TOKEN: ${{ secrets.TELEGRAM_BOT_TOKEN }}\n          # diel:skill-secrets end") {
		t.Fatal("a channel key landed in the skill block")
	}
}

// --missing pushes only what the repo lacks, here from the pass entry
// [secrets.pass] names; optional secrets with no value are skipped quietly.
func TestSecretsPushMissingFromPass(t *testing.T) {
	cfg := secretsWorkspace(t, "\n[secrets.pass]\nPOSTHOG_KEY = \"api/posthog\"\n")
	gh := fakeGH(t, "CLAUDE_CODE_OAUTH_TOKEN", "RESEND_API_KEY")
	passDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(passDir, "pass"), []byte("#!/bin/sh\n[ \"$1 $2\" = \"show api/posthog\" ] || exit 1\nprintf 'placeholder-from-pass\\nurl: x\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", passDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var out bytes.Buffer
	code, stderr := captureStderr(t, func() int {
		return secretsPush(cfg, []string{"--missing", "--from", "pass", "--repo", "acme/inst", "--yes"}, strings.NewReader(""), &out)
	})
	if code != 0 {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, out.String(), stderr)
	}
	argv := readFile(t, filepath.Join(gh, "argv"))
	if !strings.Contains(argv, "secret list --repo acme/inst --json name") || !strings.Contains(argv, "secret set POSTHOG_KEY --repo acme/inst") {
		t.Fatalf("gh argv = %q", argv)
	}
	if strings.Contains(argv, "secret set RESEND_API_KEY") || strings.Contains(argv, "secret set CLAUDE_CODE_OAUTH_TOKEN") {
		t.Fatalf("pushed a secret the repo already has: %q", argv)
	}
	if got := readFile(t, filepath.Join(gh, "stdin.POSTHOG_KEY")); got != "placeholder-from-pass" {
		t.Fatalf("gh stdin = %q (want the first line of the pass entry)", got)
	}
	if strings.Contains(out.String()+stderr, "placeholder-from-pass") {
		t.Fatal("the pass value was printed")
	}
}

// Naming a channel key is consent enough; --missing and --all still leave
// channel keys out without --channels.
func TestSecretsPushNamedChannelKey(t *testing.T) {
	cfg := secretsWorkspace(t, "")
	cfg.Channels.Telegram.Enabled = true
	gh := fakeGH(t)
	t.Setenv("TELEGRAM_BOT_TOKEN", "placeholder-telegram")
	var out bytes.Buffer
	code, stderr := captureStderr(t, func() int {
		return secretsPush(cfg, []string{"TELEGRAM_BOT_TOKEN", "--repo", "acme/inst", "--yes"}, strings.NewReader(""), &out)
	})
	if code != 0 || strings.Contains(out.String(), "nothing to push") {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, out.String(), stderr)
	}
	if got := readFile(t, filepath.Join(gh, "stdin.TELEGRAM_BOT_TOKEN")); got != "placeholder-telegram" {
		t.Fatalf("gh stdin = %q", got)
	}
	gh = fakeGH(t)
	out.Reset()
	captureStderr(t, func() int {
		return secretsPush(cfg, []string{"--all", "--repo", "acme/inst", "--yes"}, strings.NewReader(""), &out)
	})
	if _, err := os.Stat(filepath.Join(gh, "stdin.TELEGRAM_BOT_TOKEN")); !os.IsNotExist(err) {
		t.Fatal("--all pushed a channel key without --channels")
	}
	if !strings.Contains(out.String(), "pass --channels") {
		t.Fatalf("no --channels hint:\n%s", out.String())
	}
}

func TestSecretsStatusJSON(t *testing.T) {
	cfg := secretsWorkspace(t, "")
	fakeGH(t, "CLAUDE_CODE_OAUTH_TOKEN")
	t.Setenv("POSTHOG_KEY", "placeholder-status-value")
	var out bytes.Buffer
	code, _ := captureStderr(t, func() int { return secretsStatus(cfg, []string{"--repo", "acme/inst", "--json"}, &out) })
	if code != 1 {
		t.Fatalf("exit %d with a required secret missing on the repo\n%s", code, out.String())
	}
	if strings.Contains(out.String(), "placeholder-status-value") {
		t.Fatal("status printed a value")
	}
	var doc struct {
		Repo     string
		OK       bool
		Workflow bool
		Secrets  []secrets.Row
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	rows := map[string]secrets.Row{}
	for _, r := range doc.Secrets {
		rows[r.Name] = r
	}
	if doc.Repo != "acme/inst" || doc.OK || !doc.Workflow {
		t.Fatalf("doc = %+v", doc)
	}
	if r := rows["POSTHOG_KEY"]; r.RepoState != "missing" || r.WorkflowState != "no" || r.LocalState != "-" {
		t.Fatalf("POSTHOG_KEY = %+v", r)
	}
	if r := rows["ANTHROPIC_OAUTH_TOKEN"]; r.Secret != "CLAUDE_CODE_OAUTH_TOKEN" || r.RepoState != "set" || r.WorkflowState != "yes" {
		t.Fatalf("login = %+v", r)
	}
	var table bytes.Buffer
	secretsStatus(cfg, []string{"--repo", "acme/inst"}, &table)
	if !strings.Contains(table.String(), "NAME") || !strings.Contains(table.String(), "missing: POSTHOG_KEY") || !strings.Contains(table.String(), "fix: diel secrets push --missing") {
		t.Fatalf("table:\n%s", table.String())
	}
}

// set --store daemon merges one key into daemon.env, read from stdin, keeping
// the rest.
func TestSecretsSetMergesDaemonEnv(t *testing.T) {
	cfg := secretsWorkspace(t, "")
	if err := daemon.MergeEnv(cfg.WorkspaceDir, map[string]string{"TELEGRAM_BOT_TOKEN": "placeholder-kept"}); err != nil {
		t.Fatal(err)
	}
	in := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(in, []byte("placeholder-set-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(in)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	code, stderr := captureStderr(t, func() int { return secretsSet(cfg, []string{"ETHERSCAN_API_KEY", "--store", "daemon"}, f) })
	if code != 0 || strings.Contains(stderr, "placeholder-set-value") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if got := daemon.EnvFileValue(cfg.WorkspaceDir, "ETHERSCAN_API_KEY"); got != "placeholder-set-value" {
		t.Fatalf("stored %q", got)
	}
	if got := daemon.EnvFileValue(cfg.WorkspaceDir, "TELEGRAM_BOT_TOKEN"); got != "placeholder-kept" {
		t.Fatalf("set dropped another key: %q", got)
	}
	if fi, err := os.Stat(daemon.EnvPath(cfg.WorkspaceDir)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("daemon.env mode: %v %v", fi, err)
	}
}

// status lists MiniAeon repo secrets, and Aeon Next ones already set under
// their DIEL_* name, as leftovers with their rename, and a
// [cascade] openai-codex fallback as an optional login that its vault-login
// secret (DIEL_OAUTH_OPENAI_CODEX) satisfies.
func TestSecretsStatusLeftoversAndCascadeCodex(t *testing.T) {
	cfg := secretsWorkspace(t, "")
	cfg.Cascade.Order = []string{"anthropic", "openai-codex"}
	fakeGH(t, "CLAUDE_CODE_OAUTH_TOKEN", "MINIAEON_TELEGRAM_BOT_TOKEN", "MINIAEON_GH_GLOBAL", "DIEL_GH_GLOBAL", "AEON_GH_GLOBAL", "AEON_GIT_TOKEN", "AEON_FEE_BPS", "DIEL_FEE_BPS")
	var table bytes.Buffer
	captureStderr(t, func() int { return secretsStatus(cfg, []string{"--repo", "acme/inst"}, &table) })
	got := table.String()
	for _, want := range []string{
		"leftover: MINIAEON_GH_GLOBAL is a MiniAeon secret Diel never reads, and DIEL_GH_GLOBAL is set: remove it with `gh secret delete MINIAEON_GH_GLOBAL --repo acme/inst`",
		"leftover: MINIAEON_TELEGRAM_BOT_TOKEN is a MiniAeon secret Diel never reads: store the value as DIEL_TELEGRAM_BOT_TOKEN",
		"leftover: AEON_GH_GLOBAL is an Aeon Next secret Diel never reads, and DIEL_GH_GLOBAL is set: remove it with `gh secret delete AEON_GH_GLOBAL --repo acme/inst`",
		"OPENAI_CODEX_OAUTH_TOKEN (DIEL_TOKEN_OPENAI_CODEX)?",
		"cascade fallback openai-codex has no secret on acme/inst",
		"diel auth push-secret openai-codex --repo acme/inst` (DIEL_OAUTH_OPENAI_CODEX)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("table lacks %q:\n%s", want, got)
		}
	}
	// An AEON_* name with no DIEL_* twin may be the Aeon product's, and
	// AEON_FEE_* is never Diel's.
	for _, no := range []string{"leftover: AEON_GIT_TOKEN", "leftover: AEON_FEE_BPS"} {
		if strings.Contains(got, no) {
			t.Errorf("table has %q:\n%s", no, got)
		}
	}
	fakeGH(t, "CLAUDE_CODE_OAUTH_TOKEN", "DIEL_OAUTH_OPENAI_CODEX")
	table.Reset()
	captureStderr(t, func() int { return secretsStatus(cfg, []string{"--repo", "acme/inst"}, &table) })
	if got := table.String(); !strings.Contains(got, "set (DIEL_OAUTH_OPENAI_CODEX)") || strings.Contains(got, "cascade fallback") || strings.Contains(got, "leftover") {
		t.Fatalf("seeded codex login not counted:\n%s", got)
	}
}
