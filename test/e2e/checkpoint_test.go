//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestCheckpointResumeCLI drives the compiled binary through a failed skill,
// an in-run checkpoint helper call, and an explicit resumed run. The fake omp
// supplies process behavior only; checkpoint validation, persistence, resume
// admission, prompt injection and ledger recording all use production code.
func TestCheckpointResumeCLI(t *testing.T) {
	tmp := t.TempDir()
	root := repoRoot(t)
	bin := buildBinary(t, root, tmp)
	fakebin := writeFakeOMP(t, tmp)
	ws := filepath.Join(tmp, "workspace")
	cli(t, bin, fakebin, tmp, "init", ws, "--no-interactive")

	script := `#!/bin/sh
for a in "$@"; do
  if [ "$a" = "--version" ]; then echo "omp fake checkpoint"; exit 0; fi
  if [ "$a" = "models" ]; then echo '{"models":[{"provider":"anthropic","id":"claude-haiku-4-5","selector":"anthropic/claude-haiku-4-5","name":"Claude Haiku 4.5"}]}' ; exit 0; fi
  if [ "$a" = "usage" ]; then echo '{"providers":[]}'; exit 0; fi
done
if [ -z "$DIEL_RUN_ID" ]; then echo '[]'; exit 0; fi
state="$(dirname "$0")/checkpoint-state"
if [ ! -f "$state" ]; then
  mkdir -p "$DIEL_WORKSPACE/output/heartbeat"
  printf '{"collected":true}\n' > "$DIEL_WORKSPACE/output/heartbeat/progress.json"
  diel tool checkpoint --stage collect.complete --artifact output/heartbeat/progress.json >"$(dirname "$0")/checkpoint-log" 2>&1 || exit 42
  : > "$state"
  exit 1
fi
printf '%s\n' "$*" > "$(dirname "$0")/resume-args"
printf '%s\n' '{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"resumed cleanly"}],"usage":{"input_tokens":2,"output_tokens":2}}}'
`
	if err := os.WriteFile(filepath.Join(fakebin, "omp"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	firstOut, firstCode := cliRaw(t, bin, fakebin, ws, "run", "heartbeat", "--no-git", "--no-score", "--no-notify")
	if firstCode == 0 {
		t.Fatalf("checkpointing run unexpectedly succeeded:\n%s", firstOut)
	}
	events, err := filepath.Glob(filepath.Join(ws, "memory", "events", "*.json"))
	if err != nil || len(events) != 1 {
		t.Fatalf("events after failed run = %v err=%v", events, err)
	}
	priorID := strings.TrimSuffix(filepath.Base(events[0]), ".json")
	cp, err := os.ReadFile(filepath.Join(ws, ".diel", priorID, "checkpoint.json"))
	if err != nil || !strings.Contains(string(cp), `"stage": "collect.complete"`) || !strings.Contains(string(cp), `"sha256":`) {
		log, _ := os.ReadFile(filepath.Join(fakebin, "checkpoint-log"))
		t.Fatalf("checkpoint = %s err=%v helper=%s run=%s", cp, err, log, firstOut)
	}

	if out, code := cliRaw(t, bin, fakebin, ws, "resume", priorID, "--no-git", "--no-score", "--no-notify"); code != 0 {
		t.Fatalf("resume exit=%d:\n%s", code, out)
	}
	events, err = filepath.Glob(filepath.Join(ws, "memory", "events", "*.json"))
	if err != nil || len(events) != 2 {
		t.Fatalf("events after resume = %v err=%v", events, err)
	}
	sort.Strings(events)
	var resumed []byte
	for _, path := range events {
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if strings.Contains(string(raw), `"trigger_kind": "resume"`) {
			resumed = raw
		}
	}
	if !strings.Contains(string(resumed), `"trigger_ref": "`+priorID+`"`) || !strings.Contains(string(resumed), `"skill_success": true`) {
		t.Fatalf("resumed event does not carry the causal edge and success:\n%s", resumed)
	}
	args, err := os.ReadFile(filepath.Join(fakebin, "resume-args"))
	if err != nil || !strings.Contains(string(args), "collect.complete") || !strings.Contains(string(args), "output/heartbeat/progress.json") {
		t.Fatalf("resume prompt args = %s err=%v", args, err)
	}
}
