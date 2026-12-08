package runner

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLinkWorkspacePaths: a path a card names becomes a link to it on the
// instance's GitHub branch when it exists and will be on origin; anything
// else (a missing or unpublished file, a code block, a longer code span, a URL)
// is left as written.
func TestLinkWorkspacePaths(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	runGit(t, ws, "init", "-q", "-b", "main")
	runGit(t, ws, "remote", "add", "origin", "https://github.com/example-org/audit-agent.git")
	for _, f := range []string{"output/vuln-scanner/latest.md", "memory/vuln-scanner/drafts/a_b.md", "skills/vuln-scanner/SKILL.md", "scratch/x.md"} {
		p := filepath.Join(ws, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, ws, "add", "skills")
	published := []string{"output/vuln-scanner", "memory/vuln-scanner"}
	base := "https://github.com/example-org/audit-agent/"
	cases := []struct{ in, want string }{
		{"Full result: output/vuln-scanner/latest.md", "Full result: [output/vuln-scanner/latest.md](" + base + "blob/main/output/vuln-scanner/latest.md)"},
		{"Full result: `output/vuln-scanner/latest.md`.", "Full result: [output/vuln-scanner/latest.md](" + base + "blob/main/output/vuln-scanner/latest.md)."},
		{"Draft: memory/vuln-scanner/drafts/a_b.md", `Draft: [memory/vuln-scanner/drafts/a\_b.md](` + base + "blob/main/memory/vuln-scanner/drafts/a_b.md)"},
		{"Drafts in memory/vuln-scanner/", "Drafts in [memory/vuln-scanner/](" + base + "tree/main/memory/vuln-scanner)"},
		{"Skill: (skills/vuln-scanner/SKILL.md)", "Skill: ([skills/vuln-scanner/SKILL.md](" + base + "blob/main/skills/vuln-scanner/SKILL.md))"},
		{"not published: scratch/x.md", "not published: scratch/x.md"},
		{"missing: output/vuln-scanner/nope.md", "missing: output/vuln-scanner/nope.md"},
		{"run `cat output/vuln-scanner/latest.md`", "run `cat output/vuln-scanner/latest.md`"},
		{"see https://example.com/output/vuln-scanner/latest.md", "see https://example.com/output/vuln-scanner/latest.md"},
		{"[report](output/vuln-scanner/latest.md)", "[report](output/vuln-scanner/latest.md)"},
		{"```\noutput/vuln-scanner/latest.md\n```", "```\noutput/vuln-scanner/latest.md\n```"},
		{"../output/vuln-scanner/latest.md", "../output/vuln-scanner/latest.md"},
	}
	for _, c := range cases {
		if got := linkWorkspacePaths(ws, published, c.in); got != c.want {
			t.Errorf("link(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}

	local := t.TempDir()
	if err := os.MkdirAll(filepath.Join(local, "output", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := linkWorkspacePaths(local, []string{"output/x"}, "see output/x"); got != "see output/x" {
		t.Fatalf("no GitHub origin: %q, want it unchanged", got)
	}
}
