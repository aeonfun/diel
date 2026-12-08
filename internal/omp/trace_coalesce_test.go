package omp

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func updateLine(id string, n int) string {
	return fmt.Sprintf(`{"type":"tool_execution_update","toolCallId":%q,"toolName":"task","args":{"context":"the delegated prompt"},"partialResult":{"details":{"progress":[{"n":%d}]}}}`, id, n) + "\n"
}

func countType(b []byte, typ string) int {
	return bytes.Count(b, []byte(`{"type":"`+typ+`"`))
}

// omp emits a full progress snapshot on every change, thousands per parallel
// task call. The stored copy keeps the first, a steady sample, and the last one
// before the call ends; every other line passes through untouched.
func TestUpdateCoalescerKeepsFirstSampleAndLastUpdate(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	c := newUpdateCoalescer(&out)
	write := func(s string) {
		if _, err := c.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"type":"tool_execution_start","toolCallId":"A","toolName":"task"}` + "\n")
	for n := 0; n < 1000; n++ {
		write(updateLine("A", n))
		if n < 5 {
			write(updateLine("B", n)) // a call that never ends: first and last are kept
		}
	}
	write(`{"type":"tool_execution_end","toolCallId":"A","toolName":"task"}` + "\n")
	write(`{"type":"agent_end"}` + "\n")
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if n := strings.Count(got, `"toolCallId":"A","toolName":"task","args"`); n > 1000/updateKeepEvery+3 {
		t.Fatalf("kept %d of 1000 updates for the flooded call, want about %d", n, 1000/updateKeepEvery)
	}
	if !strings.Contains(got, `"progress":[{"n":0}]`) || !strings.Contains(got, `"progress":[{"n":999}]`) {
		t.Fatal("the first and the last update of a call must both be kept")
	}
	if n := strings.Count(got, `"toolCallId":"B"`); n != 2 || !strings.Contains(got, `"toolCallId":"B","toolName":"task","args":{"context":"the delegated prompt"},"partialResult":{"details":{"progress":[{"n":4}]}}`) {
		t.Fatalf("a call that never ends keeps its first and last update, got %d lines", n)
	}
	// The last update must precede the end of its call, and a call that never
	// ends has its last update written before the end of the run.
	if strings.Index(got, `"progress":[{"n":999}]`) > strings.Index(got, `{"type":"tool_execution_end","toolCallId":"A"`) {
		t.Fatal("the last update was written after its tool_execution_end")
	}
	if strings.Index(got, `"progress":[{"n":4}]`) > strings.Index(got, `{"type":"agent_end"}`) {
		t.Fatal("the held update of a call that never ended was written after agent_end")
	}
	for _, typ := range []string{"tool_execution_start", "tool_execution_end", "agent_end"} {
		if countType(out.Bytes(), typ) != 1 {
			t.Fatalf("%s was dropped or duplicated", typ)
		}
	}
}

// A call that never ends (omp killed) must not lose its last update.
func TestUpdateCoalescerFlushesAHeldUpdateOnClose(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	c := newUpdateCoalescer(&out)
	for n := 0; n < 7; n++ {
		_, _ = c.Write([]byte(updateLine("A", n)))
	}
	_ = c.Close()
	if !strings.Contains(out.String(), `"progress":[{"n":6}]`) {
		t.Fatal("the last update of an unfinished call was lost")
	}
}

// The sampling of a call starts over when it ends, so a reused id does not
// carry the count of the call before it.
func TestUpdateCoalescerResetsACallOnItsEnd(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	c := newUpdateCoalescer(&out)
	for n := 0; n < 3; n++ {
		_, _ = c.Write([]byte(updateLine("A", n)))
	}
	_, _ = c.Write([]byte(`{"type":"tool_execution_end","toolCallId":"A"}` + "\n"))
	if len(c.seen) != 0 || len(c.held) != 0 {
		t.Fatalf("an ended call is still tracked: seen %v, held %d", c.seen, len(c.held))
	}
	_, _ = c.Write([]byte(updateLine("A", 100)))
	if !strings.Contains(out.String(), `"progress":[{"n":100}]`) {
		t.Fatal("the first update after the call ended was not written at once")
	}
}

// Only the event's own toolCallId names its call; one quoted inside args (a
// delegated prompt that shows an event) does not.
func TestToolCallIDReadsTheTopLevelKey(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]string{
		`{"type":"tool_execution_update","toolCallId":"A","args":{"toolCallId":"B"}}`:                   "A",
		`{"type":"tool_execution_update","args":{"context":"{\"toolCallId\":\"B\"}"},"toolCallId":"A"}`: "A",
		`{"type":"tool_execution_update","args":{"toolCallId":"B"}}`:                                    "",
		`{"type":"tool_execution_update","toolCallId":"A",`:                                             "A",
		`not json`: "",
	} {
		if got := toolCallID([]byte(line)); got != want {
			t.Errorf("toolCallID(%s) = %q, want %q", line, got, want)
		}
	}
}

// Chunks arrive at arbitrary boundaries.
func TestUpdateCoalescerHandlesSplitWrites(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	c := newUpdateCoalescer(&out)
	all := updateLine("A", 0) + `{"type":"tool_execution_end","toolCallId":"A"}` + "\n"
	for i := 0; i < len(all); i += 7 {
		j := min(i+7, len(all))
		_, _ = c.Write([]byte(all[i:j]))
	}
	_ = c.Close()
	if out.String() != all {
		t.Fatalf("split writes changed the stream:\n%q\nwant\n%q", out.String(), all)
	}
}

// Exec keeps one stored copy of the stream: the file, the parsed result and the
// scorer's trace all come from it. A flood must not be written to any of them.
func TestExecDoesNotStoreEveryProgressSnapshot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	isolateOMPResolution(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "omp")
	script := `#!/bin/sh
[ "$1" = "--version" ] && { echo fake-omp; exit 0; }
echo '{"type":"tool_execution_start","toolCallId":"c1","toolName":"task","args":{}}'
i=0
while [ $i -lt 600 ]; do
  echo '{"type":"tool_execution_update","toolCallId":"c1","toolName":"task","args":{"context":"a long delegated prompt"},"partialResult":{"details":{"progress":[{"n":'$i'}]}}}'
  i=$((i+1))
done
echo '{"type":"tool_execution_end","toolCallId":"c1","toolName":"task","result":{"content":[{"type":"text","text":"done"}]}}'
echo '{"type":"tool_execution_start","toolCallId":"c2","toolName":"task","args":{}}'
echo '{"type":"tool_execution_update","toolCallId":"c2","toolName":"task","args":{},"partialResult":{"details":{"progress":[{"cost":0.125}]}}}'
echo '{"type":"tool_execution_update","toolCallId":"c2","toolName":"task","args":{},"partialResult":{"details":{"progress":[{"cost":0.5}]}}}'
echo '{"type":"tool_execution_update","toolCallId":"c2","toolName":"task","args":{},"partialResult":{"content":[{"type":"text","text":"Running 1 agent..."}]}}'
echo '{"type":"tool_execution_end","toolCallId":"c2","toolName":"task","result":{"content":[{"type":"text","text":"done"}]}}'
echo '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"finished"}]}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(dir, "run", "omp.jsonl")
	res, err := Exec{}.Run(context.Background(), Request{Binary: bin, Workspace: dir, Prompt: "go", StdoutFile: trace, EnvSpec: EnvSpec{Providers: []string{}}})
	if err != nil {
		t.Fatal(err)
	}
	file, _ := os.ReadFile(trace)
	for name, b := range map[string][]byte{"omp.jsonl": file, "RawJSONL": res.RawJSONL} {
		if n := countType(b, "tool_execution_update"); n > 600/updateKeepEvery+3 {
			t.Errorf("%s holds %d of 600 progress snapshots, want about %d", name, n, 600/updateKeepEvery)
		}
		if !bytes.Contains(b, []byte(`"progress":[{"n":599}]`)) {
			t.Errorf("%s lost the last progress snapshot", name)
		}
	}
	if !bytes.Equal(file, res.RawJSONL) {
		t.Error("the file and RawJSONL must hold the same stream")
	}
	// The live meter is fed the whole stream. c2's last cost (0.5) is only on
	// an update the stored copy drops, so a meter fed the thinned stream would
	// read 0.125.
	if bytes.Contains(res.RawJSONL, []byte(`"cost":0.5`)) {
		t.Fatal("setup: the stored copy kept the update the meter check relies on")
	}
	if res.Metered.CostUSD != 0.5 || res.Metered.ToolCalls != 2 {
		t.Errorf("Metered = %+v, want cost 0.5 over 2 tool calls: the meter missed a progress update", res.Metered)
	}
}
