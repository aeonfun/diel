package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/runner"
)

// eventFakeOMP stands in for omp in the run-event tests: it answers --version
// and the scorer, and a skill run fails (exit 1) while the marker file named
// by FAIL exists. The marker is a fixed path, not an env var, since omp's
// child env is an allowlist.
const eventFakeOMP = `#!/bin/sh
for a in "$@"; do
  if [ "$a" = "--version" ]; then echo "omp fake 1.0.0"; exit 0; fi
done
blob="$*"
for a in "$@"; do
  case "$a" in
    @*) f="${a#@}"; if [ -f "$f" ]; then blob="$blob $(cat "$f" 2>/dev/null)"; fi;;
  esac
done
case "$blob" in
  *"Score this Aeon Next skill run"*)
    cat <<'JSON'
{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"{\"score\":5,\"correctness\":5,\"usefulness\":5,\"strategy_alignment\":5,\"evidence\":5,\"scope_compliance\":5,\"memory_hygiene\":5,\"channel_formatting\":5,\"flags\":[]}"}],"usage":{"input_tokens":20,"output_tokens":20,"cost_usd":0.001}}}
JSON
    exit 0
    ;;
esac
if [ -f FAIL ]; then echo "fake omp: boom" >&2; exit 1; fi
printf '{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"WATCHED"}],"usage":{"input_tokens":20,"output_tokens":5,"cost_usd":0.002}}}\n'
`

