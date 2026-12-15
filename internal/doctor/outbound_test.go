package doctor

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/daemon"
	"github.com/aeonfun/diel/internal/secrets"
	"github.com/aeonfun/diel/internal/skill"
)

func TestOutboundFindings(t *testing.T) {
	ws := t.TempDir()
	scanner := &skill.Skill{Name: "vuln-scanner", Enabled: true, Runtime: "local", Dir: filepath.Join(ws, "packs", "security", "skills", "vuln-scanner")}
	list := []*skill.Skill{scanner}

	// Default (off): an ok line, and no stray credential warning when none set.
	cfg := &config.File{WorkspaceDir: ws}
	if f := outboundFindings(cfg, list, "darwin"); !has(f, "ok", "outbound = \"off\"") {
		t.Fatalf("default off should report ok:\n%s", msgs(f))
	}

	// off but a PAT present: a notable-but-harmless warning, with the sandbox tip on macOS.
	t.Setenv("GH_GLOBAL", "ghp-some-pat-value")
	if f := outboundFindings(cfg, list, "darwin"); !has(f, "warn", "GH_GLOBAL") || !has(f, "warn", "sandbox") {
		t.Fatalf("off with a PAT set should warn and suggest the sandbox:\n%s", msgs(f))
	}

	// on: warns, and names security skills as maintainer-reaching.
	cfg.Security.Outbound = "on"
	if f := outboundFindings(cfg, list, "darwin"); !has(f, "warn", "outbound = \"on\"") || !has(f, "warn", "maintainers") {
		t.Fatalf("on should warn that security skills can reach maintainers:\n%s", msgs(f))
	}
}

// approve: says runs stay stage-only, names the dispatcher's credentials and
// that skill runs never get them, and warns about a missing grant, an
// untargeted one, Telegram off, and an Actions workflow without the
// dispatch step.
func TestOutboundApproveFindings(t *testing.T) {
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	cfg.Security.Outbound = "approve"
	cfg.Scheduler.Owner = "actions"
	t.Setenv("GH_GLOBAL", "")
	f := outboundFindings(cfg, nil, "darwin")
	for _, want := range [][2]string{
		{"ok", "stage-only"},
		{"warn", "outbound_send"},
		{"warn", "[channels.telegram] is off"},
		{"warn", "workflow"},
	} {
		if !has(f, want[0], want[1]) {
			t.Fatalf("missing %s %q:\n%s", want[0], want[1], msgs(f))
		}
	}
	cfg.Grants = map[string]config.Grant{"disclose": {Capabilities: []string{config.OutboundSendCap}}}
	cfg.Channels.Telegram.Enabled = true
	if f := outboundFindings(cfg, nil, "darwin"); !has(f, "warn", "no targets") || has(f, "warn", "[channels.telegram]") {
		t.Fatalf("untargeted grant:\n%s", msgs(f))
	}
}

// Outside "on": a staged draft with no channel is named, and an outbound key
// still mapped into the workflow's Run skill step is flagged.
func TestOutboundFindingsUnroutedAndRunStep(t *testing.T) {
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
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
	write("memory/pending-disclosures/acme-x.md", "---\nrepo: acme/x\nstatus: pending-operator-send\ncontact_email: sec@acme.dev\n---\n")
	write(".github/workflows/diel.yml", "jobs:\n  run:\n    steps:\n      - name: Run skill\n        env:\n          GH_GLOBAL: ${{ secrets.GH_GLOBAL }}\n          GH_TOKEN: ${{ github.token }}\n        run: x\n")
	f := outboundFindings(cfg, nil, "linux")
	if has(f, "warn", "acme-x") || !has(f, "warn", "Run skill: GH_GLOBAL") || has(f, "warn", "GH_TOKEN") {
		t.Fatalf("off: no unrouted warning, the run step flagged:\n%s", msgs(f))
	}
	cfg.Security.Outbound, cfg.Scheduler.Owner = "approve", "actions"
	if f := outboundFindings(cfg, nil, "linux"); !has(f, "warn", "acme-x") || !has(f, "warn", "per the draft's intake") {
		t.Fatalf("approve names the unrouted draft:\n%s", msgs(f))
	}
	cfg.Security.Outbound = "on"
	if f := outboundFindings(cfg, nil, "linux"); has(f, "warn", "Run skill: GH_GLOBAL") {
		t.Fatalf("on maps GH_GLOBAL on purpose:\n%s", msgs(f))
	}
}

