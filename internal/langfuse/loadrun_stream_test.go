package langfuse

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

// LoadRun parses the stored stream as it reads it and keeps no copy of the
// whole file, and the trace it builds is the one the in-memory stream gives.
func TestLoadRunStreamsTheStoredStream(t *testing.T) {
	ws := t.TempDir()
	rec := outcomeRecord("vuln-scanner")
	raw := fixture(t)
	writeWS(t, ws, ".aeon/"+rec.ID+"/omp.jsonl", string(raw))

	r := LoadRun(&config.File{WorkspaceDir: ws}, rec)
	if len(r.Attempts) != 1 {
		t.Fatalf("attempts = %d", len(r.Attempts))
	}
	if r.Attempts[0].Raw != nil {
		t.Fatalf("LoadRun held the whole %d byte stream in memory", len(r.Attempts[0].Raw))
	}
	inMem := r
	inMem.Attempts = []Attempt{r.Attempts[0]}
	inMem.Attempts[0].parsed = nil
	inMem.Attempts[0].Raw = raw
	c := testClient()
	got, want := c.BuildRun(r), c.BuildRun(inMem)
	if len(got) != len(want) || len(got) < 3 {
		t.Fatalf("spans = %d, want %d", len(got), len(want))
	}
	for i := range got {
		if got[i].Name != want[i].Name || !reflect.DeepEqual(attrs(got[i]), attrs(want[i])) {
			t.Fatalf("span %d differs: %s vs %s", i, got[i].Name, want[i].Name)
		}
	}
}

// A line too long to hold is skipped like a line that does not parse; the
// events around it, and a last line with no newline, still count.
func TestParseStreamFromSkipsOversizedLine(t *testing.T) {
	msg := func(id string) string {
		return fmt.Sprintf(`{"type":"tool_execution_start","toolCallId":%q,"toolName":"bash","args":{"cmd":"ls"}}`, id)
	}
	huge := `{"type":"tool_execution_start","toolCallId":"big","toolName":"bash","args":{"cmd":"` + strings.Repeat("x", maxStreamLine) + `"}}`
	stream := msg("a") + "\n" + huge + "\n" + msg("b")
	_, calls := parseStreamFrom(strings.NewReader(stream))
	var ids []string
	for _, c := range calls {
		ids = append(ids, c.ID)
	}
	if strings.Join(ids, ",") != "a,b" {
		t.Fatalf("calls = %v, want a,b", ids)
	}
}
