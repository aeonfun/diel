package agenthistory

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)

// fakeKey is credential-shaped but not real.
const fakeKey = "sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func writeLines(t *testing.T, path string, mtime time.Time, lines ...any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, l := range lines {
		raw, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

type obj = map[string]any

func claudeUser(sid, cwd, ts string, content any, extra obj) obj {
	l := obj{"type": "user", "sessionId": sid, "cwd": cwd, "timestamp": ts, "entrypoint": "cli",
		"message": obj{"role": "user", "content": content}}
	for k, v := range extra {
		l[k] = v
	}
	return l
}

func claudeBash(sid, ts, cmd string) obj {
	return obj{"type": "assistant", "sessionId": sid, "timestamp": ts, "message": obj{"content": []obj{
		{"type": "tool_use", "name": "Bash", "input": obj{"command": cmd}},
	}}}
}

func claudeTool(sid, ts, name string, input obj) obj {
	return obj{"type": "assistant", "sessionId": sid, "timestamp": ts, "message": obj{"content": []obj{
		{"type": "tool_use", "name": name, "input": input},
	}}}
}

// fixture builds a home with two Claude sessions, a headless one, a subagent
// sidechain, an old one, and two Codex sessions plus a Codex subagent.
func fixture(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	cwd := filepath.Join(home, "code", "shop")
	recent := testNow.Add(-24 * time.Hour)
	proj := filepath.Join(home, ".claude", "projects", "-code-shop")

	writeLines(t, filepath.Join(proj, "s1.jsonl"), recent,
		obj{"type": "ai-title", "sessionId": "s1", "aiTitle": "Weekly dependency update check"},
		claudeUser("s1", cwd, "2026-10-07T09:00:00Z", "go", nil),
		claudeUser("s1", cwd, "2026-10-07T09:00:05Z", "check outdated deps in "+cwd+" and use key "+fakeKey+" mail me at someone@example.com", nil),
		claudeUser("s1", cwd, "2026-10-07T09:00:06Z", []obj{{"type": "tool_result", "content": "SECRET_TOOL_OUTPUT"}}, obj{"toolUseResult": obj{}}),
		claudeUser("s1", cwd, "2026-10-07T09:00:07Z", "<command-name>/pr-check</command-name>", nil),
		claudeUser("s1", cwd, "2026-10-07T09:00:08Z", "<command-name>/compact</command-name>", nil),
		claudeUser("s1", cwd, "2026-10-07T09:00:09Z", "<system-reminder>injected</system-reminder>", nil),
		claudeBash("s1", "2026-10-07T09:01:00Z", "gh pr list --repo o/r && ls -la | grep x"),
		claudeBash("s1", "2026-10-07T09:02:00Z", "python3 - <<'EOF'\ndef main():\n    assert True\nEOF\nnotarealtool run"),
		claudeTool("s1", "2026-10-07T09:03:00Z", "mcp__linear_list_issues", obj{}),
		claudeTool("s1", "2026-10-07T09:04:00Z", "Skill", obj{"skill": "update-soft"}),
	)
	writeLines(t, filepath.Join(proj, "s2.jsonl"), recent,
		obj{"type": "ai-title", "sessionId": "s2", "aiTitle": "Weekly dependency update check!"},
		claudeUser("s2", cwd, "2026-10-06T09:00:00Z", "/Users/someone/notes.md summarise this file please", nil),
		claudeBash("s2", "2026-10-06T09:01:00Z", "gh pr view 12"),
	)
	writeLines(t, filepath.Join(proj, "headless.jsonl"), recent,
		claudeUser("h1", cwd, "2026-10-07T10:00:00Z", "automated run prompt from a cron job", obj{"entrypoint": "sdk-cli"}),
	)
	writeLines(t, filepath.Join(proj, "s1", "subagents", "agent-1.jsonl"), recent,
		claudeUser("s1", cwd, "2026-10-07T09:00:00Z", "SUBAGENT PROMPT should not count", obj{"isSidechain": true}),
	)
	writeLines(t, filepath.Join(proj, "old.jsonl"), testNow.Add(-200*24*time.Hour),
		claudeUser("old", cwd, "2026-03-01T09:00:00Z", "ancient prompt outside the window", nil),
	)

	codex := filepath.Join(home, ".codex", "sessions", "2026", "10", "05")
	writeLines(t, filepath.Join(codex, "rollout-a.jsonl"), recent,
		obj{"type": "session_meta", "timestamp": "2026-10-05T08:00:00Z", "payload": obj{"id": "cx1", "cwd": filepath.Join(home, "code", "api"), "source": "cli", "originator": "codex-tui"}},
		obj{"type": "response_item", "timestamp": "2026-10-05T08:00:01Z", "payload": obj{"type": "message", "role": "user", "content": []obj{{"type": "input_text", "text": "# AGENTS.md instructions"}}}},
		obj{"type": "event_msg", "timestamp": "2026-10-05T08:00:02Z", "payload": obj{"type": "user_message", "message": "triage the failing CI runs on the api repo"}},
		obj{"type": "response_item", "timestamp": "2026-10-05T08:00:03Z", "payload": obj{"type": "custom_tool_call", "name": "exec", "input": `text(await tools.exec_command({cmd:"gh run list --limit 5"}))`}},
		obj{"type": "response_item", "timestamp": "2026-10-05T08:00:04Z", "payload": obj{"type": "function_call", "name": "shell", "arguments": `{"command":["bash","-lc","gh pr checks 7"]}`}},
	)
	writeLines(t, filepath.Join(codex, "rollout-exec.jsonl"), recent,
		obj{"type": "session_meta", "timestamp": "2026-10-05T09:00:00Z", "payload": obj{"id": "cx2", "cwd": "/tmp", "source": "exec", "originator": "codex_exec"}},
		obj{"type": "event_msg", "timestamp": "2026-10-05T09:00:01Z", "payload": obj{"type": "user_message", "message": "headless codex exec prompt"}},
	)
	writeLines(t, filepath.Join(codex, "rollout-sub.jsonl"), recent,
		obj{"type": "session_meta", "timestamp": "2026-10-05T09:30:00Z", "payload": obj{"id": "cx3", "cwd": "/tmp", "source": obj{"subagent": obj{"other": "guardian"}}}},
		obj{"type": "event_msg", "timestamp": "2026-10-05T09:30:01Z", "payload": obj{"type": "user_message", "message": "guardian review prompt"}},
	)
	writeLines(t, filepath.Join(home, ".codex", "session_index.jsonl"), recent,
		obj{"id": "cx1", "thread_name": "Triage failing CI", "updated_at": "2026-10-05T08:10:00Z"},
	)
	return home
}

