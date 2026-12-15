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
	block := "    " + TokenBegin + "\n" + strings.Join(RunTokenLines("    ", false), "\n") + "\n    " + TokenEnd + "\n"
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

func TestRunTokenWrite(t *testing.T) {
	cases := map[string]struct {
		cfg  *config.File
		want bool
	}{
		"default":         {&config.File{}, false},
		"allow_prs":       {&config.File{Maintenance: config.Maintenance{AllowPRs: true}}, true},
		"repo write":      {&config.File{Grants: map[string]config.Grant{"g": {Capabilities: []string{"repository_write"}}}}, true},
		"revoked write":   {&config.File{Grants: map[string]config.Grant{"g": {Capabilities: []string{"repository_write"}, Revoked: true}}}, false},
		"repo read only":  {&config.File{Grants: map[string]config.Grant{"g": {Capabilities: []string{"repository_read"}}}}, false},
		"nil config read": {nil, false},
	}
	for name, c := range cases {
		if got := RunTokenWrite(c.cfg); got != c.want {
			t.Errorf("%s: RunTokenWrite = %v, want %v", name, got, c.want)
		}
	}
}

// allow_prs turns the block into a write token without DIEL_PUBLISH, and
// turning it off brings the read-only block back.
func TestSyncRunToken(t *testing.T) {
	wf := templateWorkflow(t)
	out, changed, err := SyncRunToken(wf, true)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	s := string(out)
	if !strings.Contains(s, "    permissions:\n      contents: write\n      actions: read\n      issues: read\n      pull-requests: write\n    "+TokenEnd) {
		t.Fatalf("write block not written:\n%s", s[strings.Index(s, TokenBegin):strings.Index(s, TokenEnd)])
	}
	if strings.Contains(s, "DIEL_PUBLISH: defer") {
		t.Fatal("a write token block must not defer the push")
	}
	back, changed, err := SyncRunToken(out, false)
	if err != nil || !changed || string(back) != string(wf) {
		t.Fatalf("read block not restored: changed=%v err=%v", changed, err)
	}
	if _, changed, err := SyncRunToken(wf, false); err != nil || changed {
		t.Fatalf("template already read-only: changed=%v err=%v", changed, err)
	}
	if _, _, err := SyncRunToken([]byte("    "+TokenBegin+"\n"), false); err == nil {
		t.Fatal("an unpaired marker must fail")
	}
	hand := []byte("jobs:\n  run:\n    permissions:\n      contents: write\n")
	if out, changed, err := SyncRunToken(hand, false); err != nil || changed || string(out) != string(hand) {
		t.Fatal("a workflow without the markers is the operator's")
	}
	cfg := &config.File{Maintenance: config.Maintenance{AllowPRs: true}}
	if _, _, ch, err := SyncParts(wf, cfg, nil); err != nil || !ch.Token {
		t.Fatalf("SyncParts must sync the token block: %+v %v", ch, err)
	}
}
