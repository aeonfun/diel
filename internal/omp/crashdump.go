package omp

import (
	"regexp"
	"strings"
)

var (
	dumpANSIRE   = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	dumpSourceRE = regexp.MustCompile(`^\s*\d+ \|`)
	dumpFrameRE  = regexp.MustCompile(`^\s*at \S.*(\$bunfs|\.js:|\.ts:|:\d+:\d+\)?\s*$)`)
	dumpCaretRE  = regexp.MustCompile(`^\s*\^\s*$`)
	dumpErrorRE  = regexp.MustCompile(`^\s*error:\s*(.+)$`)
)

// StripCrashDump turns the dump bun prints for an uncaught omp error (a few
// lines of omp's bundled source, a caret, "error: <message>", omp's own advice
// and an "at ..." stack) into just the message: "No API key found for
// openrouter." instead of a page of minified source that lands in the run
// record, the terminal and alerts. Only text with both a source excerpt line
// and a stack frame in omp's bundle ($bunfs/) is a dump; anything else (a
// numbered listing a tool printed next to an "error:" line) comes back
// unchanged.
func StripCrashDump(s string) string {
	plain := dumpANSIRE.ReplaceAllString(s, "")
	lines := strings.Split(plain, "\n")
	source, frame := false, false
	for _, l := range lines {
		if dumpSourceRE.MatchString(l) {
			source = true
		}
		if strings.Contains(l, "$bunfs/") && dumpFrameRE.MatchString(l) {
			frame = true
		}
	}
	if !source || !frame {
		return s
	}
	var kept []string
	for i, l := range lines {
		if m := dumpErrorRE.FindStringSubmatch(l); m != nil {
			// The message runs to the first blank line; what follows it is
			// omp's interactive advice (/login, a temp agent.db path) and the
			// stack, neither of which applies to an diel run.
			msg := []string{strings.TrimSpace(m[1])}
			for _, n := range lines[i+1:] {
				if strings.TrimSpace(n) == "" || dumpFrameRE.MatchString(n) {
					break
				}
				msg = append(msg, strings.TrimSpace(n))
			}
			return strings.Join(msg, " ")
		}
		if dumpSourceRE.MatchString(l) || dumpFrameRE.MatchString(l) || dumpCaretRE.MatchString(l) {
			continue
		}
		if t := strings.TrimSpace(l); t != "" {
			kept = append(kept, t)
		}
	}
	return strings.Join(kept, "\n")
}