func scanFixture(t *testing.T, home string, o Options) *Digest {
	t.Helper()
	o.Home = home
	o.Now = testNow
	if o.Getenv == nil {
		o.Getenv = func(string) string { return "" }
	}
	old := lookPath
	lookPath = func(bin string) (string, error) {
		if bin == "notarealtool" {
			return "/usr/local/bin/notarealtool", nil
		}
		return "", errors.New("not found")
	}
	t.Cleanup(func() { lookPath = old })
	installed.Lock()
	installed.m = map[string]bool{}
	installed.Unlock()
	return Scan(o)
}

func keys(cs []Count) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Key)
	}
	return out
}

func TestScanReadsBothStoresAndKeepsOnlyOperatorWork(t *testing.T) {
	home := fixture(t)
	d := scanFixture(t, home, Options{})
	raw, _ := json.Marshal(d)
	body := string(raw)

	if d.Sessions != 3 {
		t.Fatalf("sessions = %d, want 3 (s1, s2, cx1); digest %s", d.Sessions, body)
	}
	if !d.Sources[0].Found || !d.Sources[1].Found {
		t.Fatalf("both stores should be found: %+v", d.Sources)
	}
	if d.Sources[0].SkippedHeadless != 1 || d.Sources[1].SkippedHeadless != 1 {
		t.Fatalf("headless sessions should be skipped and counted: %+v", d.Sources)
	}
	for _, leak := range []string{"SECRET_TOOL_OUTPUT", "SUBAGENT PROMPT", "ancient prompt", "guardian review", "headless codex", "automated run prompt", "injected", "AGENTS.md instructions"} {
		if strings.Contains(body, leak) {
			t.Errorf("digest must not contain %q", leak)
		}
	}
	if got := keys(d.Commands); !slices.Equal(got, []string{"gh pr"}) {
		t.Errorf("commands (min 2 sessions) = %v, want [gh pr]", got)
	}
	if len(d.Themes) != 1 || d.Themes[0].Sessions != 2 || d.Themes[0].Title != "Weekly dependency update check" {
		t.Errorf("themes = %+v, want the two near-identical titles grouped", d.Themes)
	}
	if got := keys(d.Slash); !slices.Contains(got, "pr-check") || !slices.Contains(got, "update-soft") || slices.Contains(got, "compact") || slices.Contains(got, "Users") {
		t.Errorf("slash = %v, want pr-check and update-soft, no builtins or pasted paths", got)
	}
	if got := keys(d.MCPTools); !slices.Equal(got, []string{"linear_list_issues"}) {
		t.Errorf("mcp = %v", got)
	}
	var cx *Prompt
	for i := range d.Prompts {
		if d.Prompts[i].Source == "codex" {
			cx = &d.Prompts[i]
		}
	}
	if cx == nil || cx.Title != "Triage failing CI" || cx.Project != "api" || !strings.Contains(cx.Text, "triage the failing CI") {
		t.Errorf("codex prompt = %+v", cx)
	}
}

