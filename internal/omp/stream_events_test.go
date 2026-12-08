package omp

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

// emitLines runs omp --mode json lines through emitFromLine and returns what a
// chat UI would receive, as "kind:text".
func emitLines(lines ...string) []string {
	var got []string
	st := &streamState{}
	for _, l := range lines {
		emitFromLine([]byte(l), func(ev StreamEvent) { got = append(got, ev.Kind+":"+ev.Text) }, st)
	}
	return got
}

// omp announces a tool as tool_execution_start with toolName/toolCallId/args;
// the old matcher looked for tool_use/tool_call and a name field, which omp
// never prints, so the chat never showed tool activity.
func TestEmitFromLineShowsToolExecution(t *testing.T) {
	t.Parallel()
	got := emitLines(
		`{"type":"tool_execution_start","toolCallId":"toolu_01","toolName":"read","args":{"path":"aeon.toml"},"intent":"Reading config"}`,
		`{"type":"tool_execution_update","toolCallId":"toolu_01","toolName":"read","args":{"path":"aeon.toml"},"partialResult":{"content":[]}}`,
		`{"type":"tool_execution_end","toolCallId":"toolu_01","toolName":"read","result":{"content":[{"type":"text","text":"[skills]"}]},"isError":false}`,
		`{"type":"tool_execution_start","toolCallId":"toolu_01","toolName":"read","args":{"path":"aeon.toml"}}`,
		`{"type":"tool_execution_start","toolCallId":"toolu_02","toolName":"grep","args":{"pattern":"cron =\n"}}`,
		`{"type":"tool_execution_start","toolCallId":"toolu_03","toolName":"edit","args":{"edits":[]}}`,
	)
	want := []string{"tool:read aeon.toml", "tool:grep cron =", "tool:edit"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %q, want %q", got, want)
	}
}

// In --mode json, message_update carries only the delta (assistantMessageEvent),
// never the growing message, so text used to arrive one whole message at a time
// on message_end. Deltas now stream as they come, and the final message adds
// only what they missed.
func TestEmitFromLineStreamsTextDeltas(t *testing.T) {
	t.Parallel()
	got := emitLines(
		`{"type":"agent_start"}`,
		`{"type":"turn_start"}`,
		`{"type":"message_start","message":{"role":"user","content":[{"type":"text","text":"set cron"}]}}`,
		`{"type":"message_start","message":{"role":"assistant","content":[],"provider":"anthropic","model":"claude-sonnet-5","stopReason":"stop"}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"start"}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"plan"}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_start","contentIndex":1}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"\n\nChecking "}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"the config."}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_end","contentIndex":1,"content":"\n\nChecking the config."}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"done","reason":"toolUse"}}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","thinking":"plan"},{"type":"text","text":"\n\nChecking the config."},{"type":"toolCall","id":"toolu_01","name":"read","arguments":{"path":"aeon.toml"}}],"stopReason":"toolUse"}}`,
		`{"type":"tool_execution_start","toolCallId":"toolu_01","toolName":"read","args":{"path":"aeon.toml"}}`,
		`{"type":"tool_execution_end","toolCallId":"toolu_01","toolName":"read","result":{"content":[{"type":"text","text":"[skills]"}]},"isError":false}`,
		`{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"\n\nChecking the config."}],"stopReason":"toolUse"},"toolResults":[]}`,
		`{"type":"turn_start"}`,
		`{"type":"message_start","message":{"role":"assistant","content":[]}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"Done"}}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Done, cron set."}],"stopReason":"stop"}}`,
		`{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"Done, cron set."}],"stopReason":"stop"},"toolResults":[]}`,
		`{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"Done, cron set."}]}]}`,
	)
	want := []string{
		"text:\n\nChecking ",
		"text:the config.",
		"tool:read aeon.toml",
		"text:Done",
		"text:, cron set.", // message_end is authoritative for what the deltas missed
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %q, want %q", got, want)
	}
}

// One oversized line (a large tool result) used to stop the 4MB-capped scanner:
// the rest of the stream was never read, the final answer was lost, and omp
// could block on a full pipe. Every line after it must still be read.
func TestStreamReadsPastOversizedLine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "omp")
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo 'omp/18.6.3'
  exit 0
fi
printf '%s\n' '{"type":"message_start","message":{"role":"assistant","content":[]}}'
printf '%s\n' '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"Reading."}}'
printf '%s\n' '{"type":"tool_execution_start","toolCallId":"toolu_01","toolName":"read","args":{"path":"big.html"}}'
printf '%s' '{"type":"tool_execution_end","toolCallId":"toolu_01","toolName":"read","result":{"content":[{"type":"text","text":"'
head -c 6000000 /dev/zero | tr '\0' 'a'
printf '%s\n' '"}]},"isError":false}'
i=0
while [ "$i" -lt 2000 ]; do
  printf '%s\n' '{"type":"tool_execution_update","toolCallId":"toolu_01","toolName":"read","partialResult":{"content":[{"type":"text","text":"padding padding padding padding padding"}]}}'
  i=$((i + 1))
