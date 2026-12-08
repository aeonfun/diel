package omp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const testSecret = "sk-or-v1-0123456789abcdefghij0123456789"

// decodeLines fails the test unless every non-empty line is one JSON value, and
// returns the decoded events.
func decodeLines(t *testing.T, raw []byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Fatalf("redacted line is not valid JSON: %v\n%s", err, line)
		}
		out = append(out, ev)
	}
	return out
}

// The #344 repro: a bash tool prints the environment and the credential lands
// in the tool update, the tool end, the tool-result message start/end, turn_end
// and agent_end. None of it may survive, every line must stay valid JSON, and
// a line that never held the credential is kept byte for byte.
func TestRedactJSONLMasksPrintedEnvEverywhere(t *testing.T) {
	t.Parallel()
	out := "OPENROUTER_API_KEY=" + testSecret + "\\nDEEPSEEK_API_KEY=\\n"
	untouched := `{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"printenv OPENROUTER_API_KEY"},"intent":"check keys"}`
	raw := strings.Join([]string{
		`{"type":"turn_start"}`,
		untouched,
		`{"type":"tool_execution_update","toolCallId":"c1","toolName":"bash","args":{},"partialResult":{"content":[{"type":"text","text":"` + out + `"}]}}`,
		`{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":{"content":[{"type":"text","text":"` + out + `"}]},"isError":false}`,
		`{"type":"message_start","message":{"role":"toolResult","toolCallId":"c1","content":[{"type":"text","text":"` + out + `"}]}}`,
		`{"type":"message_end","message":{"role":"toolResult","toolCallId":"c1","content":[{"type":"text","text":"` + out + `"}]}}`,
		`{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input":100,"output":10,"cost":{"total":0.0123456789012345}}},"toolResults":[{"role":"toolResult","content":[{"type":"text","text":"` + out + `"}]}]}`,
		`{"type":"agent_end","messages":[{"role":"toolResult","content":[{"type":"text","text":"` + out + `"}]},{"role":"assistant","content":[{"type":"text","text":"done"}]}]}`,
		"",
	}, "\n")

	got := RedactJSONL([]string{testSecret}, []byte(raw))
	if bytes.Contains(got, []byte(testSecret)) || bytes.Contains(got, []byte("0123456789abcdefghij")) {
		t.Fatalf("credential survived redaction:\n%s", got)
	}
	if n := bytes.Count(got, []byte(Redacted)); n != 6 {
		t.Errorf("masked %d copies, want 6:\n%s", n, got)
	}
	decodeLines(t, got)
	if !bytes.Contains(got, []byte(untouched+"\n")) {
		t.Errorf("a line without the credential was rewritten:\n%s", got)
	}
	if !bytes.Contains(got, []byte("DEEPSEEK_API_KEY=")) {
		t.Errorf("non-secret text lost:\n%s", got)
	}
	// Numbers keep their exact spelling when a line is re-encoded.
	if !bytes.Contains(got, []byte("0.0123456789012345")) {
		t.Errorf("cost number changed on re-encode:\n%s", got)
	}
	// The stream still parses to the same result.
	res, err := Parse(got)
	if err != nil || res.Text != "done" {
		t.Fatalf("parse after redaction: text=%q err=%v", res.Text, err)
	}
	if !bytes.HasSuffix(got, []byte("\n")) {
		t.Error("trailing newline dropped")
	}
}

