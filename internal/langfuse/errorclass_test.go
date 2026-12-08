package langfuse

import (
	"slices"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

func TestClassifyPort(t *testing.T) {
	for text, want := range map[string]string{
		"Refusal (cyber): blocked under Anthropic's Usage Policy": "refusal",
		"context deadline exceeded":                               "timeout",
		"API Error: 429 too many requests":                        "rate_limit",
		"You've hit your weekly limit":                            "plan_limit",
		"usage_limit_reached":                                     "plan_limit",
		"429 You have reached your 5-hour usage limit":            "plan_limit",
		"503 Service Unavailable":                                 "upstream_error",
		"dial tcp: ECONNREFUSED":                                  "network",
		"stream error: client has disconnected":                   "cancelled",
		"Path 'memory/intentions/' not found":                     "not_found",
		"Command exited with code 1":                              "tool_failed",
		"Error: something broke":                                  "tool_failed",
		"":                                                        "other",
		"odd":                                                     "other",
	} {
		if got := classify(text); got != want {
			t.Errorf("classify(%q) = %q, want %q", text, got, want)
		}
		if !slices.Contains(errorClasses, want) {
			t.Errorf("%q is not a shared class", want)
		}
	}
	if got := cascadeClasses["subscription_exhausted"]; got != "plan_limit" {
		t.Errorf("a spent subscription maps to %q, want plan_limit", got)
	}
	for from, to := range cascadeClasses {
		if !slices.Contains(errorClasses, to) {
			t.Errorf("cascade %q maps to %q, not a shared class", from, to)
		}
	}
}

func TestToolProblem(t *testing.T) {
	memory := "# Memory\n" + strings.Repeat("a line of memory that says timeout and 404 somewhere\n", 300) + "Command exited with code 1"
	for _, tc := range []struct {
		name, result       string
		refused            bool
		level, class, want string
	}{
		// A dump that ends on exit 1 with nothing that reads as a failure is a
		// probe, and its words (timeout, 404) do not set the class.
		{"bash exit", memory, false, "WARNING", "tool_failed", "tool_failed: exit 1: no failure printed"},
		{"crash after a dump", strings.Replace(memory, "Command exited", "Traceback (most recent call last):\n  File \"<stdin>\", line 5, in <module>\nKeyError: 'url'\nCommand exited", 1), false, "ERROR", "tool_failed", "tool_failed: exit 1: KeyError: 'url'"},
		{"missing path with exit", "AGENTS.md\nls: cannot access '.aeon/x/': Not a directory\nCommand exited with code 2", false, "WARNING", "not_found", "not_found: exit 2: ls: cannot access '.aeon/x/': Not a directory"},
		{"silent exit 127", "\nCommand exited with code 127", false, "ERROR", "tool_failed", "tool_failed: exit 127"},
		{"stdout first line is not the reason", "RUN=run_x TIMEOUT=45\nfoo\nbash: line 1: nope: command not found\nCommand exited with code 127", false, "ERROR", "tool_failed", "tool_failed: exit 127: bash: line 1: nope: command not found"},
		{"timeout exit", "running\nCommand exited with code 124", false, "ERROR", "timeout", "timeout: exit 124"},
		{"refused stream", "Tool call was not executed because the provider stream ended with an error before the tool could run: Refusal (cyber): no", false, "ERROR", "refusal", "refusal: Tool call was not executed"},
		{"refusal from stream end", "Tool call was not executed", true, "ERROR", "refusal", "refusal: Tool call was not executed"},
		{"missing path", "Path 'memory/logs/-5' not found", false, "WARNING", "not_found", "not_found: Path 'memory/logs/-5' not found"},
		{"guard", "Error: Aeon Next blocked this action (navigate): it took the browser off the allowlist", false, "ERROR", "tool_denied", "tool_denied: Error: Aeon Next blocked this action"},
		{"empty", "", false, "ERROR", "tool_failed", "tool_failed: tool call failed"},
	} {
		level, class, reason := toolProblem(tc.result, tc.refused)
		line := statusLine(class, reason)
		if level != tc.level || class != tc.class || !strings.HasPrefix(line, tc.want) || len(line) > 200 || strings.Contains(line, "\n") {
			t.Errorf("%s: %s %s %q", tc.name, level, class, line)
		}
	}
}

const failedToolStream = `{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5","stopReason":"toolUse","content":[{"type":"toolCall","id":"t1","name":"bash","arguments":{"command":"cat MEMORY.md; false"}}]}}
{"type":"message_end","message":{"role":"toolResult","toolCallId":"t1","toolName":"bash","content":[{"type":"text","text":"# Memory\nlong dump\nCommand exited with code 1"}],"isError":true}}
{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5","stopReason":"toolUse","content":[{"type":"toolCall","id":"t2","name":"bash","arguments":{"command":"scan"}}]}}
{"type":"message_end","message":{"role":"toolResult","toolCallId":"t2","toolName":"bash","content":[{"type":"text","text":"Tool call was not executed because the provider stream ended with an error before the tool could run"}],"isError":true}}
{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5","stopReason":"error","errorMessage":"Refusal (cyber): blocked under Anthropic's Usage Policy","content":[]}}
`

func TestBuildRunErrorClasses(t *testing.T) {
	rec := runRecord()
	rec.SkillSuccess, rec.Error, rec.Attempts = ledger.Bool(false), "omp exit 1: Refusal (cyber): blocked", 2
	r := Run{Record: rec, Content: ContentFull, Attempts: []Attempt{
		{N: 1, Provider: "zai", Model: "m1", Reason: "rate_limited", Raw: fixture(t)},
		{N: 2, Provider: "anthropic", Model: "m2", Reason: "refusal", Raw: []byte(failedToolStream)},
	}}
	got := map[string][]string{}
	for _, s := range testClient().BuildRun(r) {
		a := attrs(s)
		level, _ := a["langfuse.observation.level"].(string)
		if level != "ERROR" && level != "WARNING" {
			continue
		}
		class, _ := a["langfuse.observation.metadata.error_class"].(string)
		msg, _ := a["langfuse.observation.status_message"].(string)
		if !slices.Contains(errorClasses, class) || !strings.HasPrefix(msg, class+": ") || len(msg) > 200 {
			t.Fatalf("%s: class %q, status %q", s.Name, class, msg)
		}
		got[s.Name] = append(got[s.Name], level+" "+msg)
	}
	want := map[string][]string{
		"digest":                  {"ERROR refusal: omp exit 1: Refusal (cyber): blocked"},
		"attempt 1: zai/m1":       {"WARNING rate_limit: attempt failed: rate_limited"},
		"attempt 2: anthropic/m2": {"WARNING refusal: attempt failed: refusal"},
		"bash":                    {"WARNING tool_failed: exit 1: no failure printed", "ERROR refusal: Tool call was not executed because the provider stream ended with an error before the tool could run"},
		"model call":              {"ERROR refusal: Refusal (cyber): blocked under Anthropic's Usage Policy"},
	}
	for name, w := range want {
		if !slices.Equal(got[name], w) {
			t.Errorf("%s = %q, want %q", name, got[name], w)
		}
	}
}

func TestBuildRunToolErrorWithoutContent(t *testing.T) {
	r := Run{Record: runRecord(), Content: ContentMetadata, Attempts: []Attempt{{N: 1, Raw: []byte(failedToolStream)}}}
	for _, s := range testClient().BuildRun(r) {
		if a := attrs(s); s.Name == "bash" && a["langfuse.observation.metadata.error_class"] == "tool_failed" {
			if a["langfuse.observation.status_message"] != "tool_failed: exit 1" {
				t.Fatalf("metadata-only status = %q", a["langfuse.observation.status_message"])
			}
			return
		}
	}
	t.Fatal("no failed bash span")
}

func TestBuildChatReverted(t *testing.T) {
	root := testClient().BuildChat(ChatTurn{ID: "c1", Session: "s", Reverted: []string{"memory/x.md"}})[0]
	if a := attrs(root); a["langfuse.observation.level"] != "WARNING" || a["langfuse.observation.metadata.error_class"] != "tool_denied" || a["langfuse.observation.status_message"] != "tool_denied: reverted out-of-scope writes: memory/x.md" {
		t.Fatalf("reverted chat root = %+v", a)
	}
}

// The bash rows Langfuse showed as ERROR on 2026-10-15 (review 20261016-1317,
// item 4), cut to the lines that decide them. 12 of 16 were probes that came
// back empty: an optional config file or memory dir that is absent, grep with
// no match, a count of 0. Two were real crashes (scanner-recall's filter
// script) and two were calls a refusal cut off.
func TestToolProblemRealBashRows(t *testing.T) {
	const wall = "\n\nWall time: 0.04 seconds\n\nCommand exited with code "
	for _, tc := range []struct {
		obs, result, level, want string
	}{
		// "ls memory/skills/vuln-verify 2>/dev/null" at the end of a status probe.
		{"cdbf7090", "RUN=run_20261015T205746Z_vuln-verify_ff2bf2 DEADLINE=2026-10-15T21:42:46Z TIMEOUT=45 SCAN=/tmp/aeon-scan-vuln-verify-1\nThu Oct 15 20:58:00 UTC 2026\nevents\nfindings-ledger.json\npending-disclosures\nskill-health\n\nmemory/logs:\n2026-10-15.md\nok" + wall + "2", "WARNING", "tool_failed: exit 2: no failure printed"},
		{"856efd56", `{"api": "repos/example-org/py-widget", "clone_url": "https://github.com/example-org/py-widget.git", "host": "github.com"}` + "\nls: cannot access 'memory/skills/vuln-verify/': No such file or directory" + wall + "2", "WARNING", "not_found: exit 2: ls: cannot access 'memory/skills/vuln-verify/': No such file or directory"},
		// A memory log whose text says "fail" and "0 failed" is still stdout.
		{"a38b0c9c", "\n### patch-rewards\n- Added WF-1234 intent tests. core 3469/3469; 10 of 18 tag tests fail on base; 13/13 checks with 0 violations.\n- run_id: run_20261015T183527Z_scanner-recall_41b635\n- status: completed\n{\"api\": \"repos/example-org/py-widget\"}" + wall + "2", "WARNING", "tool_failed: exit 2: no failure printed"},
		{"5f6435fc", "RUN=run_20261015T201158Z_vuln-verify_56af15 DL=2026-10-15T20:56:58Z TO=45\nThu Oct 15 20:12:14 UTC 2026\naeon.toml\n2026-10-15.md" + wall + "2", "WARNING", "tool_failed: exit 2: no failure printed"},
		{"10fa2b8d", "run=run_20261015T194956Z_scanner-recall_8ebecd timeout=60 GH=set\nmemory:\nMEMORY.md\n[\n  {\n    \"ghsa\": \"GHSA-fr26-jjhm-638c\",\n    \"miss_kind\": \"other_bug\",\n    \"note\": \"Different flaw, same file and class.\"\n  }\n]\ncat: memory/skills/scanner-recall/config.md: No such file or directory" + wall + "1", "WARNING", "not_found: exit 1: cat: memory/skills/scanner-recall/config.md: No such file or directory"},
		{"6fb98aa6", "# Memory\n\nShort index.\n----\n### patch-rewards\n- Hunt: libpcap. Built and ran make check clean (15192 passed, 0 failed).\n- Target github-monitor: 10 pass, 0 fail, 0 inconclusive.\n----" + wall + "1", "WARNING", "tool_failed: exit 1: no failure printed"},
		// grep exit 1: no match.
		{"bb81e6f7", "== webframe_html5 acme/webframe/core/src/main/resources/template/html5/select.ftl 21\n== ex_simple acme/webframe-examples/select.ftl 196\n75:    var ${parameters.id}Group = new Array(${parameters.listSize} + ${startCount});\n== tel telosys-tools-demo/doubleselect.ftl 4" + "\n\nWall time: 1.38 seconds\n\nCommand exited with code 1", "WARNING", "tool_failed: exit 1: no failure printed"},
		{"0c759259", "AGENTS.md\naeon.toml\nok\nrun_20261015T172256Z_variant-hunt_eecc33\noff\n45\nls: cannot access 'memory/skills/variant-hunt': No such file or directory\nmemory:\nMEMORY.md" + wall + "2", "WARNING", "not_found: exit 2: ls: cannot access 'memory/skills/variant-hunt': No such file or directory"},
		{"d8cfc9f4", "ls: cannot access '.aeon/score-prompt.txt/': Not a directory\n.aeon/run_x/:\nomp.jsonl\nReason: `gh` is not authenticated (`gh auth status`: not logged into any GitHub hosts).\nTriggering event: issue #9001 (title \"Build failure on main: please triage\").\ngrep: .aeon/score-prompt.txt/omp.jsonl: Not a directory (os error 20)\ngrep: .aeon/self/omp.jsonl: No such file or directory (os error 2)" + wall + "2", "WARNING", "not_found: exit 2: ls: cannot access '.aeon/score-prompt.txt/': Not a directory"},
		// grep -c printing 0.
		{"a4defe94", "# Read-only GitHub access for target lookups. Outbound stays off, so no write ever leaves.\n[grants.github-read]\ncapabilities = [\"repository_read\"]\n0" + wall + "1", "WARNING", "tool_failed: exit 1: no failure printed"},
		{"2c5741e5", "211:[skills.github-monitor]\n212-enabled = true\n17:# is scheduled only there; every other skill only on the owner\n\n[security]\noutbound = \"off\"\nok" + wall + "1", "WARNING", "tool_failed: exit 1: no failure printed"},
		// The real failures stay ERROR.
		{"7ad1c811", "100\nGHSA-qhrr-8q5h-9q3h 2026-10-15 medium nuget https://github.com/o/r 2 False ['https://github.com/o/r/commit/7fd78bb']\nTraceback (most recent call last):\n  File \"<stdin>\", line 8, in <module>\nIndexError: list index out of range" + wall + "1", "ERROR", "tool_failed: exit 1: IndexError: list index out of range"},
		{"e24fab12", "100\nTraceback (most recent call last):\n  File \"<stdin>\", line 5, in <module>\nTypeError: string indices must be integers, not 'str'" + wall + "1", "ERROR", "tool_failed: exit 1: TypeError: string indices must be integers, not 'str'"},
		{"e3fadc1d", "Tool call was not executed because the provider stream ended with an error before the tool could run: Refusal (cyber): This request triggered restrictions on violative cyber content", "ERROR", "refusal: Tool call was not executed"},
	} {
		level, class, reason := toolProblem(tc.result, false)
		if line := statusLine(class, reason); level != tc.level || !strings.HasPrefix(line, tc.want) {
			t.Errorf("%s: %s %q, want %s %q", tc.obs, level, line, tc.level, tc.want)
		}
	}
}

// Real shell failures that exit 1 or 2 stay ERROR: a probe is only a result
// with no line that reads as a failure.
func TestProbeExitKeepsRealFailures(t *testing.T) {
	for _, result := range []string{
		"fatal: not a git repository (or any of the parent directories): .git",
		"gh: Not Found (HTTP 404)",
		"jq: error (at <stdin>:0): Cannot index string with \"url\"",
		"curl: (22) The requested URL returned error: 404",
		"bash: line 3: syntax error near unexpected token `)'",
		"./main.go:12:3: undefined: foo",
		"=== 1 failed, 4 passed in 0.12s ===",
		"--- FAIL: TestX (0.00s)",
		"npm ERR! code ENOENT",
		"Error: Process completed with exit code 1.",
		"usage: tool [-h] cmd\ntool: error: argument cmd: invalid choice",
		"panic: runtime error: index out of range",
	} {
		for _, code := range []string{"1", "2"} {
			level, class, _ := toolProblem(result+"\nCommand exited with code "+code, false)
			if level != "ERROR" || class != "tool_failed" {
				t.Errorf("%q exit %s = %s %s, want ERROR tool_failed", result, code, level, class)
			}
		}
	}
}

// A run the provider refused after it ran is a policy skip (ledger.IsPolicySkip):
// the engine never counts it as a failure, so its root span is a WARNING with
// the reason, like a refused nested run, not an ERROR that pages.
func TestRunLevelPolicySkipAfterAttempt(t *testing.T) {
	refused := "provider refused: Refusal (cyber): This request triggered restrictions on violative cyber content"
	rec := runRecord()
	rec.SkillSuccess, rec.Error, rec.Attempts = ledger.Bool(false), refused, 1
	r := Run{Record: rec, Content: ContentFull, Attempts: []Attempt{{N: 1, Provider: "anthropic", Model: "m", Reason: "refusal", Raw: []byte(failedToolStream)}}}
	root := attrs(testClient().BuildRun(r)[0])
	if root["langfuse.observation.level"] != "WARNING" || root["langfuse.observation.metadata.error_class"] != "refusal" || root["langfuse.observation.status_message"] != statusLine("refusal", "policy skip: "+refused) {
		t.Fatalf("refused root = %v %v %q", root["langfuse.observation.level"], root["langfuse.observation.metadata.error_class"], root["langfuse.observation.status_message"])
	}
	for _, tc := range []struct {
		err, level string
	}{
		{refused, "WARNING"},
		{"skill skip: no required task ran", "WARNING"},
		{"omp exit 1: something broke", "ERROR"},
	} {
		rec.Error = tc.err
		if level, _ := runLevel(rec, 1); level != tc.level {
			t.Errorf("runLevel(%q, 1 attempt) = %s, want %s", tc.err, level, tc.level)
		}
	}
}
