package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// LD-6: with ENGINE_PIN = self the engine job builds this repo's own
// cmd/aeon, which a skill run can push, and the update job runs that
// binary with the update token. The update job refuses a self or empty pin
// before anything else, as the dispatch job does.
func TestUpdateJobRefusesSelfBuiltEngine(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	wf := string(templateWorkflow(t))
	job := wf[strings.Index(wf, "\n  update:\n"):strings.Index(wf, "\n  run:\n")]
	first := strings.Index(job, "      - ")
	if first < 0 || !strings.HasPrefix(job[first:], "      - name: Refuse a self-built engine\n") {
		t.Fatal("the update job's first step is not the self-pin refusal")
	}
	script := filepath.Join(t.TempDir(), "refuse.sh")
	if err := os.WriteFile(script, []byte(runStepScript(t, job, "Refuse a self-built engine")), 0o755); err != nil {
		t.Fatal(err)
	}
	for pin, ok := range map[string]bool{"self": false, "": false, "aeonfun/aeon-next@v1.2.3": true} {
		cmd := exec.Command("bash", script)
		cmd.Env = append(os.Environ(), "ENGINE_PIN="+pin)
		out, err := cmd.CombinedOutput()
		if (err == nil) != ok {
			t.Errorf("ENGINE_PIN=%q: err %v, want ok=%v\n%s", pin, err, ok, out)
		}
	}
}
