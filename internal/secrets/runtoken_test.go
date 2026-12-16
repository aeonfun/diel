package secrets

import (
	"strings"
	"testing"

	"github.com/aeonfun/diel/internal/config"
)

// The template's run job token only reads and defers every push to the
// publish job, and that block is the managed one `diel secrets workflow`
// writes.
func TestTemplateRunTokenReadsOnly(t *testing.T) {
	wf := string(templateWorkflow(t))
	block := "    " + TokenBegin + "\n" + strings.Join(RunTokenLines("    "), "\n") + "\n    " + TokenEnd + "\n"
	if strings.Count(wf, TokenBegin) != 1 || !strings.Contains(wf, block) {
		t.Fatalf("template run job has no read-only managed token block:\n%s", block)
	}
	run := wf[strings.Index(wf, "\n  run:\n"):]
	run = run[:strings.Index(run, "\n  publish:\n")]
	if !strings.Contains(run, block) {
		t.Fatal("the managed token block is not in the run job")
	}
	for _, w := range []string{"contents: write", "pull-requests: write", "actions: write"} {
		if strings.Contains(run, w) {
			t.Fatalf("the run job's token holds %s", w)
		}
	}
}

// A block an older diel wrote with a write token (for allow_prs or a
// repository_write grant) goes back to read-only, whatever diel.toml says:
// the prs job opens and merges pull requests now.
func TestSyncRunToken(t *testing.T) {
	wf := templateWorkflow(t)
	old := strings.Replace(string(wf), "      contents: read\n      actions: read\n      issues: read\n      pull-requests: read\n    env:\n      DIEL_PUBLISH: defer\n    "+TokenEnd,
		"      contents: write\n      actions: read\n      issues: read\n      pull-requests: write\n    "+TokenEnd, 1)
	if old == string(wf) {
		t.Fatal("test setup: the template block did not match")
	}
	back, changed, err := SyncRunToken([]byte(old))
	if err != nil || !changed || string(back) != string(wf) {
		t.Fatalf("read block not restored: changed=%v err=%v", changed, err)
	}
	if _, changed, err := SyncRunToken(wf); err != nil || changed {
		t.Fatalf("template already read-only: changed=%v err=%v", changed, err)
	}
	if _, _, err := SyncRunToken([]byte("    " + TokenBegin + "\n")); err == nil {
		t.Fatal("an unpaired marker must fail")
	}
	hand := []byte("jobs:\n  run:\n    permissions:\n      contents: write\n")
	if out, changed, err := SyncRunToken(hand); err != nil || changed || string(out) != string(hand) {
		t.Fatal("a workflow without the markers is the operator's")
	}
	for _, cfg := range []*config.File{{}, {Maintenance: config.Maintenance{AllowPRs: true}},
		{Grants: map[string]config.Grant{"g": {Capabilities: []string{"repository_write"}}}}} {
		out, _, ch, err := SyncParts([]byte(old), cfg, nil)
		if err != nil || !ch.Token || strings.Contains(string(out), "contents: write\n      actions: read\n      issues") {
			t.Fatalf("SyncParts must write the read-only block for %+v: %+v %v", cfg.Maintenance, ch, err)
		}
	}
}

// allow_prs needs the prs job; the template has it.
func TestPRsJobProblem(t *testing.T) {
	wf := templateWorkflow(t)
	allow := &config.File{Maintenance: config.Maintenance{AllowPRs: true}}
	if p := PRsJobProblem(wf, allow); p != "" {
		t.Fatalf("the template has a prs job: %s", p)
	}
	s := string(wf)
	i, j := strings.Index(s, "\n  prs:\n"), strings.Index(s, "\n  dispatch:\n")
	if i < 0 || j < i {
		t.Fatal("template has no prs job before dispatch")
	}
	without := []byte(s[:i] + s[j:])
	if p := PRsJobProblem(without, allow); !strings.Contains(p, "no prs job") {
		t.Fatalf("problem = %q", p)
	}
	if p := PRsJobProblem(without, &config.File{}); p != "" {
		t.Fatalf("allow_prs off needs no prs job: %s", p)
	}
}

// A workflow without the token markers keeps its token: the problem is
// reported, louder when the run job's token can write.
func TestRunTokenProblem(t *testing.T) {
	if p := RunTokenProblem(templateWorkflow(t)); p != "" {
		t.Fatalf("the template is managed: %s", p)
	}
	cases := map[string]struct {
		wf    string
		write bool
	}{
		"job write":        {"permissions:\n  contents: read\njobs:\n  run:\n    permissions:\n      contents: write\n    steps: []\n", true},
		"job read":         {"permissions:\n  contents: write\njobs:\n  run:\n    permissions:\n      contents: read\n    steps: []\n  publish:\n    permissions:\n      contents: write\n", false},
		"top write":        {"permissions:\n  contents: write\njobs:\n  run:\n    steps: []\n", true},
		"top write-all":    {"permissions: write-all\njobs:\n  run:\n    steps: []\n", true},
		"top read":         {"permissions:\n  contents: read\njobs:\n  run:\n    steps: []\n", false},
		"none (default)":   {"jobs:\n  run:\n    steps: []\n", true},
		"other job writes": {"permissions:\n  contents: read\njobs:\n  run:\n    steps: []\n  publish:\n    permissions:\n      contents: write\n", false},
		"job read-all":     {"jobs:\n  run:\n    permissions: read-all\n", false},
		"commented perms":  {"jobs:\n  run:\n    permissions:\n      # note\n      contents: write\n", true},
	}
	for name, c := range cases {
		if got := RunJobCanWrite([]byte(c.wf)); got != c.write {
			t.Errorf("%s: RunJobCanWrite = %v, want %v", name, got, c.write)
		}
		p := RunTokenProblem([]byte(c.wf))
		if !strings.Contains(p, "not managed") || strings.Contains(p, "can write contents") != c.write {
			t.Errorf("%s: problem = %q", name, p)
		}
	}
}
