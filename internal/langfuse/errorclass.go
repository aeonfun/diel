package langfuse

import (
	"regexp"
	"strings"
)

// errorClasses is the error_class list every Langfuse sender we own uses, so
// one project evaluator can chart failures across them. Never add values here.
var errorClasses = []string{
	"timeout", "rate_limit", "credits", "auth", "upstream_error", "network",
	"bad_request", "not_found", "parse", "empty_output", "no_tool_call",
	"context_limit", "refusal", "tool_denied", "tool_failed", "budget_cap",
	"breaker", "cancelled", "other",
	// Added 2026-10-19, appended so the existing category values stay put.
	"plan_limit",
}

type classRule struct {
	class string
	re    *regexp.Regexp
}

// classRules is the shared text fallback, ported as is: first match wins, so
// order matters. Senders set the class from facts (exit code, stop reason,
// cascade class) first and read the text only when they have none.
var classRules = func() []classRule {
	rules := [][2]string{
		{"refusal", `refusal \(|usage policy|violative|content (policy|filter)|safety system`},
		{"tool_denied", `^denied:|permission for this|doesn't want to proceed|permission denied by|not allowed by|denied by (the )?(user|classifier|policy)`},
		{"tool_denied", `^blocked:|hook error|blocked by (a )?hook|isolated in the worktree|cannot create agent worktree`},
		{"bad_request", `has not been read yet|string to replace|inputvalidationerror|file has been modified since`},
		{"timeout", `time ?out|timed out|deadline|etimedout|wall_timeout|exceeded .*timeout|\brc 124\b|^timeout$`},
		// A subscription's own cap (Claude weekly/session limit, Codex or Kimi
		// plan limit): not a transient rate limit, not a self-set budget. It
		// comes before the 429 rule, since a spent plan answers 429 too.
		{"plan_limit", `usage_limit_(reached|exceeded)|(hit|reached) your ([\w-]+ )?(usage |session )?limit|(weekly|daily|monthly|5-hour|plan|subscription) (usage )?limit`},
		{"credits", `credits_exhausted|quota_exceeded|\b402\b|insufficient (credit|fund|balance)|payment required|out of credits|credit balance`},
		{"rate_limit", `\b429\b|rate.?limit|too many requests|throttl|quota|resource_exhausted`},
		{"auth", `requires? a personal token|api key required|missing (api )?key|\b40[13]\b|unauthori[sz]ed|forbidden|invalid (api )?key|authenticat|login expired|token expired|not logged in`},
		{"upstream_error", `\b5(0[0-9]|2[0-9])\b|provider returned error|finish_reason=error|^provider \d+|bad gateway|service unavailable|internal server error|overloaded|upstream|<!doctype html|cloudflare|gateway`},
		// The provider dropping a client that went away (a killed or timed-out
		// run) is the run ending, not the network failing.
		{"cancelled", `client has disconnected`},
		{"network", `econnreset|econnrefused|enotfound|socket|connection (reset|refused|error|closed)|fetch failed|network|dns|ssl|tls`},
		{"context_limit", `context (length|window)|too long|max(imum)? ?tokens|prompt is too long|finish_reason.?length|truncat`},
		{"budget_cap", `budget|max_turns|max turns|spend cap|cost cap|limit reached|session limit|usage limit|error_max`},
		{"no_tool_call", `no.?tool.?call|without (a )?tool call`},
		{"empty_output", `empty (completion|response|output|reply|content|result|translation)|translation failed|no content|returned empty|no output`},
		{"bad_request", `missing required param|invalid format|must be a|no valid address|reasoning is mandatory|\b400\b|bad request|invalid (argument|param|request|input)|unsupported`},
		{"parse", `unterminated string|expecting (value|property)|json|parse|decod|unexpected token|malformed|invalid format|schema|validation|pydantic|could not extract`},
		{"not_found", `no \w+ found|\b404\b|not found|no such file|enoent|does not exist|unknown (tool|model|route)`},
		{"breaker", `too_many_failures|circuit (open|breaker)|route blocked`},
		{"cancelled", `cancel|abort|interrupt|killed|sigterm`},
		{"tool_failed", `shell command failed|^exit_code:|exit code|exited with code|command exited|^exit \d+`},
		{"tool_failed", `^error:|<tool_use_error>|error_during_execution`},
	}
	out := make([]classRule, len(rules))
	for i, r := range rules {
		out[i] = classRule{r[0], regexp.MustCompile(`(?im)` + r[1])}
	}
	return out
}()