func TestScanScrubsSecretsAndHome(t *testing.T) {
	home := fixture(t)
	d := scanFixture(t, home, Options{})
	raw, _ := json.Marshal(d)
	body := string(raw)
	for _, leak := range []string{fakeKey, "someone@example.com", home} {
		if strings.Contains(body, leak) {
			t.Errorf("digest leaks %q", leak)
		}
	}
	var s1 string
	for _, p := range d.Prompts {
		if strings.Contains(p.Text, "check outdated deps") {
			s1 = p.Text
		}
	}
	if s1 == "" || !strings.Contains(s1, Redacted) || !strings.Contains(s1, "~/code/shop") {
		t.Errorf("opening prompt = %q, want the real ask (not \"go\"), redacted, home shown as ~", s1)
	}
}

func TestScanAppliesExactRedaction(t *testing.T) {
	home := fixture(t)
	d := scanFixture(t, home, Options{Redact: func(s string) string { return strings.ReplaceAll(s, "outdated", "[REDACTED]") }})
	raw, _ := json.Marshal(d)
	if strings.Contains(string(raw), "outdated") {
		t.Fatal("the engine's exact-value redaction must run on every string")
	}
}

func TestScanOptions(t *testing.T) {
	home := fixture(t)
	if d := scanFixture(t, home, Options{Project: "api"}); d.Sessions != 1 || d.Prompts[0].Project != "api" {
		t.Errorf("project filter: sessions %d prompts %+v", d.Sessions, d.Prompts)
	}
	if d := scanFixture(t, home, Options{IncludeHeadless: true}); d.Sessions != 5 {
		t.Errorf("headless included: sessions %d, want 5", d.Sessions)
	}
	if d := scanFixture(t, home, Options{Days: 365}); d.Sessions != 4 {
		t.Errorf("365-day window should reach the old session: sessions %d, want 4", d.Sessions)
	}
}

func TestScanHonoursConfigDirsAndMissingStores(t *testing.T) {
	home := fixture(t)
	elsewhere := t.TempDir()
	d := scanFixture(t, t.TempDir(), Options{Getenv: func(k string) string {
		switch k {
		case "CLAUDE_CONFIG_DIR":
			return filepath.Join(home, ".claude")
		case "CODEX_HOME":
			return elsewhere
		}
		return ""
	}})
	if !d.Sources[0].Found || d.Sources[0].Root != "$CLAUDE_CONFIG_DIR/projects" || d.Sources[0].Sessions != 2 {
		t.Errorf("claude source = %+v", d.Sources[0])
	}
	if d.Sources[1].Found {
		t.Errorf("codex source should be missing: %+v", d.Sources[1])
	}
	empty := scanFixture(t, t.TempDir(), Options{})
	if empty.Sessions != 0 || empty.Sources[0].Found || empty.Sources[1].Found {
		t.Errorf("a machine with no history must yield an empty digest: %+v", empty)
	}
	if empty.Themes == nil || empty.Prompts == nil || empty.Commands == nil {
		t.Error("empty digest lists must encode as [] not null")
	}
}

