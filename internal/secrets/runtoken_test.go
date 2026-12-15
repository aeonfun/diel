package secrets

import (
	"strings"
	"testing"
	"time"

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
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	const repo = "me/inst"
	grant := func(g config.Grant) *config.File {
		if g.Capabilities == nil {
			g.Capabilities = []string{"repository_write"}
		}
		return &config.File{Grants: map[string]config.Grant{"g": g}}
	}
	cases := map[string]struct {
		cfg  *config.File
		repo string
		want bool
	}{
		"default":            {&config.File{}, repo, false},
		"allow_prs":          {&config.File{Maintenance: config.Maintenance{AllowPRs: true}}, repo, true},
		"repo write":         {grant(config.Grant{}), repo, true},
		"this repo":          {grant(config.Grant{Targets: []string{"Me/Inst"}, Runtime: "actions"}), repo, true},
		"any runtime":        {grant(config.Grant{Targets: []string{repo}, Runtime: "any"}), repo, true},
		"other repo":         {grant(config.Grant{Targets: []string{"otherorg/x"}}), repo, false},
		"targeted, no repo":  {grant(config.Grant{Targets: []string{repo}}), "", false},
		"local only":         {grant(config.Grant{Runtime: "local"}), repo, false},
		"expired":            {grant(config.Grant{Expires: "2026-12-01"}), repo, false},
		"not yet expired":    {grant(config.Grant{Expires: "2027-01-01"}), repo, true},
		"revoked write":      {grant(config.Grant{Revoked: true}), repo, false},
		"repo read only":     {grant(config.Grant{Capabilities: []string{"repository_read"}}), repo, false},
		"nil config read":    {nil, repo, false},
		"daily cap not used": {grant(config.Grant{MaxDailyActions: 1}), repo, true},
	}
	for name, c := range cases {
		if got := RunTokenWrite(c.cfg, c.repo, now); got != c.want {
			t.Errorf("%s: RunTokenWrite = %v, want %v", name, got, c.want)
		}
	}
	if r := RunTokenWriteReason(grant(config.Grant{}), repo, now); r != "[grants.g] repository_write" {
		t.Errorf("reason = %q", r)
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

// A workflow without the token markers keeps its token: the problem is
// reported, louder when the run job's token can write.
func TestRunTokenProblem(t *testing.T) {
	now := time.Now()
	if p := RunTokenProblem(templateWorkflow(t), &config.File{}, "me/inst", now); p != "" {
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
		p := RunTokenProblem([]byte(c.wf), &config.File{}, "me/inst", now)
		if !strings.Contains(p, "not managed") || strings.Contains(p, "can write contents") != c.write {
			t.Errorf("%s: problem = %q", name, p)
		}
	}
	allow := &config.File{Maintenance: config.Maintenance{AllowPRs: true}}
	if p := RunTokenProblem([]byte(cases["job write"].wf), allow, "me/inst", now); strings.Contains(p, "can write contents") {
		t.Errorf("allow_prs asks for the write token: %s", p)
	}
}
