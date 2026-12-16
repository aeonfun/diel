package update

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/merge3"
	"github.com/aeonfun/diel/internal/scaffold"
	"github.com/aeonfun/diel/internal/secrets"
)

// preSG3 is this build's workflow as it shipped before the run job's token
// went read-only: no managed token block, a write token for the whole
// workflow, and no publish job.
func preSG3(t *testing.T, wf string) string {
	t.Helper()
	i, j := strings.Index(wf, "    "+secrets.TokenBegin+"\n"), strings.Index(wf, secrets.TokenEnd+"\n")
	p, d := strings.Index(wf, "\n  publish:\n"), strings.Index(wf, "\n  dispatch:\n")
	if i < 0 || j < i || p < 0 || d < p {
		t.Fatal("template has no token block or publish job")
	}
	old := wf[:i] + wf[j+len(secrets.TokenEnd)+1:p] + wf[d:]
	return strings.Replace(old, "permissions:\n  contents: read\n", "permissions:\n  contents: write\n  actions: read\n  issues: read\n  pull-requests: write\n", 1)
}

// An update moves an instance on the old workflow to the read-only run job,
// the publish job and the prs job, keeps its own managed regions, and the
// sync after it keeps the token read-only for an instance that opens pull
// requests: the prs job opens them.
func TestUpdateCarriesTheRunToken(t *testing.T) {
	raw, err := fs.ReadFile(scaffold.Templates(), "workflows-diel.yml")
	if err != nil {
		t.Fatal(err)
	}
	theirs := string(raw)
	base := preSG3(t, theirs)
	ours := strings.Replace(base, "    - cron: \"4 * * * *\"\n", "    - cron: \"7 9 * * *\"\n", 1)
	in := merge3.Input{Ours: []byte(ours), Theirs: raw, BaseHash: merge3.Hash([]byte(base)), Base: func() ([]byte, bool) { return []byte(base), true }}
	mine := managedSides(&in)
	r, err := merge3.Decide(context.Background(), in)
	if err != nil || !r.Action.Changes() {
		t.Fatalf("decide = %v, %v", r.Action, err)
	}
	out := string(scaffold.WithRegions(r.Content, mine))
	if !strings.Contains(out, "      DIEL_PUBLISH: defer\n") || !strings.Contains(out, "\n  publish:\n") || !strings.Contains(out, "\n  prs:\n") || !strings.Contains(out, "    - cron: \"7 9 * * *\"\n") {
		t.Fatal("the update did not bring the read-only run job, the publish and prs jobs, or lost the instance's schedule")
	}
	cfg := &config.File{Maintenance: config.Maintenance{AllowPRs: true}}
	synced, ch, err := secrets.SyncRunToken([]byte(out))
	if err != nil || ch || !strings.Contains(string(synced), "DIEL_PUBLISH: defer") || secrets.PRsJobProblem(synced, cfg) != "" {
		t.Fatalf("allow_prs keeps the read-only block after the update: changed=%v err=%v", ch, err)
	}
}

// An instance on the first SG-3 workflow, whose run job got a write token for
// allow_prs and which has no prs job, gets the read-only block and the prs job.
func TestUpdateDropsTheRunJobWriteToken(t *testing.T) {
	raw, err := fs.ReadFile(scaffold.Templates(), "workflows-diel.yml")
	if err != nil {
		t.Fatal(err)
	}
	theirs := string(raw)
	i, j := strings.Index(theirs, "\n  prs:\n"), strings.Index(theirs, "\n  dispatch:\n")
	if i < 0 || j < i {
		t.Fatal("template has no prs job before dispatch")
	}
	base := strings.Replace(theirs[:i]+theirs[j:], "      contents: read\n      actions: read\n      issues: read\n      pull-requests: read\n    env:\n      DIEL_PUBLISH: defer\n    "+secrets.TokenEnd,
		"      contents: write\n      actions: read\n      issues: read\n      pull-requests: write\n    "+secrets.TokenEnd, 1)
	base = strings.Replace(base, "needs: [run, publish, prs]", "needs: [run, publish]", 1)
	in := merge3.Input{Ours: []byte(base), Theirs: raw, BaseHash: merge3.Hash([]byte(base)), Base: func() ([]byte, bool) { return []byte(base), true }}
	mine := managedSides(&in)
	r, err := merge3.Decide(context.Background(), in)
	if err != nil || !r.Action.Changes() {
		t.Fatalf("decide = %v, %v", r.Action, err)
	}
	out := scaffold.WithRegions(r.Content, mine)
	synced, _, err := secrets.SyncRunToken(out)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.File{Maintenance: config.Maintenance{AllowPRs: true}}
	if secrets.RunJobCanWrite(synced) || secrets.PRsJobProblem(synced, cfg) != "" {
		t.Fatal("after the update and sync the run job must only read and the prs job must be there")
	}
}
