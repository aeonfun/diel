package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mattn/go-isatty"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// maxResultLines caps how much of a skill's output `aeon run` prints; the
// rest stays in the output file the summary names.
const maxResultLines = 60

// stdoutIsTerminal reports whether a person is reading `aeon run`. Pipes,
// CI logs and scripts get the ledger record instead, unchanged.
var stdoutIsTerminal = func() bool {
	fd := os.Stdout.Fd()
	return isatty.IsTerminal(fd) || isatty.IsCygwinTerminal(fd)
}

// runStreams reports whether `aeon run` shows the live progress stream on
// stderr: only for a person watching an interactive run. Pipes, scripts and
// --json (which own stdout's bytes) do not get it.
func runStreams(asJSON bool) bool {
	return stdoutIsTerminal() && !asJSON
}

// writeRunResult prints a finished run: the ledger record for pipes, scripts and
// --json (exactly what `aeon run` has always printed), and the output plus a
// summary for a person at a terminal. A run a gate refused before it started
// has no more to show than its reason, so it gets the short summary off a
// terminal too; --json still prints its record.
func writeRunResult(w io.Writer, workspace string, rec *ledger.Record, asJSON, terminal bool) {
	if asJSON || (!terminal && !ledger.NotStarted(rec)) {
		b, _ := json.MarshalIndent(rec, "", "  ")
		fmt.Fprintln(w, string(b))
		return
	}
	printRunResult(w, workspace, rec)
}

// printRunResult is what a person at a terminal sees after `aeon run`: the
// skill's output, then one line saying what happened and what to type next.
func printRunResult(w io.Writer, workspace string, rec *ledger.Record) {
	ok := rec.SkillSuccess != nil && *rec.SkillSuccess
	if ok {
		if text := resultText(rec.ResultFile(workspace)); text != "" {
			fmt.Fprintln(w, text)
			fmt.Fprintln(w)
		}
	}
	for _, line := range runSummary(workspace, rec, ok) {
		fmt.Fprintln(w, line)
	}
}

func runSummary(workspace string, rec *ledger.Record, ok bool) []string {
	var head []string
	if ledger.NotStarted(rec) {
		return []string{rec.Skill + ": not run", "  " + rec.Error}
	}
	switch {
	case rec.Choice == "pending":
		head = append(head, rec.Skill+": waiting for your pick")
	case ok:
		head = append(head, rec.Skill+": done")
	default:
		head = append(head, rec.Skill+": failed")
	}
	if rec.CompletedAt != nil && !rec.CreatedAt.IsZero() {
		head = append(head, "in "+rec.CompletedAt.Sub(rec.CreatedAt).Round(time.Second).String())
	}
	if rec.ActualModel != "" {
		head = append(head, rec.ActualModel)
	}
	lines := []string{strings.Join(head, " · ")}

	if rec.ModelSwap != "" {
		lines = append(lines, "  warning: "+rec.ModelSwap)
	}
	if rec.Unmasked != "" {
		lines = append(lines, "  warning: "+rec.Unmasked)
	}
	if !ok && rec.Error != "" {
		lines = append(lines, "  "+rec.Error)
	}
	if rec.Remedy != "" {
		lines = append(lines, "  what to do: "+rec.Remedy)
	}
	if ok && rec.ResultPath != "" {
		lines = append(lines, "  output: "+relTo(workspace, rec.ResultFile(workspace)))
	}
	// A failed run's partial output is not dumped inline, but if the skill got
	// far enough to write a file, name it so the work is not lost.
	if !ok && rec.ResultPath != "" {
		if fi, err := os.Stat(rec.ResultFile(workspace)); err == nil && fi.Size() > 0 {
			lines = append(lines, "  partial output: "+relTo(workspace, rec.ResultFile(workspace)))
		}
	}
	switch {
	case rec.Choice == "pending":
		lines = append(lines, "  pick one: aeon choose "+rec.ID+" a|b|neither")
	case rec.Approval != nil && rec.Approval.State == ledger.ApprovalPending:
		lines = append(lines, "  approval needed: "+rec.Approval.Ref, "  aeon approve "+rec.ID+"   (or --reject)")
	case !ok:
		lines = append(lines, "  details: aeon trace "+rec.ID)
	}
	return lines
}

// resultText returns the run's canonical output, cut to maxResultLines. It reads
// line by line and holds only the lines it prints, so a pathologically large
// output file is bounded in memory rather than read whole.
func resultText(path string) string {
	if path == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	kept := make([]string, 0, maxResultLines)
	extra := 0
	for sc.Scan() {
		if len(kept) < maxResultLines {
			kept = append(kept, sc.Text())
			continue
		}
		extra++
	}
	// Match the old strings.TrimRight(b, "\n"): drop trailing blank lines so a
	// file ending in a newline does not print a dangling empty line.
	if extra == 0 {
		for len(kept) > 0 && kept[len(kept)-1] == "" {
			kept = kept[:len(kept)-1]
		}
	}
	text := strings.Join(kept, "\n")
	if extra == 0 {
		return text
	}
	return text + fmt.Sprintf("\n… %d more lines", extra)
}

func relTo(base, path string) string {
	if rel, err := filepath.Rel(base, path); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return path
}

// clipLine cuts s to at most n runes, marking the cut.
func clipLine(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}