// On an Actions owner the dispatcher's keys are the repo's secrets, which
// doctor reads by name, not this machine's environment; the signing key
// missing there is an error.
func TestApproveFindingsReadRepoSecrets(t *testing.T) {
	ws := t.TempDir()
	gitInit(t, ws, "https://github.com/acme/inst.git")
	orig := repoSecretNames
	t.Cleanup(func() { repoSecretNames = orig })
	repoSecretNames = func(string) map[string]bool { return map[string]bool{"GH_GLOBAL": true} }
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("GH_GLOBAL", "")
	t.Setenv("DIEL_OUTBOUND_KEY", "here-but-not-on-the-repo-0123456789abcdef")
	cfg := &config.File{WorkspaceDir: ws}
	cfg.Security.Outbound, cfg.Scheduler.Owner = "approve", "actions"
	f := outboundFindings(cfg, nil, "darwin")
	if !has(f, "error", "Repo acme/inst: DIEL_OUTBOUND_KEY unset, GH_GLOBAL set") || has(f, "error", "To approve from this terminal") {
		t.Fatalf("repo secrets:\n%s", msgs(f))
	}
	repoSecretNames = func(string) map[string]bool { return map[string]bool{"GH_GLOBAL": true, "DIEL_OUTBOUND_KEY": true} }
	t.Setenv("DIEL_OUTBOUND_KEY", "")
	if f := outboundFindings(cfg, nil, "darwin"); has(f, "error", "DIEL_OUTBOUND_KEY") || !has(f, "warn", "To approve from this terminal") {
		t.Fatalf("key on the repo, not here:\n%s", msgs(f))
	}
}

// A local owner under approve needs every skill run under the macOS
// sandbox: without it doctor errors (the dispatcher refuses too).
func TestApproveLocalOwnerNeedsSandbox(t *testing.T) {
	pinSandboxExec(t, false)
	cfg := &config.File{WorkspaceDir: t.TempDir()}
	cfg.Security.Outbound, cfg.Scheduler.Owner = "approve", "local"
	t.Setenv("DIEL_OUTBOUND_KEY", "a-local-key-0123456789abcdef0123456789")
	if f := outboundFindings(cfg, nil, "darwin"); !has(f, "error", "[sandbox] mode = \"macos\" covers every skill run") {
		t.Fatalf("no sandbox:\n%s", msgs(f))
	}
	// approve keeps runs as off, so with sandbox-exec the default covers them.
	pinSandboxExec(t, true)
	if f := outboundFindings(cfg, nil, "darwin"); hasLevel(f, "error") {
		t.Fatalf("sandboxed by the default:\n%s", msgs(f))
	}
	cfg.Sandbox.Mode = "off"
	if f := outboundFindings(cfg, nil, "darwin"); !has(f, "error", "[sandbox] mode = \"macos\" covers every skill run") {
		t.Fatalf("explicit off opts out of the default:\n%s", msgs(f))
	}
	cfg.Sandbox.Mode = "macos"
	if f := outboundFindings(cfg, nil, "linux"); !has(f, "error", "macOS only") {
		t.Fatalf("linux:\n%s", msgs(f))
	}
	if f := outboundFindings(cfg, nil, "darwin"); hasLevel(f, "error") {
		t.Fatalf("sandboxed with the key:\n%s", msgs(f))
	}
	t.Setenv("DIEL_OUTBOUND_KEY", "")
	if f := outboundFindings(cfg, nil, "darwin"); !has(f, "error", "nothing is carded or sent") {
		t.Fatalf("no key:\n%s", msgs(f))
	}
}