done
printf '%s\n' '{"type":"message_start","message":{"role":"assistant","content":[]}}'
printf '%s\n' '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"after the big line"}}'
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"after the big line"}],"stopReason":"stop"}}'
printf '%s' '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"after the big line"}]}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(PathEnv, bin)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var got []string
	res, err := (Exec{}).Stream(ctx, StreamRequest{
		Binary:    bin,
		Workspace: dir,
		Prompt:    "hello",
	}, func(ev StreamEvent) {
		// The redactor may hold back a tail that starts like a secret in the
		// host env and send it later, so join adjacent text events.
		if n := len(got); n > 0 && ev.Kind == "text" && strings.HasPrefix(got[n-1], "text:") {
			got[n-1] += ev.Text
			return
		}
		got = append(got, ev.Kind+":"+ev.Text)
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "after the big line" {
		t.Fatalf("text = %q, want the answer after the oversized line", res.Text)
	}
	want := []string{"text:Reading.", "tool:read big.html", "text:after the big line"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %q, want %q", got, want)
	}
	// The unterminated last line is kept too.
	if !strings.HasSuffix(string(res.RawJSONL), `"text":"after the big line"}]}]}`+"\n") {
		t.Fatalf("raw stream lost its last line: %q", tail(res.RawJSONL))
	}
}

func tail(b []byte) []byte {
	if len(b) > 200 {
		return b[len(b)-200:]
	}
	return b
}

// A read error was never checked (sc.Err), so a broken stream looked like a
// clean, empty turn. It must reach the caller, after the lines read before it.
func TestReadStreamSurfacesError(t *testing.T) {
	t.Parallel()
	boom := errors.New("pipe broke")
	r := io.MultiReader(strings.NewReader("{\"type\":\"turn_start\"}\r\nlast"), iotest.ErrReader(boom))
	var lines []string
	err := readStream(r, func(l []byte) { lines = append(lines, string(l)) })
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if want := []string{`{"type":"turn_start"}`, "last"}; !reflect.DeepEqual(lines, want) {
		t.Fatalf("lines = %q, want %q", lines, want)
	}
}

// omp writes <session-stem>/ folders beside the session *.jsonl with subagent
// transcripts and tool output logs; only top-level *.jsonl used to be masked.
func TestRedactSessionFilesRecursesIntoSessionFolders(t *testing.T) {
	t.Parallel()
	const secret = "fake-session-credential-0123456789"
	dir := t.TempDir()
	stem := filepath.Join(dir, "2026-10-07T10-00-00-000Z_01a0b1c2-d3e4-7f00-8a9b-0c1d2e3f4a5b")
	files := map[string]string{
		filepath.Join(dir, "2026-10-07T10-00-00-000Z_01a0b1c2-d3e4-7f00-8a9b-0c1d2e3f4a5b.jsonl"): `{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"key ` + secret + `"}]}}` + "\n",
		filepath.Join(stem, "Review1.jsonl"):                                                      `{"type":"message","message":{"role":"toolResult","content":[{"type":"text","text":"` + secret + `"}]}}` + "\n",
		filepath.Join(stem, "Review1.md"):                                                         "# Review\nfound " + secret + "\n",
		filepath.Join(stem, "AeonHalf1.json"):                                                     "{\n  \"token\": \"" + secret + "\"\n}\n",
		filepath.Join(stem, "3.bash.log"):                                                         "ANTHROPIC_API_KEY=" + secret + "\n",
		filepath.Join(stem, "local", "a.txt"):                                                     secret,
		filepath.Join(stem, "local", "ok.txt"):                                                    "nothing to mask",
	}
	for p, body := range files {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := redactSessionFiles(dir, []string{secret}); err != nil {
		t.Fatal(err)
	}
	for p, body := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), secret) {
			t.Fatalf("%s kept the credential: %q", p, b)
		}
		if strings.Contains(body, secret) && !strings.Contains(string(b), Redacted) {
			t.Fatalf("%s was not masked: %q", p, b)
		}
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode changed: %v %v", p, info.Mode(), err)
		}
	}
	left, _ := filepath.Glob(filepath.Join(stem, ".session-redact-*"))
	if len(left) != 0 {
		t.Fatalf("temp files left behind: %v", left)
	}
}

// A symlink inside a session folder is refused, never followed, so masking can
// not be pointed at (and rewrite) a file outside the session dir.
func TestRedactSessionFilesRefusesNestedSymlink(t *testing.T) {
	t.Parallel()
	const secret = "fake-session-credential-0123456789"
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.log")
	if err := os.WriteFile(outside, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	stem := filepath.Join(dir, "stem")
	if err := os.MkdirAll(stem, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(stem, "1.bash.log")); err != nil {
		t.Fatal(err)
	}
	err := redactSessionFiles(dir, []string{secret})
	if err == nil || !strings.Contains(err.Error(), "refuse symlinked session file") {
		t.Fatalf("err = %v, want a refused symlink", err)
	}
	if b, _ := os.ReadFile(outside); string(b) != secret {
		t.Fatalf("file outside the session dir was rewritten: %q", b)
	}
}
