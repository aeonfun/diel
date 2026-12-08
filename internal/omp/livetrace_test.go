package omp

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// omp.jsonl was written only once omp exited, so a long run (one scan wrote
// 45MB at the end) could not be watched. The trace now grows as events arrive,
// still masked: a credential split across one message's deltas never reaches
// the file in pieces, and the file left at exit is the whole-stream redaction.
func TestExecWritesTraceWhileOMPRuns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	isolateOMPResolution(t)
	t.Setenv("LEAKKEY", testSecret)
	dir := t.TempDir()
	gate := filepath.Join(dir, "go")
	bin := filepath.Join(dir, "omp")
	script := `#!/bin/sh
[ "$1" = "--version" ] && { echo fake-omp; exit 0; }
echo '{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"printenv LEAKKEY"}}'
echo '{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":{"content":[{"type":"text","text":"'"$LEAKKEY"'"}]}}'
echo '{"type":"message_start","message":{"role":"assistant","content":[]}}'
n=${#LEAKKEY}
echo '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"key '"$(printf %s "$LEAKKEY" | cut -c1-5)"'"}}'
echo '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"'"$(printf %s "$LEAKKEY" | cut -c6-$((n-5)))"'"}}'
echo '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"'"$(printf %s "$LEAKKEY" | cut -c$((n-4))-)"'"}}'
echo '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"key '"$LEAKKEY"'"}]}}'
i=0
while [ ! -f "` + gate + `" ] && [ $i -lt 200 ]; do sleep 0.05; i=$((i+1)); done
echo '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"key '"$LEAKKEY"'"}]}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(dir, "run", "omp.jsonl")
	type out struct {
		res Result
		err error
	}
	done := make(chan out, 1)
	go func() {
		res, err := Exec{}.Run(context.Background(), Request{
			Binary:     bin,
			Workspace:  dir,
			Prompt:     "go",
			StdoutFile: trace,
			EnvSpec:    EnvSpec{Providers: []string{}, Extra: []string{"LEAKKEY"}},
		})
		done <- out{res, err}
	}()

	var mid []byte
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := os.ReadFile(trace); bytes.Contains(b, []byte(`"message_end"`)) {
			mid = b
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = os.WriteFile(gate, nil, 0o644)
	r := <-done
	if mid == nil {
		t.Fatal("omp.jsonl held no events while omp was still running")
	}
	if bytes.Contains(mid, []byte("agent_end")) {
		t.Fatal("the mid-run read saw events written after the gate")
	}
	// The middle delta is neither end of the credential, so only redacting the
	// message's deltas together masks it.
	if bytes.Contains(mid, []byte(testSecret)) || bytes.Contains(mid, []byte(testSecret[5:len(testSecret)-5])) {
		t.Errorf("the live trace holds the credential:\n%s", mid)
	}
	decodeLines(t, mid)
	if r.err != nil {
		t.Fatal(r.err)
	}
	final, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(final, r.res.RawJSONL) {
		t.Error("the persisted trace and RawJSONL differ")
	}
	if !bytes.HasPrefix(final, mid) {
		t.Errorf("the final trace does not extend the live one:\nlive:\n%s\nfinal:\n%s", mid, final)
	}
}

// The live writer, fed the stream in arbitrary chunks, leaves exactly what one
// RedactJSONL pass over the whole stream produces, including a credential split
// across deltas, a stray delta outside any message and a last line with no
// newline.
func TestLiveTraceMatchesWholeStreamRedaction(t *testing.T) {
	t.Setenv("LEAKKEY", testSecret)
	spec := EnvSpec{Providers: []string{}, Extra: []string{"LEAKKEY"}}
	a, b := mustJSON(testSecret[:7]), mustJSON(testSecret[7:])
	a, b = a[1:len(a)-1], b[1:len(b)-1]
	stream := strings.Join([]string{
		`{"type":"session","id":"s1"}`,
		`{"type":"turn_start"}`,
		`{"type":"message_start","message":{"role":"assistant","content":[]}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"x ` + a + `"}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":1,"delta":"plain"}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"` + b + ` y"}}`,
		`{"type":"message_end","message":{"role":"assistant","content":[]}}`,
		`{"type":"tool_execution_update","toolCallId":"c1","partialResult":{"content":[{"type":"text","text":"` + mustJSON(testSecret)[1:len(mustJSON(testSecret))-1] + `"}]}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"` + a + `"}}`,
		`{"type":"tool_execution_end","toolCallId":"c1"}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"` + b + `"}}`,
		`not json ` + testSecret,
		`{"type":"message_start","message":{"role":"toolResult","content":[]}}`,
		`{"type":"message_end","message":{"role":"toolResult","content":[]}}`,
		`{"type":"agent_end","messages":[]}`,
	}, "\n")
	want := RedactJSONL(RedactionValues(os.Environ(), spec), []byte(stream))
	for _, size := range []int{1, 7, 64, len(stream)} {
		path := filepath.Join(t.TempDir(), "omp.jsonl")
		w := openLiveTrace(path, spec)
		for i := 0; i < len(stream); i += size {
			_, _ = w.Write([]byte(stream[i:min(i+size, len(stream))]))
		}
		w.Close()
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("chunk %d: live trace differs from the whole-stream redaction:\ngot:\n%s\nwant:\n%s", size, got, want)
		}
		if bytes.Contains(got, []byte(testSecret)) {
			t.Errorf("chunk %d: credential survived", size)
		}
	}
}