func TestScrub(t *testing.T) {
	// Built at runtime so secret scanners do not flag the fixtures.
	bearer := "Bearer " + strings.Repeat("ab12", 5)
	// Stateless App installation token (2026-10): ghs_<appid>_<JWT>, ~520 chars.
	statelessGHS := "ghs_1234567_eyJ" + strings.Repeat("aB3", 40) + "." + strings.Repeat("cD4", 40) + "." + strings.Repeat("e-F_", 60)
	cases := map[string]string{
		"key " + fakeKey:                                "key " + Redacted,
		"export OPENAI_API_KEY=abcdef123456":            "export OPENAI_API_KEY=" + Redacted,
		"password: hunter2hunter2":                      "password: " + Redacted,
		"Authorization: " + bearer:                      "Authorization: " + Redacted,
		"https://user:pass@host.example/x":              "https" + Redacted + "host.example/x",
		"ghp_" + strings.Repeat("a", 36):                Redacted,
		statelessGHS + ". next":                         Redacted + ". next",
		"mail a.b@example.co.uk now":                    "mail " + Redacted + " now",
		"see internal/runner/runner.go and fix the bug": "see internal/runner/runner.go and fix the bug",
	}
	for in, want := range cases {
		if got := Scrub(in); got != want {
			t.Errorf("Scrub(%q) = %q, want %q", in, got, want)
		}
	}
	pem := "-----BEGIN " + "OPENSSH PRIVATE" + " KEY-----\nabc\n-----END " + "OPENSSH PRIVATE" + " KEY-----"
	if got := Scrub(pem); got != Redacted {
		t.Errorf("private key block = %q", got)
	}
}

func TestNormCmd(t *testing.T) {
	old := lookPath
	lookPath = func(bin string) (string, error) {
		if bin == "x-cli" {
			return "/bin/x-cli", nil
		}
		return "", errors.New("no")
	}
	t.Cleanup(func() { lookPath = old })
	installed.Lock()
	installed.m = map[string]bool{}
	installed.Unlock()
	cases := map[string][]string{
		"gh pr list && ls -la":                     {"gh pr"},
		"cd repo; x-cli search --json foo | jq .":  {"x-cli search"},
		"python3 scripts/report.py --days 3":       {"python3 report.py"},
		"./scripts/deploy.sh prod":                 {"deploy.sh prod"},
		"cat <<EOF > f\ndef x():\n  assert y\nEOF": nil,
		"bash -lc 'echo hi'":                       nil,
		"FOO=1 $BIN run":                           nil,
		"def main(): pass":                         nil,
	}
	for in, want := range cases {
		if got := normCmd(in); !slices.Equal(got, want) {
			t.Errorf("normCmd(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestParseVar(t *testing.T) {
	o := ParseVar("focus on releases days=14 project=aeon headless=true", Options{})
	if o.Days != 14 || o.Project != "aeon" || !o.IncludeHeadless {
		t.Fatalf("ParseVar = %+v", o)
	}
	if o := ParseVar("days=abc days=99999", Options{}); o.Days != maxDays {
		t.Fatalf("days is clamped and junk ignored: %d", o.Days)
	}
}

func TestEachLineSkipsOverlongLines(t *testing.T) {
	long := strings.Repeat("x", maxLine+10)
	var got []string
	if err := eachLine(strings.NewReader("a\n"+long+"\nb\n"), func(l []byte) { got = append(got, string(l)) }); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("lines = %d entries, want [a b]", len(got))
	}
}
