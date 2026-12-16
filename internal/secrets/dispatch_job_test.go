package secrets

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/diel/internal/omp"
	"github.com/aeonfun/diel/internal/scaffold"
	"github.com/aeonfun/diel/internal/skill"
)

// jobText splits the workflow into its run and dispatch jobs.
func jobText(t *testing.T, wf string) (run, dispatch string) {
	t.Helper()
	r, d := strings.Index(wf, "\n  run:\n"), strings.Index(wf, "\n  dispatch:\n")
	if r < 0 || d < r {
		t.Fatal("the workflow needs a run job followed by a dispatch job")
	}
	return wf[r:d], wf[d:]
}

// stepBody is the text of the step named name in job, up to the next step.
func stepBody(t *testing.T, job, name string) string {
	t.Helper()
	i := strings.Index(job, "- name: "+name+"\n")
	if i < 0 {
		t.Fatalf("no %q step", name)
	}
	b := job[i:]
	if j := strings.Index(b[1:], "\n      - "); j >= 0 {
		b = b[:j+1]
	}
	return b
}

var outboundSecretRef = regexp.MustCompile(`secrets\.([A-Za-z_][A-Za-z0-9_]*)`)

// Under outbound "off" and "approve" no step of the run job maps an outbound
// key or the signing key, as an env name or as the secret it reads; only
// "on" lets the skill-secrets block and the GH_GLOBAL fallbacks carry them.
// The dispatch job, which alone holds them, runs only when the run job read
// "approve" from diel.toml, and it reuses nothing the run job built.
func TestWorkflowKeepsOutboundKeysOutOfTheRunJob(t *testing.T) {
	list := []*skill.Skill{
		sk("scanner", "actions", []string{"repository_read"}, "GH_TOKEN?", "SMTP_PASS?", "POSTHOG_KEY?"),
		sk("mailer", "actions", nil, "RESEND_API_KEY?", "GH_GLOBAL?"),
	}
	for _, mode := range []string{"off", "approve", "on"} {
		cfg := testCfg(t, `
[security]
outbound = "`+mode+`"
[scheduler]
owner = "actions"
[actions]
source_repo = "acme/diel"
source_ref = "v1.2.3"
[grants.repo]
capabilities = ["repository_read"]
`)
		items := RequiredFor(cfg, list, "acme/inst", time.Now().UTC())
		out, _, _, err := Sync(templateWorkflow(t), cfg, items)
		if err != nil {
			t.Fatal(err)
		}
		w := ParseWorkflow(out)
		run, dispatch := jobText(t, string(out))
		var leaked []string
		for step, env := range w.Steps {
			if w.Job[step] != RunJob {
				continue
			}
			for k, refs := range env {
				for _, n := range append([]string{k}, refs...) {
					if omp.OutboundKey(n, true) || n == OutboundKeyName {
						leaked = append(leaked, step+": "+n)
					}
				}
			}
		}
		// The line scanner aside, every secret the run job's text reads that
		// is an outbound key must sit behind the "on" gate.
		for _, line := range strings.Split(run, "\n") {
			for _, m := range outboundSecretRef.FindAllStringSubmatch(line, -1) {
				if (omp.OutboundKey(m[1], true) || m[1] == OutboundKeyName) && !strings.Contains(line, "outbound == 'on' && secrets."+m[1]) {
					leaked = append(leaked, "line: "+strings.TrimSpace(line))
				}
			}
		}
		switch mode {
		case "on":
			if !slices.Contains(leaked, "Run skill: GH_GLOBAL") {
				t.Fatalf("on: the skill-secrets block should map GH_GLOBAL for the skills: %v", leaked)
			}
		default:
			if len(leaked) > 0 {
				t.Fatalf("%s: the run job maps outbound keys: %v", mode, leaked)
			}
		}
		if w.Mode != mode {
			t.Fatalf("%s: mode %q", mode, w.Mode)
		}
		for _, k := range []string{OutboundKeyName, "GH_GLOBAL", "RESEND_API_KEY", "TELEGRAM_BOT_TOKEN"} {
			if _, ok := w.Steps[DispatchKey][k]; !ok || w.Job[DispatchKey] != DispatchJob {
				t.Fatalf("%s: the dispatch job does not map %s", mode, k)
			}
		}
		for _, banned := range []string{"actions/cache", "download-artifact", "diel-bin", "steps.engine"} {
			if strings.Contains(dispatch, banned) {
				t.Fatalf("the dispatch job reuses %q from the run job", banned)
			}
		}
		if !strings.Contains(dispatch, "    needs: [run, publish, prs]\n") ||
			!strings.Contains(dispatch, "    if: ${{ !cancelled() && !inputs.update && needs.run.outputs.outbound == 'approve' }}\n") ||
			!strings.Contains(run, "      outbound: ${{ steps.mode.outputs.outbound }}\n") {
			t.Fatal("the dispatch job must need the run, publish and prs jobs and run only when its outbound output is approve")
		}
		if !strings.Contains(dispatch, "persist-credentials: false") || !strings.Contains(dispatch, "group: diel-outbound-") {
			t.Fatal("the dispatch job keeps no checkout credential and has its own concurrency group")
		}
	}
}