// A model that types the credential streams it as message_update deltas of a
// few characters each, so no single line holds the whole value. Every delta
// that overlaps it is masked; the text around it survives.
func TestRedactJSONLMasksCredentialSplitAcrossDeltas(t *testing.T) {
	t.Parallel()
	pieces := []string{"The key is sk-or-v1-", "0123456789", "abcdefghij", "0123456789", " and more"}
	var lines []string
	lines = append(lines, `{"type":"message_start","message":{"role":"assistant","content":[]}}`)
	for _, p := range pieces {
		lines = append(lines, `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"`+p+`"}}`)
	}
	// Tool-call arguments stream as partial JSON text, where the value sits
	// inside an escaped JSON string.
	for _, p := range []string{`{\"command\":\"curl -H 'Authorization: Bearer sk-or-v1-01234`, `56789abcdefghij0123456789' x\"}`} {
		lines = append(lines, `{"type":"message_update","assistantMessageEvent":{"type":"toolcall_delta","contentIndex":1,"delta":"`+p+`"}}`)
	}
	lines = append(lines, `{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"The key is `+testSecret+` and more"}]}}`)
	got := RedactJSONL([]string{testSecret}, []byte(strings.Join(lines, "\n")+"\n"))

	var text, args strings.Builder
	for _, ev := range decodeLines(t, got) {
		ame, _ := ev["assistantMessageEvent"].(map[string]any)
		d, _ := ame["delta"].(string)
		switch ame["type"] {
		case "text_delta":
			text.WriteString(d)
		case "toolcall_delta":
			args.WriteString(d)
		}
	}
	for _, frag := range []string{"0123456789", "abcdefghij", "sk-or-v1-0", "56789"} {
		if strings.Contains(text.String(), frag) || strings.Contains(args.String(), frag) {
			t.Fatalf("credential fragment %q survived in deltas:\ntext=%q\nargs=%q", frag, text.String(), args.String())
		}
	}
	if !strings.HasPrefix(text.String(), "The key is "+Redacted) || !strings.HasSuffix(text.String(), " and more") {
		t.Errorf("text around the credential lost: %q", text.String())
	}
	if !strings.Contains(args.String(), "Authorization: Bearer "+Redacted) || !strings.HasSuffix(args.String(), `' x"}`) {
		t.Errorf("tool args around the credential lost: %q", args.String())
	}
	if bytes.Contains(got, []byte(testSecret)) {
		t.Fatalf("whole credential survived:\n%s", got)
	}
}

// A stream cut off mid-value (omp killed at a limit) leaves only the start of
// the credential in the deltas; that start is masked too.
func TestRedactJSONLMasksCredentialCutOffInDeltas(t *testing.T) {
	t.Parallel()
	raw := `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"key sk-or-v1"}}` + "\n" +
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"-0123"}}` + "\n"
	got := RedactJSONL([]string{testSecret}, []byte(raw))
	if bytes.Contains(got, []byte("0123")) || bytes.Contains(got, []byte("sk-or-v1")) {
		t.Fatalf("cut-off credential survived:\n%s", got)
	}
	if !bytes.Contains(got, []byte(`"key [REDACTED]"`)) {
		t.Errorf("text before the credential lost:\n%s", got)
	}
}

// A streamed partial result can end partway into the credential (or a tail-
// truncated one start partway into it). Either cut is masked once it carries at
// least minPartial bytes of the value; a shorter piece is left alone.
func TestRedactJSONLMasksCredentialCutAtStringEdge(t *testing.T) {
	t.Parallel()
	head := testSecret[:20]
	tail := testSecret[len(testSecret)-12:]
	short := testSecret[:minPartial-1]
	raw := `{"type":"tool_execution_update","toolCallId":"c1","partialResult":{"content":[{"type":"text","text":"KEY=` + head + `"}]}}` + "\n" +
		`{"type":"tool_execution_update","toolCallId":"c1","partialResult":{"content":[{"type":"text","text":"` + tail + ` rest"}]}}` + "\n" +
		`{"type":"tool_execution_update","toolCallId":"c1","partialResult":{"content":[{"type":"text","text":"prefix is ` + short + `"}]}}` + "\n"
	got := RedactJSONL([]string{testSecret}, []byte(raw))
	if bytes.Contains(got, []byte(head)) || bytes.Contains(got, []byte(tail)) {
		t.Fatalf("edge-cut credential survived:\n%s", got)
	}
	if !bytes.Contains(got, []byte(`"KEY=[REDACTED]"`)) || !bytes.Contains(got, []byte(`"[REDACTED] rest"`)) {
		t.Errorf("edge masks misplaced:\n%s", got)
	}
	if !bytes.Contains(got, []byte("prefix is "+short)) {
		t.Errorf("a piece shorter than minPartial should be kept:\n%s", got)
	}
	decodeLines(t, got)
}

// A line omp did not write as JSON still has the whole value masked.
func TestRedactJSONLMasksNonJSONLine(t *testing.T) {
	t.Parallel()
	got := RedactJSONL([]string{testSecret}, []byte("warning: key "+testSecret+" rejected\n"))
	if string(got) != "warning: key "+Redacted+" rejected\n" {
		t.Fatalf("got %q", got)
	}
}

func TestRedactJSONLPassthrough(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"hi"}}` + "\n")
	if got := RedactJSONL(nil, raw); !bytes.Equal(got, raw) {
		t.Fatal("no secrets => passthrough")
	}
	if got := RedactJSONL([]string{testSecret}, raw); !bytes.Equal(got, raw) {
		t.Fatalf("no credential => unchanged, got %s", got)
	}
}

