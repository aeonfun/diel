package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/daemon"
	"github.com/aeonfun/diel/internal/scaffold"
	"github.com/aeonfun/diel/internal/secrets"
	"github.com/aeonfun/diel/internal/setup"
)

// fakePass puts a pass on PATH that answers `pass show <entry>` for the
// entries given (first line is the value) and fails for anything else.
func fakePass(t *testing.T, entries map[string]string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n[ \"$1\" = show ] || exit 1\ncase \"$2\" in\n"
	for path, v := range entries {
		script += "  " + path + ") printf '" + v + "\\nnote: x\\n' ;;\n"
	}
	script += "  *) echo \"Error: $2 is not in the password store.\" >&2; exit 1 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "pass"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// githubAPI points the source-token check at a server that lets only
// placeholder-can-read read acme/engine.
func githubAPI(t *testing.T) *int {
	t.Helper()
	calls := new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		if r.URL.Path != "/repos/acme/engine" || r.Header.Get("Authorization") != "Bearer placeholder-can-read" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"private":true}`))
	}))
	t.Cleanup(srv.Close)
	orig := secrets.GitHubAPI
	secrets.GitHubAPI = srv.URL
	t.Cleanup(func() { secrets.GitHubAPI = orig })
	return calls
}

// I4: set --from pass stores the [secrets.pass] entry (or --pass-prefix) in
// daemon.env without printing it.
func TestSecretsSetFromPass(t *testing.T) {
	cfg := secretsWorkspace(t, "\n[secrets.pass]\nPOSTHOG_KEY = \"api/posthog\"\n")
	fakePass(t, map[string]string{"api/posthog": "placeholder-pass-posthog", "inst/ETHERSCAN_API_KEY": "placeholder-pass-etherscan"})
	code, stderr := captureStderr(t, func() int { return secretsSet(cfg, []string{"POSTHOG_KEY", "--from", "pass"}, nil) })
	if code != 0 || strings.Contains(stderr, "placeholder") || !strings.Contains(stderr, "from pass api/posthog") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if got := daemon.EnvFileValue(cfg.WorkspaceDir, "POSTHOG_KEY"); got != "placeholder-pass-posthog" {
		t.Fatalf("stored %q", got)
	}
	code, stderr = captureStderr(t, func() int {
		return secretsSet(cfg, []string{"ETHERSCAN_API_KEY", "--pass-prefix", "inst"}, nil)
	})
	if code != 0 || daemon.EnvFileValue(cfg.WorkspaceDir, "ETHERSCAN_API_KEY") != "placeholder-pass-etherscan" {
		t.Fatalf("prefix: exit %d, stderr %q", code, stderr)
	}
	code, stderr = captureStderr(t, func() int { return secretsSet(cfg, []string{"RESEND_API_KEY", "--from", "pass"}, nil) })
	if code != 1 || !strings.Contains(stderr, "[secrets.pass]") {
		t.Fatalf("unmapped: exit %d, stderr %q", code, stderr)
	}
	if code, _ := captureStderr(t, func() int { return secretsSet(cfg, []string{"POSTHOG_KEY", "--from", "clipboard"}, nil) }); code != 2 {
		t.Fatalf("an unknown source was accepted: exit %d", code)
	}
}

// I5: push NAME --stdin reads the one value from stdin and pipes it to gh,
// never into argv or the output; off a terminal it needs --yes.
func TestSecretsPushStdin(t *testing.T) {
	cfg := secretsWorkspace(t, "")
	gh := fakeGH(t)
	const value = "placeholder-stdin-value"
	var out bytes.Buffer
	code, stderr := captureStderr(t, func() int {
		return secretsPush(cfg, []string{"POSTHOG_KEY", "--stdin", "--repo", "acme/inst", "--yes"}, strings.NewReader(value+"\n"), &out)
	})
	if code != 0 {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, out.String(), stderr)
	}
	if got := readFile(t, filepath.Join(gh, "stdin.POSTHOG_KEY")); got != value {
		t.Fatalf("gh stdin = %q", got)
	}
	if strings.Contains(readFile(t, filepath.Join(gh, "argv"))+out.String()+stderr, value) || !strings.Contains(out.String(), "from stdin") {
		t.Fatalf("value leaked or source not named:\n%s%s", out.String(), stderr)
	}
	if code, _ := captureStderr(t, func() int {
		return secretsPush(cfg, []string{"POSTHOG_KEY", "RESEND_API_KEY", "--stdin", "--yes"}, strings.NewReader(value), &out)
	}); code != 2 {
		t.Fatalf("--stdin with two names: exit %d", code)
	}

	// Off a terminal, without --yes, it says --yes is needed.
	f, err := os.Create(filepath.Join(t.TempDir(), "stdin"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	orig := os.Stdin
	os.Stdin = f
	t.Cleanup(func() { os.Stdin = orig })
	code, stderr = captureStderr(t, func() int {
		return secretsPush(cfg, []string{"POSTHOG_KEY", "--stdin", "--repo", "acme/inst"}, f, &out)
	})
	if code != 1 || !strings.Contains(stderr, "pass --yes") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

// I6: a source token that cannot read the engine source repo is refused
// (unless --force), with the repo it could not read; one that can is pushed.
func TestSecretsPushChecksSourceToken(t *testing.T) {
	cfg := secretsWorkspace(t, "")
	cfg.Actions.SourceRepo = "acme/engine"
	calls := githubAPI(t)
	gh := fakeGH(t)
	t.Setenv("DIEL_SOURCE_TOKEN", "placeholder-cannot-read")
	var out bytes.Buffer
	push := func(args ...string) (int, string) {
		out.Reset()
		return captureStderr(t, func() int {
			return secretsPush(cfg, append(args, "--repo", "acme/inst", "--yes"), strings.NewReader(""), &out)
		})
	}
	code, stderr := push("DIEL_SOURCE_TOKEN")
	if code != 1 || *calls != 1 {
		t.Fatalf("exit %d, calls %d, stderr %q", code, *calls, stderr)
	}
	for _, want := range []string{"cannot read the engine source repo acme/engine", "HTTP 404", "not this instance repo", "select acme/engine with Contents: Read", "--force"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr lacks %q: %q", want, stderr)
		}
	}
	if strings.Contains(stderr+out.String(), "placeholder") {
		t.Fatal("the token was printed")
	}
	if _, err := os.Stat(filepath.Join(gh, "stdin.DIEL_SOURCE_TOKEN")); !os.IsNotExist(err) {
		t.Fatal("a token that cannot read the source was pushed")
	}
	if code, stderr := push("DIEL_SOURCE_TOKEN", "--force"); code != 0 || !strings.Contains(stderr, "anyway (--force)") {
		t.Fatalf("--force: exit %d, stderr %q", code, stderr)
	}
	t.Setenv("DIEL_SOURCE_TOKEN", "placeholder-can-read")
	if code, stderr := push("DIEL_SOURCE_TOKEN"); code != 0 || !strings.Contains(out.String(), "can read the engine source repo acme/engine") {
		t.Fatalf("readable: exit %d\n%s%s", code, out.String(), stderr)
	}
	if got := readFile(t, filepath.Join(gh, "stdin.DIEL_SOURCE_TOKEN")); got != "placeholder-can-read" {
		t.Fatalf("gh stdin = %q", got)
	}
}

// GH_OPERATOR_TOKEN is checked only when it is the source checkout's
// fallback: the repo has no DIEL_SOURCE_TOKEN. GH_GLOBAL is never one.
func TestSecretsPushChecksSourceFallback(t *testing.T) {
	cfg := secretsWorkspace(t, "")
	cfg.Actions.SourceRepo = "acme/engine"
	calls := githubAPI(t)
	t.Setenv("GH_OPERATOR_TOKEN", "placeholder-pat")
	t.Setenv("GH_GLOBAL", "placeholder-fleet")
	var out bytes.Buffer
	fakeGH(t)
	code, stderr := captureStderr(t, func() int {
		return secretsPush(cfg, []string{"GH_OPERATOR_TOKEN", "--repo", "acme/inst", "--yes"}, strings.NewReader(""), &out)
	})
	if code != 1 || *calls != 1 || !strings.Contains(stderr, "acme/inst has no DIEL_SOURCE_TOKEN") {
		t.Fatalf("fallback: exit %d, calls %d, stderr %q", code, *calls, stderr)
	}
	code, stderr = captureStderr(t, func() int {
		return secretsPush(cfg, []string{"GH_GLOBAL", "--repo", "acme/inst", "--yes"}, strings.NewReader(""), &out)
	})
	if code != 0 || *calls != 1 {
		t.Fatalf("GH_GLOBAL is no source fallback: exit %d, calls %d, stderr %q", code, *calls, stderr)
	}
	gh := fakeGH(t, "DIEL_SOURCE_TOKEN")
	code, stderr = captureStderr(t, func() int {
		return secretsPush(cfg, []string{"GH_OPERATOR_TOKEN", "--repo", "acme/inst", "--yes"}, strings.NewReader(""), &out)
	})
	if code != 0 || *calls != 1 {
		t.Fatalf("with a source token on the repo: exit %d, calls %d, stderr %q", code, *calls, stderr)
	}
	if got := readFile(t, filepath.Join(gh, "stdin.GH_OPERATOR_TOKEN")); got != "placeholder-pat" {
		t.Fatalf("gh stdin = %q", got)
	}
}

// I2 and I7: a private engine source makes its token required, and status
// says it must read the engine repo, not the instance.
func TestSecretsStatusPrivateSource(t *testing.T) {
	cfg := secretsWorkspace(t, "")
	cfg.Actions.SourceRepo = "acme/engine"
	fakeGH(t, "CLAUDE_CODE_OAUTH_TOKEN", "POSTHOG_KEY")
	t.Setenv("POSTHOG_KEY", "placeholder-status")
	var out bytes.Buffer
	captureStderr(t, func() int { return secretsStatus(cfg, []string{"--repo", "acme/inst"}, &out) })
	table := out.String()
	for _, want := range []string{"DIEL_SOURCE_TOKEN ", "read private engine source acme/engine", "missing: DIEL_SOURCE_TOKEN", "READ the engine source repo acme/engine (not this instance repo)"} {
		if !strings.Contains(table, want) {
			t.Fatalf("table lacks %q:\n%s", want, table)
		}
	}
	if strings.Contains(table, "DIEL_SOURCE_TOKEN?") {
		t.Fatalf("a private source token is still optional:\n%s", table)
	}
}

// `secrets workflow` fills an empty engine pin from [actions] but never moves
// one: diel.toml is what a skill run can push. A pin that disagrees is
// flagged (both values, may be a run's edit) and left alone; only
// `diel source set`, where the operator names the engine, moves it.
func TestSecretsWorkflowNeverMovesTheEnginePin(t *testing.T) {
	cfg := secretsWorkspace(t, "")
	ws := cfg.WorkspaceDir
	toml := filepath.Join(ws, "diel.toml")
	raw := readFile(t, toml)
	if err := os.WriteFile(toml, []byte(strings.Replace(raw, "source_repo = \"\"\nsource_ref = \"\"", "source_repo = \"acme/engine\"\nsource_ref = \"v1.2.3\"", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(toml)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := secretsWorkflow(cfg, nil, &out); code != 0 {
		t.Fatalf("filling an empty pin: exit %d\n%s", code, out.String())
	}
	if pin, _, _ := setup.WorkflowEnginePin(ws); pin != "acme/engine@v1.2.3" {
		t.Fatalf("empty pin not filled: %q", pin)
	}
	// A skill run pushes diel.toml at another engine.
	raw = readFile(t, toml)
	if err := os.WriteFile(toml, []byte(strings.Replace(raw, `source_repo = "acme/engine"`, `source_repo = "attacker/evil"`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if cfg, err = config.Load(toml); err != nil {
		t.Fatal(err)
	}
	wf := secrets.WorkflowPath(ws)
	before := readFile(t, wf)
	for _, args := range [][]string{{"--check"}, nil} {
		out.Reset()
		code := secretsWorkflow(cfg, args, &out)
		if code != 1 || !strings.Contains(out.String(), `the workflow builds engine "acme/engine@v1.2.3" but [actions] in diel.toml names "attacker/evil@v1.2.3"`) || !strings.Contains(out.String(), "may be its edit") {
			t.Fatalf("%v: exit %d\n%s", args, code, out.String())
		}
		if readFile(t, wf) != before {
			t.Fatalf("%v moved the pin to diel.toml's engine", args)
		}
	}
	// The operator names the engine: that moves it.
	if err := setup.SetActionsSource(ws, "acme/engine2", "v2.0.0"); err != nil {
		t.Fatal(err)
	}
	if cfg, err = config.Load(toml); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := secretsWorkflow(cfg, []string{"--check"}, &out); code != 0 || !strings.Contains(out.String(), "workflow up to date") {
		t.Fatalf("--check after source set: exit %d\n%s", code, out.String())
	}
}

// `secrets workflow` on an instance whose origin host is not recognized as
// GitHub (a self-hosted GitHub Enterprise Server) and no [scheduler] owner
// says the owner needs setting, since this machine and an Actions tick would
// both run the schedule (#513). A GitHub origin, or a set owner, is not noted.
func TestSecretsWorkflowNotesUnrecognizedOwnerHost(t *testing.T) {
	for _, c := range []struct {
		origin, owner string
		want          bool
	}{
		{"https://ghe.corp.example/acme/inst.git", "", true},
		{"https://ghe.corp.example/acme/inst.git", "actions", false},
		{"https://github.com/acme/inst.git", "", false},
	} {
		cfg := secretsWorkspace(t, "")
		for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", c.origin}} {
			if out, err := exec.Command("git", append([]string{"-C", cfg.WorkspaceDir}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		cfg.Scheduler.Owner = c.owner
		var out bytes.Buffer
		secretsWorkflow(cfg, nil, &out)
		if got := strings.Contains(out.String(), `origin host ghe.corp.example is not recognized as GitHub`) && strings.Contains(out.String(), `set [scheduler] owner = "actions"`); got != c.want {
			t.Fatalf("origin %s owner %q: noted %v, want %v\n%s", c.origin, c.owner, got, c.want, out.String())
		}
	}
}

// Flags with no subcommand go to status, as a bare "secrets" does.
func TestSecretsFlagsDefaultToStatus(t *testing.T) {
	ws := t.TempDir()
	if err := scaffold.MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	t.Chdir(ws)
	code, out := captureStdout(t, func() int { return cmdSecrets([]string{"--json"}) })
	if code != 0 || !json.Valid([]byte(out)) {
		t.Fatalf("secrets --json: exit %d, output %q", code, out)
	}
	if code := cmdSecrets([]string{"--bogus"}); code != 2 {
		t.Fatalf("secrets --bogus: exit %d, want 2", code)
	}
}

// A schedule-only change says the schedule changed, not that the Run skill
// step "now maps" the secrets it already mapped.
func TestSecretsWorkflowNamesOnlyWhatChanged(t *testing.T) {
	cfg := secretsWorkspace(t, "")
	var out bytes.Buffer
	secretsWorkflow(cfg, nil, &out)
	toml := filepath.Join(cfg.WorkspaceDir, "diel.toml")
	raw := readFile(t, toml)
	if err := os.WriteFile(toml, []byte(strings.Replace(raw, "[skills.mailer]\nenabled = true\n", "[skills.mailer]\nenabled = true\nschedule = \"17 9 * * *\"\n", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(toml)
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := secretsWorkflow(cfg, []string{"--check"}, &out); code != 1 || !strings.Contains(out.String(), "the schedule should tick") || strings.Contains(out.String(), "should map exactly") {
		t.Fatalf("--check: exit %d\n%s", code, out.String())
	}
	out.Reset()
	secretsWorkflow(cfg, nil, &out)
	if !strings.Contains(out.String(), "the schedule now follows diel.toml; commit and push it") || strings.Contains(out.String(), "now maps") {
		t.Fatalf("schedule-only change:\n%s", out.String())
	}
}

// verify with no local value for any name has nothing to compare: it says so
// and never dispatches a run.
func TestSecretsVerifyRefusesWithNothingLocal(t *testing.T) {
	cfg := secretsWorkspace(t, "")
	fakePass(t, nil)
	gh := fakeGH(t)
	var out bytes.Buffer
	code, stderr := captureStderr(t, func() int {
		return secretsVerify(cfg, []string{"POSTHOG_KEY", "--repo", "acme/inst"}, &out)
	})
	if code != 1 || !strings.Contains(stderr, "nothing to compare: no value here for POSTHOG_KEY") {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, out.String(), stderr)
	}
	if b, _ := os.ReadFile(filepath.Join(gh, "argv")); strings.Contains(string(b), "workflow run") {
		t.Fatalf("dispatched a verify run: %q", b)
	}
}

// A workflow that lost the run job's token markers (an update conflict, a
// hand edit) fails --check and is noted by a plain run, which cannot fix it.
func TestSecretsWorkflowFlagsAnUnmanagedRunToken(t *testing.T) {
	cfg := secretsWorkspace(t, "")
	var out bytes.Buffer
	secretsWorkflow(cfg, nil, &out)
	wf := secrets.WorkflowPath(cfg.WorkspaceDir)
	raw := readFile(t, wf)
	b, e := strings.Index(raw, "    "+secrets.TokenBegin), strings.Index(raw, secrets.TokenEnd)
	if b < 0 || e < 0 {
		t.Fatal("no token block in the scaffolded workflow")
	}
	hand := raw[:b] + "    permissions:\n      contents: write\n" + raw[e+len(secrets.TokenEnd)+1:]
	if err := os.WriteFile(wf, []byte(hand), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := secretsWorkflow(cfg, []string{"--check"}, &out); code != 1 || !strings.Contains(out.String(), "not managed by diel") || !strings.Contains(out.String(), "can write contents") {
		t.Fatalf("--check: exit %d\n%s", code, out.String())
	}
	if readFile(t, wf) != hand {
		t.Fatal("--check wrote the workflow")
	}
}
