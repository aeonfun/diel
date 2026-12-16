package omp

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// feedProgress writes the given omp --mode json lines to a progressRenderer in
// arbitrary chunks (to prove it reassembles lines across Write boundaries) and
// returns the rendered lines. cost is nil, so no status line is mixed in.
func feedProgress(t *testing.T, secrets []string, chunks ...string) []string {
	t.Helper()
	var buf bytes.Buffer
	r := newProgressRenderer(&buf, secrets, nil)
	for _, c := range chunks {
		if _, err := r.Write([]byte(c)); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	out := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(out) == 1 && out[0] == "" {
		return nil
	}
	return out
}

// The live view renders one line per tool call (deduped by call id) and the
// first line of each new assistant message, in stream order, and never the
// coalescer-thinned update snapshots. A secret in a tool argument is masked
// before the line is written.
func TestProgressRendererFormatsAndMasks(t *testing.T) {
	t.Parallel()
	const secret = "fake-live-credential-0123456789"
	got := feedProgress(t, []string{secret},
		`{"type":"turn_start"}`+"\n",
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Scanning the workspace.\nmore detail here"}],"stopReason":"toolUse"}}`+"\n",
		`{"type":"tool_execution_start","toolCallId":"t1","toolName":"read","args":{"path":"diel.toml"}}`+"\n",
		`{"type":"tool_execution_update","toolCallId":"t1","toolName":"read","partialResult":{"content":[]}}`+"\n",
		`{"type":"tool_execution_start","toolCallId":"t1","toolName":"read","args":{"path":"diel.toml"}}`+"\n",
		`{"type":"tool_execution_start","toolCallId":"t2","toolName":"bash","args":{"command":"curl -H token:`+secret+` https://api"}}`+"\n",
		`{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"Scanning the workspace.\nmore detail here"}],"stopReason":"toolUse"}}`+"\n",
		`{"type":"turn_start"}`+"\n",
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Done, all set."}],"stopReason":"stop"}}`+"\n",
	)
	want := []string{
		"Scanning the workspace.",
		"\u00b7 read diel.toml",
		"\u00b7 bash curl -H token:" + Redacted + " https://api",
		"Done, all set.",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("progress =\n%#v\nwant\n%#v", got, want)
	}
	for _, line := range got {
		if strings.Contains(line, secret) {
			t.Fatalf("secret leaked into a progress line: %q", line)
		}
	}
}

// A credential split across the chunk boundaries a Write arrives in is still
// masked: the renderer only classifies whole lines, so a line is masked once it
// is complete regardless of how the bytes were delivered.
func TestProgressRendererMasksAcrossWriteChunks(t *testing.T) {
	t.Parallel()
	const secret = "fake-live-credential-0123456789"
	line := `{"type":"tool_execution_start","toolCallId":"t1","toolName":"bash","args":{"command":"echo ` + secret + `"}}` + "\n"
	got := feedProgress(t, []string{secret}, line[:40], line[40:])
	want := []string{"\u00b7 bash echo " + Redacted}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("progress = %#v, want %#v", got, want)
	}
}

// With no Progress writer the stdout fan-out is exactly what it was before, and
// with one the raw stream (RawJSONL) and the parsed result are unchanged: the
// progress view is additive and never touches the canonical result.
func TestRunProgressIsAdditive(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	isolateOMPResolution(t)
	dir := t.TempDir()
	bin := writeFakeOMP(t, dir)

	run := func(progress *bytes.Buffer) Result {
		t.Helper()
		req := Request{Binary: bin, Workspace: dir, Prompt: "hi"}
		if progress != nil {
			req.Progress = progress
		}
		res, err := (Exec{}).Run(context.Background(), req)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		return res
	}

	base := run(nil)
	var prog bytes.Buffer
	withProg := run(&prog)

	if !bytes.Equal(base.RawJSONL, withProg.RawJSONL) {
		t.Fatalf("raw stream changed when Progress was set")
	}
	if base.Text != withProg.Text || base.Text != "all done" {
		t.Fatalf("result text = %q / %q, want %q", base.Text, withProg.Text, "all done")
	}
	// Separation: the progress sink holds the human-readable view, not the raw
	// JSONL, and carries the activity and an elapsed/cost status line.
	view := prog.String()
	if strings.Contains(view, `{"type":`) {
		t.Fatalf("progress sink carried raw JSONL, not a rendered view:\n%s", view)
	}
	for _, want := range []string{"\u00b7 read diel.toml", "Looking at the config.", "$"} {
		if !strings.Contains(view, want) {
			t.Fatalf("progress view missing %q:\n%s", want, view)
		}
	}
}

// writeFakeOMP writes a POSIX-shell stand-in for omp that prints a small
// --mode json stream: a tool call, assistant narration, and a final answer.
func writeFakeOMP(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "omp")
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo 'omp/18.8.3'
  exit 0