func hasLevel(f []Finding, level string) bool {
	for _, x := range f {
		if x.Level == level {
			return true
		}
	}
	return false
}

func gitInit(t *testing.T, dir, origin string) {
	t.Helper()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", origin}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
}

// On a machine that is not the owner, the signing key in daemon.env is an
// error unless every skill run there is sandboxed: doctor points at
// `--key-from pass` instead.
func TestApproveKeyInDaemonEnvNeedsSandbox(t *testing.T) {
	pinSandboxExec(t, false)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GITHUB_ACTIONS", "")
	ws := t.TempDir()
	if err := daemon.MergeEnv(ws, map[string]string{"DIEL_OUTBOUND_KEY": "in-daemon-env-0123456789abcdef0123456789"}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.File{WorkspaceDir: ws}
	cfg.Security.Outbound, cfg.Scheduler.Owner = "approve", "actions"
	if f := outboundFindings(cfg, nil, "darwin"); !has(f, "error", "--key-from pass") {
		t.Fatalf("key in daemon.env, no sandbox:\n%s", msgs(f))
	}
	cfg.Sandbox.Mode = "macos"
	if f := outboundFindings(cfg, nil, "darwin"); has(f, "error", "daemon.env holds") {
		t.Fatalf("sandboxed:\n%s", msgs(f))
	}
}

// The dispatch job is gated on the workflow's pinned mode, so a mode that
// trails diel.toml is flagged.
func TestStaleWorkflowPinIsFlagged(t *testing.T) {
	ws := t.TempDir()
	p := filepath.Join(ws, ".github", "workflows", "diel.yml")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	wf := "env:\n  # diel:outbound-mode begin\n  OUTBOUND_MODE: \"off\"\n  # diel:outbound-mode end\njobs:\n  run:\n    steps:\n      - name: Run skill\n        run: x\n"
	if err := os.WriteFile(p, []byte(wf), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.File{WorkspaceDir: ws}
	if f := outboundFindings(cfg, nil, "darwin"); has(f, "warn", "the workflow pins outbound") {
		t.Fatalf("an up to date pin was flagged:\n%s", msgs(f))
	}
	cfg.Security.Outbound, cfg.Scheduler.Owner = "approve", "actions"
	if f := outboundFindings(cfg, nil, "darwin"); !has(f, "warn", "the workflow pins outbound \"off\", but diel.toml says \"approve\"") {
		t.Fatalf("a stale mode was not flagged:\n%s", msgs(f))
	}
}

// Doctor warns about a run job token diel does not manage, and about an
// allow_prs instance whose workflow has no prs job.
func TestRunTokenFindings(t *testing.T) {
	now := time.Now()
	hand := []byte("jobs:\n  run:\n    permissions:\n      contents: write\n")
	if f := runTokenFindings(&config.File{}, hand, "me/inst", now); !has(f, "warn", "can write contents") {
		t.Fatalf("an unmanaged write token was not flagged:\n%s", msgs(f))
	}
	managed := []byte("jobs:\n  run:\n    " + secrets.TokenBegin + "\n    permissions:\n      contents: read\n    env:\n      DIEL_PUBLISH: defer\n    " + secrets.TokenEnd + "\n")
	if f := runTokenFindings(&config.File{}, managed, "me/inst", now); len(f) != 0 {
		t.Fatalf("a managed read-only token:\n%s", msgs(f))
	}
	allow := &config.File{Maintenance: config.Maintenance{AllowPRs: true}}
	if f := runTokenFindings(allow, managed, "me/inst", now); !has(f, "warn", "no prs job") {
		t.Fatalf("allow_prs without a prs job was not flagged:\n%s", msgs(f))
	}
	withPRs := append(append([]byte{}, managed...), "  prs:\n    steps: []\n"...)
	if f := runTokenFindings(allow, withPRs, "me/inst", now); len(f) != 0 {
		t.Fatalf("allow_prs with a prs job:\n%s", msgs(f))
	}
}