// eventWorkspace sets up a hermetic run-event workspace: one skill on issues,
// an issues.opened payload, and a fake omp behind AEON_OMP_PATH (never the
// real one). It returns the workspace and the fake's failure marker path.
func eventWorkspace(t *testing.T, skillToml string) (ws, failMarker string) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	bin := filepath.Join(root, "bin")
	ws = filepath.Join(root, "ws")
	for _, d := range []string{home, bin, ws} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	failMarker = filepath.Join(bin, "fail")
	fake := filepath.Join(bin, "omp")
	if err := os.WriteFile(fake, []byte(strings.Replace(eventFakeOMP, "[ -f FAIL ]", "[ -f '"+failMarker+"' ]", 1)), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(omp.PathEnv, fake)
	// The fake comes first on PATH too, and the pinned cache lives under the
	// sandbox HOME, so nothing can resolve a real omp.
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("AEON_UPDATE_CHECK", "off")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-runevent-fake")
	for _, k := range []string{"TELEGRAM_BOT_TOKEN", "TELEGRAM_CHAT_ID", "SLACK_WEBHOOK_URL", "DISCORD_WEBHOOK_URL", runner.JobDeadlineEnv} {
		t.Setenv(k, "")
	}
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(ws, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("aeon.toml", "version = 1\n[skills.watcher]\nenabled = true\n")
	write("skills/watcher/SKILL.md", "# watcher\n")
	write("skills/watcher/skill.toml", skillToml)
	event := filepath.Join(root, "event.json")
	if err := os.WriteFile(event, []byte(`{"action":"opened","sender":{"login":"acme"},"repository":{"full_name":"acme/demo","owner":{"login":"acme"}},"issue":{"number":7,"title":"flaky login","user":{"login":"acme"},"author_association":"OWNER"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	chdir(t, ws)
	t.Setenv("GITHUB_EVENT_NAME", "issues")
	t.Setenv("GITHUB_EVENT_PATH", event)
	t.Setenv("GITHUB_REPOSITORY", "acme/demo")
	return ws, failMarker
}

func watcherRuns(t *testing.T, ws string) []*ledger.Record {
	t.Helper()
	recs, err := ledger.New(ws).List()
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

func dedupeFiles(t *testing.T, ws string) []string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(ws, "memory", "dedupe", "*.json"))
	return files
}

// TestRunEventFailedRunReleasesDedupe pins #549: a failed event run must not
// keep the event's dedupe key, or the retry is deduped, never runs, and the
// job goes green. Once a run succeeds the key holds and a repeat is deduped.
func TestRunEventFailedRunReleasesDedupe(t *testing.T) {
	ws, fail := eventWorkspace(t, "name = \"watcher\"\non = [\"issues\"]\n")
	if err := os.WriteFile(fail, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		if code := cmdRunEvent([]string{"--no-git"}); code != 1 {
			t.Fatalf("failing dispatch %d: exit %d, want 1", i, code)
		}
		if n := len(watcherRuns(t, ws)); n != i {
			t.Fatalf("after failing dispatch %d: %d runs, want %d (the retry was deduped)", i, n, i)
		}
	}
	if f := dedupeFiles(t, ws); len(f) != 0 {
		t.Fatalf("a failed event run kept its dedupe key: %v", f)
	}
	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	if code := cmdRunEvent([]string{"--no-git"}); code != 0 {
		t.Fatalf("succeeding dispatch: exit %d, want 0", code)
	}
	if n := len(watcherRuns(t, ws)); n != 3 {
		t.Fatalf("after the succeeding dispatch: %d runs, want 3", n)
	}
	if f := dedupeFiles(t, ws); len(f) != 1 {
		t.Fatalf("a handled event keeps its dedupe key, got %v", f)
	}
	if code := cmdRunEvent([]string{"--no-git"}); code != 0 {
		t.Fatalf("repeat dispatch: exit %d, want 0", code)
	}
	if n := len(watcherRuns(t, ws)); n != 3 {
		t.Fatalf("a repeat of a handled event ran again: %d runs, want 3", n)
	}
}

// TestRunEventPolicySkipReleasesDedupe: a policy skip records
// skill_success=false and exits 0, but the event's work was not done, so its
// dedupe key is not kept either.
func TestRunEventPolicySkipReleasesDedupe(t *testing.T) {
	// An actions-only skill run off Actions is a "runtime:" policy skip.
	ws, _ := eventWorkspace(t, "name = \"watcher\"\non = [\"issues\"]\nruntime = \"actions\"\n")
	if code := cmdRunEvent([]string{"--no-git"}); code != 0 {
		t.Fatalf("policy-skipped dispatch: exit %d, want 0", code)
	}
	recs := watcherRuns(t, ws)
	if len(recs) != 1 || !ledger.IsPolicySkip(recs[0].Error) {
		t.Fatalf("want one policy-skip record, got %+v", recs)
	}
	if f := dedupeFiles(t, ws); len(f) != 0 {
		t.Fatalf("a policy-skipped event kept its dedupe key: %v", f)
	}
}

// TestRunEventFailedRunCommitsRelease: with git on, the run's own commit
// carries the sighting, so the release is committed too and the checkout is
// left clean with no dedupe key in HEAD.
func TestRunEventFailedRunCommitsRelease(t *testing.T) {
	ws, fail := eventWorkspace(t, "name = \"watcher\"\non = [\"issues\"]\n")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	if err := os.WriteFile(filepath.Join(ws, ".gitignore"), []byte(".aeon/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "-b", "main")
	git("add", "-A")
	git("commit", "-qm", "init")
	if err := os.WriteFile(fail, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if code := cmdRunEvent(nil); code != 1 {
		t.Fatalf("failing dispatch: exit %d, want 1", code)
	}
	// The run's own commit carried the sighting; the release commit takes it out.
	if added := git("log", "--diff-filter=A", "--format=%s", "--", "memory/dedupe"); added == "" {
		t.Fatal("the run's commit did not carry the dedupe sighting")
	}
	if log := git("log", "-1", "--format=%s"); !strings.HasPrefix(log, "aeon: release event dedupe ") {
		t.Fatalf("HEAD is %q, want the dedupe release commit", log)
	}
	if tracked := git("ls-files", "memory/dedupe"); tracked != "" {
		t.Fatalf("the released dedupe key is still committed: %s", tracked)
	}
	if st := git("status", "--porcelain", "--", "memory/dedupe"); st != "" {
		t.Fatalf("dedupe left uncommitted: %s", st)
	}
	if f := dedupeFiles(t, ws); len(f) != 0 {
		t.Fatalf("the dedupe key is kept on disk: %v", f)
	}
}

// TestRunEventUnreadablePayload pins #550: an event whose payload cannot be
// read fails the job instead of exiting 0 with no record, and writes no
// dedupe key (one built from the event name alone collapsed every event of
// that type for the whole window).
func TestRunEventUnreadablePayload(t *testing.T) {
	empty, notJSON := "", "{not json"
	cases := []struct {
		name    string
		body    *string
		actions string
	}{
		{name: "missing", actions: "true"},
		{name: "empty", body: &empty, actions: "true"},
		{name: "not json", body: &notJSON, actions: "true"},
		{name: "missing off actions", actions: ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ws, _ := eventWorkspace(t, "name = \"watcher\"\non = [\"issues\"]\n")
			path := filepath.Join(t.TempDir(), "event.json")
			if c.body != nil {
				if err := os.WriteFile(path, []byte(*c.body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("GITHUB_EVENT_PATH", path)
			t.Setenv("GITHUB_ACTIONS", c.actions)
			dispatched := false
			orig := runEventDispatch
			runEventDispatch = func(cfg *config.File, names []string, event, action, summary string, eventInput *ledger.RunEvent, opts runner.Options, deps runner.Deps) int {
				dispatched = true
				return 0
			}
			t.Cleanup(func() { runEventDispatch = orig })
			if code := cmdRunEvent([]string{"--no-git"}); code != 1 {
				t.Fatalf("exit %d, want 1", code)
			}
			if dispatched {
				t.Fatal("an unreadable payload was dispatched")
			}
			if _, err := os.Stat(filepath.Join(ws, "memory", "dedupe")); !os.IsNotExist(err) {
				t.Fatalf("memory/dedupe written for an unreadable payload: %v", err)
			}
		})
	}
}
