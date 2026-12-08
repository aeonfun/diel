package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/omp"
)

// refusingOMP writes the skill's state files, then fails the way omp does on
// a provider refusal (or with err, when set).
type refusingOMP struct {
	files []string
	err   error
}

func (refusingOMP) Fake() {}

func (o refusingOMP) Run(context.Context, omp.Request) (omp.Result, error) {
	for _, f := range o.files {
		_ = os.MkdirAll(filepath.Dir(f), 0o755)
		_ = os.WriteFile(f, []byte("[]\n"), 0o644)
	}
	err := o.err
	if err == nil {
		err = errors.New("omp exit 1: Refusal (cyber): This request triggered restrictions on violative cyber content and was blocked under Anthropic's Usage Policy")
	}
	return omp.Result{RawJSONL: []byte(`{"type":"turn_start"}` + "\n")}, err
}

// vuln-verify's case: the provider refuses the work before the required
// disprover task ran, so the run fails closed and publishes none of its
// state. Its refusal_keep file (which lead it was on) is the exception: it is
// committed with the record, so the next run can park a lead that is refused
// every time. Every other write is still reverted.
func TestRefusedRunCommitsItsRefusalKeepState(t *testing.T) {
	t.Parallel()
	keep := "memory/skills/heartbeat/attempts.json"
	for _, tc := range []struct {
		name      string
		err       error
		committed bool
	}{
		{"refused", nil, true},
		{"other failure", errors.New("omp exit 1: something broke"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cfg := requireTool(t, root, `tools = ["read", "write", "task"]`, requireHunters+"\nrefusal_keep = [\""+keep+"\"]")
			cfg.Cascade.On = append(cfg.Cascade.On, "refusal")
			attempts := filepath.Join(root, filepath.FromSlash(keep))
			verdicts := filepath.Join(root, "memory", "skills", "heartbeat", "verdicts.json")
			git := &recordingGit{}
			rec, err := runWith(t, cfg, refusingOMP{files: []string{attempts, verdicts}, err: tc.err}, Options{NoScore: true, NoNotify: true}, git)
			if err == nil {
				t.Fatal("the run must fail")
			}
			var staged []string
			for _, c := range git.commits {
				staged = append(staged, c...)
			}
			if got := slices.Contains(staged, filepath.FromSlash(keep)); got != tc.committed {
				t.Fatalf("refusal_keep committed = %v, want %v (staged %v, error %q)", got, tc.committed, staged, rec.Error)
			}
			for _, p := range staged {
				if strings.Contains(p, "verdicts.json") || p == filepath.Join("memory", "skills", "heartbeat") {
					t.Fatalf("a fail-closed run staged its other state: %v", staged)
				}
			}
			if _, err := os.Stat(verdicts); !os.IsNotExist(err) {
				t.Fatalf("the refused run's other state survived on disk: %v", err)
			}
			if _, err := os.Stat(attempts); (err == nil) != tc.committed {
				t.Fatalf("refusal_keep file on disk: %v, want kept only on a refusal", err)
			}
		})
	}
}