// Neither job reads the engine source or the outbound mode from diel.toml,
// which a run can push: both builds take ENGINE_PIN, and the run job's mode
// step outputs the pinned OUTBOUND_MODE (off for anything else).
func TestWorkflowReadsEngineAndModeFromThePin(t *testing.T) {
	wf := string(templateWorkflow(t))
	run, dispatch := jobText(t, wf)
	engine := wf[strings.Index(wf, "\n  engine:\n"):strings.Index(wf, "\n  update:\n")]
	if strings.Contains(wf, "awk") || strings.Contains(stepBody(t, engine, "Fetch engine source"), `SRC_REPO="$(sed`) {
		t.Fatal("a job still reads the mode or the engine source from diel.toml")
	}
	for _, job := range []string{stepBody(t, engine, "Fetch engine source"), stepBody(t, dispatch, "Fetch dispatch engine source")} {
		if !strings.Contains(job, `SRC_REPO="${ENGINE_PIN%%@*}"`) {
			t.Fatal("an engine build does not take its source from ENGINE_PIN")
		}
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	script := runScript(t, stepBody(t, run, "Read outbound mode"))
	for pinned, want := range map[string]string{"approve": "approve", "on": "on", "off": "off", "": "off", "bogus": "off"} {
		ws := t.TempDir()
		if err := os.MkdirAll(filepath.Join(ws, ".diel"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, ".diel", "daemon.env"), []byte("GIT_CONFIG_COUNT=1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		outFile := filepath.Join(ws, "out")
		cmd := exec.Command("bash", "-c", script)
		cmd.Env = append(os.Environ(), "DIEL_WORKSPACE="+ws, "GITHUB_OUTPUT="+outFile, "OUTBOUND_MODE="+pinned)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%q: %v\n%s", pinned, err, b)
		}
		if got, _ := os.ReadFile(outFile); strings.TrimSpace(string(got)) != "outbound="+want {
			t.Errorf("pinned %q: got %q", pinned, got)
		}
	}
}

// The dispatch job builds only when a draft still awaits a send or a record
// awaits a decision or a send, not for every draft ever staged, and drops a
// committed .diel/ first.
func TestDispatchWorkGate(t *testing.T) {
	for _, bin := range []string{"bash", "sha256sum"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip("no " + bin)
		}
	}
	_, dispatch := jobText(t, string(templateWorkflow(t)))
	script := runScript(t, stepBody(t, dispatch, "Check for outbound work"))
	for name, c := range map[string]struct {
		drafts  map[string]string
		records map[string]string
		want    bool
	}{
		"nothing":             {nil, nil, false},
		"sent and declined":   {map[string]string{"a.md": "---\nstatus: submitted\n---\n", "b.md": "---\nstatus: operator-declined\n---\n"}, map[string]string{"a.json": `{"state": "sent"}`}, false},
		"needs validation":    {map[string]string{"c.md": "---\nstatus: needs-validation\n---\n"}, nil, false},
		"awaiting":            {map[string]string{"d.md": "---\nstatus: pending_operator_send\n---\n"}, nil, true},
		"no status":           {map[string]string{"e.md": "---\nrepo: a/b\n---\n"}, nil, true},
		"record awaiting tap": {nil, map[string]string{"f.json": `{"state": "pending"}`}, true},
		// A failed or sending record, or a re-staged sent one already
		// carded, waits for the operator on that exact version.
		"failed same version":  {map[string]string{"g.md": "---\nstatus: pending\n---\n"}, map[string]string{"g.json": `{"hash": "` + sha("---\nstatus: pending\n---\n") + `", "state": "failed"}`}, false},
		"sending same version": {map[string]string{"h.md": "---\nstatus: pending\n---\n"}, map[string]string{"h.json": `{"hash": "` + sha("---\nstatus: pending\n---\n") + `", "state": "sending"}`}, false},
		"failed, edited since": {map[string]string{"i.md": "---\nstatus: pending\n---\nnew\n"}, map[string]string{"i.json": `{"hash": "` + sha("---\nstatus: pending\n---\n") + `", "state": "failed"}`}, true},
	} {
		ws := t.TempDir()
		for f, body := range c.drafts {
			writeFile(t, filepath.Join(ws, "memory", "pending-disclosures", f), body)
		}
		for f, body := range c.records {
			writeFile(t, filepath.Join(ws, "memory", "outbound", f), body)
		}
		writeFile(t, filepath.Join(ws, ".diel", "daemon.env"), "X=1\n")
		outFile := filepath.Join(t.TempDir(), "out")
		cmd := exec.Command("bash", "-c", script)
		cmd.Dir = ws
		cmd.Env = append(os.Environ(), "GITHUB_OUTPUT="+outFile)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, b)
		}
		got, _ := os.ReadFile(outFile)
		if strings.Contains(string(got), "any=true") != c.want {
			t.Errorf("%s: output %q, want work %v", name, got, c.want)
		}
		if _, err := os.Stat(filepath.Join(ws, ".diel")); !os.IsNotExist(err) {
			t.Errorf("%s: a committed .diel/ survived", name)
		}
	}
}

