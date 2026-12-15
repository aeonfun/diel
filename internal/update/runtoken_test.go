package update

import (
	"context"
	"io/fs"
	"strings"
	"testing"
	"time"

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

// An update moves an instance on the old workflow to the read-only run job
// and the publish job, keeps its own managed regions, and the sync after it
// gives an instance that opens pull requests its write token back.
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
	if !strings.Contains(out, "      DIEL_PUBLISH: defer\n") || !strings.Contains(out, "\n  publish:\n") || !strings.Contains(out, "    - cron: \"7 9 * * *\"\n") {
		t.Fatal("the update did not bring the read-only run job and the publish job, or lost the instance's schedule")
	}
	cfg := &config.File{Maintenance: config.Maintenance{AllowPRs: true}}
	synced, ch, err := secrets.SyncRunToken([]byte(out), secrets.RunTokenWrite(cfg, "me/inst", time.Now()))
	if err != nil || !ch || strings.Contains(string(synced), "DIEL_PUBLISH: defer") {
		t.Fatalf("allow_prs must get the write block after the update: changed=%v err=%v", ch, err)
	}
}
