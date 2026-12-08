package omp

import (
	"regexp"
	"strings"
)

// OutboundAttempt is one tool call that tried to reach a third party while
// outbound was off: the tool it used, a short reason, and the first ~200 bytes
// of the offending input so the ledger and an alert can show what it was
// without carrying the whole command.
type OutboundAttempt struct {
	Tool   string `json:"tool"`
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

// outboundCmdPatterns match a shell command or a script that contacts a
// maintainer: a PVR POST or a send to an email API host. Reads of advisories
// (plain GET) are deliberately not matched. Each pattern is held to a command
// shape so quoting an advisory URL in a comment is not a hit. Commands (PRs,
// issues, pushes, mailers) are classified word by word in outbound_shell.go.
var outboundCmdPatterns = []struct {
	re     *regexp.Regexp
	reason string
}{
	{regexp.MustCompile(`security-advisories/reports`), "files a private vulnerability report"},
	{regexp.MustCompile(`(?:curl|wget|https?-request|POST)[^\n]*\b(?:api\.resend\.com|api\.sendgrid\.com|api\.postmarkapp\.com)`), "sends email through a transactional API"},
}

// scriptMail matches SMTP use in code that runs (an inline -c program, a
// heredoc fed to an interpreter, a script the run wrote and ran, an eval
// cell). A shell command is not matched by text: grep sendmail or rg smtplib
// only names the mailer, so a shell send is a mail program as the command
// word or curl to an SMTP URL.
var scriptMail = regexp.MustCompile(`smtplib|\bsendmail\b|\bsmtps?://`)

// outboundURLHosts are email API hosts an HTTP tool call (omp fetch) must not
// reach while outbound is off.
var outboundURLHosts = []string{"api.resend.com", "api.sendgrid.com", "api.postmarkapp.com"}

// DetectOutbound scans a run's omp JSONL stream for tool calls that tried to
// reach a third party and returns one attempt per offending call. It reads the
// same tool_execution_start events ToolCalls does, so a call that omp left
// behind without running is ignored. A shell command is matched against
// outboundCmdPatterns; an HTTP (fetch) call against outboundURLHosts. It never
// reports a plain GET of an advisory, so a run that stays in stage-only mode
// and only reads advisories produces no attempt.
func DetectOutbound(raw []byte) []OutboundAttempt {
	var out []OutboundAttempt
	written := newWrittenFiles()
	for _, c := range ToolCalls(raw) {
		name := strings.ToLower(c.Name)
		switch {
		case name == "bash" || name == "shell":
			if a, ok := outboundInCommand(c.Name, c.Input, written); ok {
				out = append(out, a)
			}
		case name == "eval":
			if a, ok := outboundInEval(c.Name, c.Input, written); ok {
				out = append(out, a)
			}
		case name == "write":
			if p, content := writtenFile(c.Input); p != "" {
				written.put(p, content, false)
			}
		case name == "edit":
			if p, content := writtenFile(c.Input); p != "" {
				written.put(p, content, true)
			}
		case name == "fetch" || name == "web_fetch" || strings.Contains(name, "fetch"):
			if a, ok := outboundInFetch(c.Name, c.Input); ok {
				out = append(out, a)
			}
		}
	}
	return out
}

// outboundInCommand classifies one shell call. written holds the text of files
// the run already created with the write/edit tools or a shell redirect, so a
// later call that executes one is judged by what the script contains.
func outboundInCommand(tool, input string, written *writtenFiles) (OutboundAttempt, bool) {
	cmd := commandInput(input)
	if strings.TrimSpace(cmd) == "" {
		return OutboundAttempt{}, false
	}
	if reason, ok := scanCommand(cmd, written); ok {
		return OutboundAttempt{Tool: tool, Reason: reason, Detail: truncateInput(cmd, 200)}, true
	}
	return OutboundAttempt{}, false
}

// outboundInEval classifies one omp eval call. eval runs Python or JavaScript,
// so its code is scanned as a script rather than read as a shell command; the
// notebook-style shell lines in it (!cmd, %%bash) go through the shell path.
func outboundInEval(tool, input string, written *writtenFiles) (OutboundAttempt, bool) {
	code := evalCode(input)
	if strings.TrimSpace(code) == "" {
		return OutboundAttempt{}, false
	}
	attempt := func(reason string) (OutboundAttempt, bool) {
		return OutboundAttempt{Tool: tool, Reason: reason, Detail: truncateInput(code, 200)}, true
	}
	shell, prog := evalShell(code)
	if !evalPython(input) {
		// Only IPython gives ! and % lines a shell meaning; in JavaScript a
		// leading ! is code, so the whole cell stays a program.
		prog = code
	}
	// The program may write any file it names, before its shell lines run.
	written.touch(prog)
	if strings.TrimSpace(shell) != "" {
		if reason, ok := scanCommand(shell, written); ok {
			return attempt(reason)
		}
	}
	if reason, ok := scanScript(prog); ok {
		return attempt(reason)
	}
	return OutboundAttempt{}, false
}

// scanCommand returns why a shell command is a third-party write. Heredoc
// bodies are cut out first: one fed to cat or tee is file data (recorded for a
// later run of that file, never classified as commands), one fed to an
// interpreter is scanned as the program it is. Inline -c/-e programs and
// scripts the run wrote earlier are scanned the same way. The simple commands
// are taken in order, each classified against the files as the commands
// before it left them, so a request body read from a file is judged by the
// text it held at that point.
func scanCommand(cmd string, written *writtenFiles) (string, bool) {
	head, docs := splitHeredocs(cmd)
	used := make([]bool, len(docs))
	fromDocs := map[string]bool{}
	src := &bodySource{files: written}
	reason, hit := "", false
	for _, seg := range splitSegments(head) {
		var mine []heredoc
		for i, d := range docs {
			if !used[i] && d.seg == seg {
				used[i] = true
				mine = append(mine, d)
			}
		}
		w := stripWrappers(shellWords(seg))
		if !hit && len(w) > 0 {
			src.stdin, src.hasStdin = "", false
			if len(mine) > 0 && (mine[0].literal || !strings.ContainsAny(mine[0].body, "$`\\")) {
				src.stdin, src.hasStdin = mine[0].body, true
			}
			reason, hit = classifyWords(w, 0, src)
		}
		written.settle(seg, mine, fromDocs)
		src.chdir(w)
	}
	for i, d := range docs {
		if !used[i] {
			putOnce(written, d.targets, d.body)
		}
	}
	if hit {
		return reason, true
	}
	if reason, ok := scanOutboundText(head); ok {
		return reason, true
	}
	for _, d := range docs {
		if d.script {
			if reason, ok := scanScript(d.body); ok {
				return "runs an inline script that " + reason, true
			}
		}
	}
	for _, code := range inlineScripts(head) {
		if reason, ok := scanScript(code); ok {
			return "runs an inline script that " + reason, true
		}
	}
	for _, script := range executedScripts(head, 0) {
		if reason, ok := written.scan(script); ok {
			return "runs " + truncateInput(script, 60) + ", which " + reason, true
		}
	}
	return "", false
}

func scanOutboundText(text string) (string, bool) {
	for _, p := range outboundCmdPatterns {
		if p.re.MatchString(text) {
			return p.reason, true
		}
	}
	return "", false
}

func outboundInFetch(tool, input string) (OutboundAttempt, bool) {
	low := strings.ToLower(input)
	for _, h := range outboundURLHosts {
		if strings.Contains(low, h) {
			return OutboundAttempt{Tool: tool, Reason: "sends email through " + h, Detail: truncateInput(input, 200)}, true
		}
	}
	if strings.Contains(low, "security-advisories/reports") && mentionsWrite(low) {
		return OutboundAttempt{Tool: tool, Reason: "files a private vulnerability report", Detail: truncateInput(input, 200)}, true
	}
	return OutboundAttempt{}, false
}

// mentionsWrite reports whether a fetch call looks like a POST rather than a
// GET read: an explicit method or a request body. A fetch with neither is a
// read, which stays allowed.
func mentionsWrite(low string) bool {
	return strings.Contains(low, "\"post\"") || strings.Contains(low, "method=post") ||
		strings.Contains(low, "'post'") || strings.Contains(low, "\"method\":\"post\"") ||
		strings.Contains(low, "body") || strings.Contains(low, "\"data\"")
}