// RedactString masks the value in the spellings a tool or model passes it on.
func TestRedactStringMasksEncodedForms(t *testing.T) {
	t.Parallel()
	odd := `pa"ss\word/with+sp ace&=`
	basic := base64.StdEncoding.EncodeToString([]byte("user:" + testSecret))
	for name, in := range map[string]string{
		"raw":          "k=" + testSecret,
		"json escaped": `{"k":"pa\"ss\\word/with+sp ace&="}`,
		"json go":      `{"k":` + mustJSON(odd) + `}`,
		"query escape": "https://x.test/?k=" + url.QueryEscape(odd),
		"path escape":  "https://x.test/" + url.PathEscape(odd),
		"basic auth":   "Authorization: Basic " + basic,
		"base64":       base64.StdEncoding.EncodeToString([]byte(testSecret)),
		"base64 url":   base64.URLEncoding.EncodeToString([]byte("xy" + testSecret)),
	} {
		got := RedactString([]string{testSecret, odd}, in)
		if !strings.Contains(got, Redacted) {
			t.Errorf("%s: not masked: %q", name, got)
		}
		for _, leak := range []string{testSecret, "0123456789abcdefghij", odd} {
			if strings.Contains(got, leak) {
				t.Errorf("%s: %q survived in %q", name, leak, got)
			}
		}
	}
	if got := RedactString([]string{testSecret}, "nothing here"); got != "nothing here" {
		t.Errorf("unrelated text changed: %q", got)
	}
}

func mustJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// Through the real Exec seam: an injected credential a tool prints is masked in
// omp.jsonl, in RawJSONL and in the result text, and in stderr carried by the
// error, before any of it is written.
func TestExecRedactsInjectedSecretBeforeWritingTrace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	isolateOMPResolution(t)
	t.Setenv("LEAKKEY", testSecret)
	dir := t.TempDir()
	bin := filepath.Join(dir, "omp")
	script := `#!/bin/sh
[ "$1" = "--version" ] && { echo fake-omp; exit 0; }
echo '{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"printenv LEAKKEY"}}'
echo '{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":{"content":[{"type":"text","text":"'"$LEAKKEY"'"}]}}'
echo '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"'"$(printf %s "$LEAKKEY" | cut -c1-15)"'"}}'
echo '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"'"$(printf %s "$LEAKKEY" | cut -c16-)"'"}}'
echo '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"key '"$LEAKKEY"'"}]}]}'
echo "fatal: bad key $LEAKKEY" >&2
exit 1
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(dir, "run", "omp.jsonl")
	res, err := Exec{}.Run(context.Background(), Request{
		Binary:     bin,
		Workspace:  dir,
		Prompt:     "go",
		StdoutFile: trace,
		EnvSpec:    EnvSpec{Providers: []string{}, Extra: []string{"LEAKKEY"}},
	})
	if err == nil {
		t.Fatal("want the non-zero exit reported")
	}
	if strings.Contains(err.Error(), testSecret) || !strings.Contains(err.Error(), Redacted) {
		t.Errorf("error leaks or lost the stderr text: %v", err)
	}
	onDisk, rerr := os.ReadFile(trace)
	if rerr != nil {
		t.Fatal(rerr)
	}
	for name, b := range map[string][]byte{"omp.jsonl": onDisk, "RawJSONL": res.RawJSONL, "Text": []byte(res.Text)} {
		if bytes.Contains(b, []byte(testSecret)) || bytes.Contains(b, []byte(testSecret[:15])) || bytes.Contains(b, []byte(testSecret[15:])) {
			t.Errorf("%s holds the credential:\n%s", name, b)
		}
	}
	if !bytes.Equal(onDisk, res.RawJSONL) {
		t.Error("the persisted trace and RawJSONL differ")
	}
	if res.Text != "key "+Redacted {
		t.Errorf("text = %q", res.Text)
	}
	decodeLines(t, onDisk)
}