fi
printf '%s\n' '{"type":"turn_start"}'
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Looking at the config."}],"stopReason":"toolUse"}}'
printf '%s\n' '{"type":"tool_execution_start","toolCallId":"t1","toolName":"read","args":{"path":"diel.toml"}}'
printf '%s\n' '{"type":"tool_execution_end","toolCallId":"t1","toolName":"read","result":{"content":[{"type":"text","text":"[skills]"}]},"isError":false}'
printf '%s\n' '{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"Looking at the config."}],"stopReason":"toolUse"}}'
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"all done"}],"stopReason":"stop"}}'
printf '%s\n' '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"all done"}]}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// The elapsed/cost status line is written before the first rendered line and
// then no more often than progressStatusEvery.
func TestProgressRendererStatusThrottled(t *testing.T) {
	var buf bytes.Buffer
	var cost float64
	r := newProgressRenderer(&buf, nil, func() float64 { return cost })
	orig := progressStatusEvery
	t.Cleanup(func() { progressStatusEvery = orig })
	progressStatusEvery = time.Hour // only the first status may appear in this test
	emit := func(line string) {
		if _, err := r.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	cost = 0.01
	emit(`{"type":"tool_execution_start","toolCallId":"a","toolName":"read","args":{"path":"x"}}`)
	cost = 0.02
	emit(`{"type":"tool_execution_start","toolCallId":"b","toolName":"read","args":{"path":"y"}}`)
	if n := strings.Count(buf.String(), "$"); n != 1 {
		t.Fatalf("status lines = %d, want exactly 1 (throttled):\n%s", n, buf.String())
	}
}

// A long silent tool call still refreshes the status line: the dropped
// tool_execution_update snapshots it streams count as events for the throttle,
// so the view can tell a busy run from a wedged one.
func TestProgressRendererStatusOnSilentToolUpdates(t *testing.T) {
	var buf bytes.Buffer
	r := newProgressRenderer(&buf, nil, func() float64 { return 0.5 })
	orig := progressStatusEvery
	t.Cleanup(func() { progressStatusEvery = orig })
	progressStatusEvery = 0 // every event may write a status line
	lines := []string{
		`{"type":"tool_execution_start","toolCallId":"a","toolName":"bash","args":{"command":"scan"}}`,
		`{"type":"tool_execution_update","toolCallId":"a","toolName":"bash","partialResult":{"content":[]}}`,
		`{"type":"tool_execution_update","toolCallId":"a","toolName":"bash","partialResult":{"content":[]}}`,
	}
	for _, l := range lines {
		if _, err := r.Write([]byte(l + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(buf.String(), "$0.50"); n != len(lines) {
		t.Fatalf("status lines = %d, want %d (one per event, updates included):\n%s", n, len(lines), buf.String())
	}
	if n := strings.Count(buf.String(), "· bash scan"); n != 1 {
		t.Fatalf("tool line rendered %d times, want 1:\n%s", n, buf.String())
	}
}

// Model-controlled text never carries terminal control or format characters to
// the operator's terminal: an OSC 52 clipboard write, a bell, a bidi override
// and a zero-width space in narration or a tool argument are dropped. A
// character slipped inside a credential does not hide it from the mask.
func TestProgressRendererStripsControlChars(t *testing.T) {
	t.Parallel()
	const secret = "fake-live-credential-0123456789"
	split := secret[:10] + "\u200b" + secret[10:]
	got := feedProgress(t, []string{secret},
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Reading\u001b]52;c;cHduZWQ=\u0007 the\u202e repo\u200b."}],"stopReason":"toolUse"}}`+"\n",
		`{"type":"tool_execution_start","toolCallId":"t1","toolName":"bash","args":{"command":"echo \u001b[2J`+split+`"}}`+"\n",
	)
	want := []string{
		"Reading]52;c;cHduZWQ= the repo.",
		"· bash echo [2J" + Redacted,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("progress =\n%#v\nwant\n%#v", got, want)
	}
	for _, line := range got {
		for _, c := range line {
			if c == 0x1b || c == 0x07 || c == 0x202e || c == 0x200b {
				t.Fatalf("control or format rune U+%04X reached the view: %q", c, line)
			}
		}
	}
}

// A line cut at progressWidth stays valid UTF-8: a multibyte rune straddling the
// limit is dropped whole, never split into a stray byte.
func TestProgressRendererCutsOnRuneBoundary(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("a", progressWidth-1) + "ééé"
	got := feedProgress(t, nil,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"`+text+`"}],"stopReason":"stop"}}`+"\n",
	)
	if len(got) != 1 {
		t.Fatalf("progress = %#v, want one line", got)
	}
	if !utf8.ValidString(got[0]) {
		t.Fatalf("cut line is not valid UTF-8: %q", got[0])
	}
	if want := strings.Repeat("a", progressWidth-1) + "..."; got[0] != want {
		t.Fatalf("cut line = %q, want %q", got[0], want)
	}
}