// classify reads a free-text error (its first 400 bytes) as one error class.
func classify(text string) string {
	head := text
	if len(head) > 400 {
		head = strings.ToValidUTF8(head[:400], "")
	}
	if strings.TrimSpace(head) == "" {
		return "other"
	}
	for _, r := range classRules {
		if r.re.MatchString(head) {
			return r.class
		}
	}
	return "other"
}

// cascadeClasses maps the cascade's failure classes (omp.Classify) onto the
// shared list.
var cascadeClasses = map[string]string{
	"timeout":                "timeout",
	"rate_limited":           "rate_limit",
	"quota_exceeded":         "credits",
	"credits_exhausted":      "credits",
	"subscription_exhausted": "plan_limit",
	"unavailable":            "upstream_error",
	"model_not_found":        "not_found",
	"auth":                   "auth",
	"auth_invalid":           "auth",
	"auth_missing":           "auth",
	"refusal":                "refusal",
}

// problem marks s ERROR or WARNING with its error_class and the one-line
// status message "<class>: <reason>". ERROR also fails the OTLP span.
func (s *Span) problem(level, class, reason string) {
	msg := statusLine(class, reason)
	s.set("langfuse.observation.level", level)
	s.set("langfuse.observation.status_message", msg)
	s.set("langfuse.observation.metadata.error_class", class)
	if level == "ERROR" {
		s.Error = msg
	}
}

// statusLine is "<class>: <reason>" on one line, at most 200 bytes. The text
// it reads has already been through the run's secret redaction.
func statusLine(class, reason string) string {
	line := class + ": " + strings.Join(strings.Fields(reason), " ")
	if len(line) > 200 {
		line = strings.ToValidUTF8(line[:200], "")
	}
	return line
}

