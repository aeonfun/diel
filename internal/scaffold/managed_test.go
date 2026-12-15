package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedFilesForASubdirectoryWorkspace(t *testing.T) {
	root := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	ws := filepath.Join(root, "agent")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	files, err := Managed(ws)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]ManagedFile{}
	for _, f := range files {
		by[f.Path] = f
	}
	wf, ok := by["../.github/workflows/diel.yml"]
	if !ok || !strings.Contains(string(wf.Content), `DIEL_WORKSPACE: "agent"`) {
		t.Fatalf("workflow not rendered for the subdirectory: %v", ok)
	}
	if by["diel"].Mode != 0o755 || by[".gitignore"].Content == nil || by["skills/heartbeat/SKILL.md"].Content == nil || by["AGENTS.md"].Content == nil {
		t.Fatal("launcher, .gitignore, AGENTS.md and built-in skills are managed")
	}
	for _, p := range []string{"diel.toml", "STRATEGY.md", "soul/SOUL.md", "memory/MEMORY.md", "gitignore"} {
		if _, ok := by[p]; ok {
			t.Errorf("%s must stay the operator's", p)
		}
	}
	// What init writes is what Managed renders, byte for byte.
	if err := MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(f.Path)))
		if err != nil || string(b) != string(f.Content) {
			t.Errorf("%s differs from what init wrote (%v)", f.Path, err)
		}
	}
}

// TestScaffoldWorkflowUpdateSteps pins the update plumbing in the instance
// workflow: the check runs before any skill with the source token, the
// update dispatch opens a PR with a token that can push workflow changes and
// runs no skill, and a commit pin is fetched by id.
func TestScaffoldWorkflowUpdateSteps(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("templates", "workflows-diel.yml"))
	if err != nil {
		t.Fatal(err)
	}
	wf := string(raw)
	body := func(name string) string {
		i := stepIndex(wf, name)
		if i < 0 {
			t.Fatalf("no %s step", name)
		}
		b := wf[i+len("- name: "+name+"\n"):]
		if j := strings.Index(b, "\n      - "); j >= 0 {
			b = b[:j]
		}
		return b
	}
	check, run := stepIndex(wf, "Check for updates"), stepIndex(wf, "Run skill")
	if check < 0 || check > run || check < stepIndex(wf, "Remove engine source") {
		t.Fatal("the update check must run after the source clone is gone and before any skill")
	}
	if !strings.Contains(body("Check for updates"), "update check --quiet --auto") {
		t.Fatal("check step must be quiet and honor [update] check")
	}
	up := body("Open update PR")
	for _, want := range []string{"DIEL_UPDATE_TOKEN", "update --pr --yes"} {
		if !strings.Contains(up, want) {
			t.Errorf("update step missing %q", want)
		}
	}
	if !strings.Contains(wf, "\n  update:\n    # ") || !strings.Contains(wf, "    needs: engine\n    if: ${{ inputs.update }}\n") {
		t.Fatal("the update PR is opened by its own job, only on an update dispatch")
	}
	if !strings.Contains(wf, "    needs: [engine, cross-repo-check]\n    if: ${{ !inputs.update }}\n") {
		t.Fatal("an update dispatch must not run skills or publish")
	}
	if stepIndex(wf, "Configure git") > stepIndex(wf, "Open update PR") {
		t.Fatal("the update PR commits, so git identity comes first")
	}
	if !strings.Contains(wf, `fetch -q --depth 1 "https://github.com/${SRC_REPO}.git" "${SRC_REF:-HEAD}"`) {
		t.Fatal("a commit pin must be fetched by id")
	}
}