func runScript(t *testing.T, body string) string {
	t.Helper()
	_, script, ok := strings.Cut(body, "run: |\n")
	if !ok {
		t.Fatal("the step has no script")
	}
	var lines []string
	for _, l := range strings.Split(script, "\n") {
		lines = append(lines, strings.TrimPrefix(l, "          "))
	}
	return strings.Join(lines, "\n")
}

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The outbound mode follows [security] outbound, is idempotent, and leaves
// the engine pin (scaffold's, which only source set and update move) alone.
func TestSyncMode(t *testing.T) {
	raw := templateWorkflow(t)
	pin, _ := scaffold.WorkflowPin(raw)
	for _, mode := range []string{"approve", "on", "off"} {
		out, _, err := SyncMode(raw, mode)
		if err != nil {
			t.Fatal(err)
		}
		w := ParseWorkflow(out)
		if w.Mode != mode || w.Pin != pin {
			t.Errorf("%s: mode %q pin %q", mode, w.Mode, w.Pin)
		}
		again, changed, _ := SyncMode(out, mode)
		if changed || string(again) != string(out) {
			t.Errorf("%s: SyncMode is not idempotent", mode)
		}
	}
	if _, changed, err := SyncMode([]byte("jobs:\n  run:\n"), "approve"); changed || err != nil {
		t.Fatalf("a workflow without the mode is left alone: %v %v", changed, err)
	}
}

// Steps of one name in two jobs are kept apart: the dispatch job's
// "Configure git" never hides the run job's.
func TestParseWorkflowKeysStepsByJob(t *testing.T) {
	w := ParseWorkflow([]byte("jobs:\n  run:\n    steps:\n      - name: Configure git\n        env:\n          GH_GLOBAL: ${{ secrets.GH_GLOBAL }}\n        run: x\n  dispatch:\n    steps:\n      - name: Configure git\n        run: y\n"))
	if _, ok := w.Steps["Configure git"]["GH_GLOBAL"]; !ok || w.Job["Configure git"] != RunJob || w.Job["dispatch/Configure git"] != DispatchJob {
		t.Fatalf("steps %v jobs %v", w.Steps, w.Job)
	}
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