var (
	exitLine = regexp.MustCompile(`(?im)^command exited with code (\d+)\s*$`)
	errLine  = regexp.MustCompile(`(?i)error|fail|fatal|panic|denied|not found|no such|cannot|can't|unable|invalid|exception|refus`)
	// missingLine is a shell tool's own report of a path that is not there:
	// "ls: cannot access 'x': No such file or directory", "cat: x: No such
	// file or directory", "grep: x: Not a directory".
	missingLine = regexp.MustCompile(`(?i)^[\w./+-]+: .*(no such file|cannot access|not a directory|does not exist|can't open|cannot open)`)
	// failLines are lines that only a real failure prints: a Python
	// traceback or exception, a fatal or panic, a test runner's failure
	// summary, a compiler diagnostic, an HTTP error, or a command reporting
	// an error about itself. Words like "failed" inside ordinary output
	// (a memory log saying "0 failed") are not enough.
	failLines = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^traceback \(most recent call last\)`),
		regexp.MustCompile(`(?i)^[\w.]*(error|exception)(:|\s|$)`),
		regexp.MustCompile(`(?i)^(fatal|panic)\b`),
		regexp.MustCompile(`^(FAIL|FAILED|ERROR)\b|^--- FAIL`),
		regexp.MustCompile(`(?i)\b[1-9]\d* (failed|errors?)\b`),
		regexp.MustCompile(`(?i)^npm err!`),
		regexp.MustCompile(`\bHTTP [45]\d\d\b`),
		regexp.MustCompile(`^\S+\.\w+:\d+:\d+: `),
		regexp.MustCompile(`(?i)^[\w./+-]+:( line \d+:)? .*\b(error|fatal|failed|denied|invalid|unable|illegal|unknown|unrecognized|usage|not permitted|command not found|syntax|unterminated|unexpected)\b`),
	}
)

// probeExit reads a bash result that exited 1 or 2 as a probe that came back
// empty, not a failure: a check for an optional file that is absent ("ls x
// 2>/dev/null", "cat config.md"), grep finding no match, test or [ ] being
// false. It is a probe when no line reads as a real failure (failLines); a
// missing-path line, when there is one, is its reason. A missing path is
// checked before the failure words, so "grep: x: Not a directory (os error
// 20)" stays a missing path.
func probeExit(result, code string) (probe bool, missing string) {
	if code != "1" && code != "2" {
		return false, ""
	}
	for _, l := range strings.Split(result, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || exitLine.MatchString(l) || strings.HasPrefix(l, "[Some lines truncated") {
			continue
		}
		if missingLine.MatchString(l) {
			if missing == "" {
				missing = firstLine(l)
			}
			continue
		}
		for _, re := range failLines {
			if re.MatchString(l) {
				return false, ""
			}
		}
	}
	return true, missing
}

// toolProblem classifies a failed tool call from its result text: refusal when
// the stream ended on one, timeout on a deadline, tool_denied when Aeon Next's
// own guard blocked it, not_found (a WARNING, the model just looks elsewhere)
// for a missing path, tool_failed otherwise. A shell exit 1 or 2 that printed
// no real failure is a probe that came back empty (probeExit): a WARNING,
// not_found when it named a missing path, else tool_failed. The reason is the
// exit code and the first line that reads as an error.
func toolProblem(result string, refused bool) (level, class, reason string) {
	code := ""
	if m := exitLine.FindAllStringSubmatch(result, -1); len(m) > 0 {
		code = m[len(m)-1][1]
	}
	text := classify(result)
	probe, missing := probeExit(result, code)
	switch {
	case text == "refusal" || (refused && code == ""):
		class = "refusal"
	case code == "124" || (code == "" && text == "timeout") || strings.Contains(strings.ToLower(lastLine(result)), "timed out"):
		class = "timeout"
	case strings.Contains(result, "Aeon Next blocked this action"):
		class = "tool_denied"
	case probe && missing != "":
		return "WARNING", "not_found", "exit " + code + ": " + missing
	case probe:
		return "WARNING", "tool_failed", "exit " + code + ": no failure printed"
	case code == "" && text == "not_found":
		class = "not_found"
	case code == "" && text != "other":
		class = text
	default:
		class = "tool_failed"
	}
	level = "ERROR"
	if class == "not_found" {
		level = "WARNING"
	}
	if code != "" {
		reason = "exit " + code
	}
	line := errorLine(result)
	if line == "" && code == "" {
		// No exit code: the result is the tool's own message (omp's "Path
		// not found", "Tool call was not executed"), not a command's stdout.
		line = firstLine(result)
	}
	if line != "" {
		if reason != "" {
			reason += ": "
		}
		reason += line
	}
	if reason == "" {
		reason = "tool call failed"
	}
	return level, class, reason
}

// errorLine is the first line of a tool result that reads as an error,
// skipping omp's own exit-code and truncation notes; "" when none does. It
// does not fall back to the first line: after an exit code that is stdout (a
// run id, a file listing), and a status message holding it mislabels the call.
func errorLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || exitLine.MatchString(l) || strings.HasPrefix(l, "[Some lines truncated") {
			continue
		}
		if errLine.MatchString(l) {
			return firstLine(l)
		}
	}
	return ""
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

// genClass is the class of a failed model call: refusal and the rest from its
// error text; a bare "aborted" is cancelled, a bare provider "error" upstream.
func genClass(err string) string {
	switch c := classify(err); {
	case c != "other":
		return c
	case err == "aborted":
		return "cancelled"
	case err == "error":
		return "upstream_error"
	default:
		return c
	}
}

// exitClass is the class of a nonzero sub-agent or process exit.
func exitClass(code int, stderr string) string {
	if code == 124 {
		return "timeout"
	}
	if c := classify(stderr); c == "refusal" || c == "timeout" {
		return c
	}
	return "tool_failed"
}
