package pack

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/scope"
	"github.com/aeonfun/aeon-next/internal/toolchain"
	"github.com/pelletier/go-toml/v2"
)

// A dotted tool (server.tool) mounts as mcp__server_tool, so it only exists
// when the pack ships that server. research-brief declared web.search and
// web.fetch with no web server and every run failed before the agent started
// ("Unknown tools in --tools: mcp__web_search, mcp__web_fetch"). Web search is
// the built-in web_search; a URL is fetched by the built-in read tool.
func TestExampleSkillsDeclareOnlyMountedTools(t *testing.T) {
	t.Parallel()
	packs, err := filepath.Glob(filepath.Join("..", "..", "examples", "*", "pack.toml"))
	if err != nil || len(packs) == 0 {
		t.Fatalf("no example packs: %v", err)
	}
	for _, p := range packs {
		var man struct {
			Skills  []string `toml:"skills"`
			Servers []struct {
				Name string `toml:"name"`
			} `toml:"servers"`
		}
		if err := decodeTOML(p, &man); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		servers := map[string]bool{}
		for _, s := range man.Servers {
			servers[s.Name] = true
		}
		for _, name := range man.Skills {
			var sk struct {
				Tools     []string `toml:"tools"`
				Toolchain []string `toml:"toolchain"`
			}
			if err := decodeTOML(filepath.Join(filepath.Dir(p), "skills", name, "skill.toml"), &sk); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for _, tool := range sk.Tools {
				if server, _, dotted := strings.Cut(tool, "."); dotted && !servers[server] {
					t.Errorf("%s declares %s but pack %s ships no %q server", name, tool, filepath.Base(filepath.Dir(p)), server)
				}
			}
			raw, err := os.ReadFile(filepath.Join(filepath.Dir(p), "skills", name, "SKILL.md"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "`web.fetch`") {
				t.Errorf("%s/SKILL.md tells the model to use web.fetch, which no run has", name)
			}
			// A staged tool the skill runs must be in its toolchain, or a stock
			// runner never has it: a scanner once ran semgrep, trufflehog and
			// osv-scanner with no toolchain line, so every arm was skipped.
			declared := map[string]bool{}
			for _, tool := range sk.Toolchain {
				if !toolchain.Known(tool) {
					t.Errorf("%s toolchain names %q, which has no install recipe", name, tool)
				}
				declared[tool] = true
			}
			for _, tool := range toolchain.Names() {
				if !declared[tool] && regexp.MustCompile(`(^|[^\w-])`+regexp.QuoteMeta(tool)+`([^\w-]|$)`).Match(raw) {
					t.Errorf("%s/SKILL.md runs %s but its skill.toml toolchain does not stage it", name, tool)
				}
			}
		}
	}
}

func decodeTOML(path string, v any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return toml.Unmarshal(raw, v)
}

// State files a skill's SKILL.md writes must be inside its write scope or a
// pack grant, or the engine reverts them after every run and the skill never
// remembers anything. vuln-tracker persisted memory/pvr-log.json with no grant.
func TestExampleSkillStateWritesAreGranted(t *testing.T) {
	t.Parallel()
	cases := []struct{ pack, skill, path string }{
		{"security", "vuln-tracker", "memory/pvr-log.json"},
		{"security", "injection-drill", "memory/injection-drill.json"},
		{"security", "variant-hunt", "memory/variant-candidates.json"},
		{"security", "scanner-recall", "memory/scanner-recall.json"},
		{"security", "vuln-verify", "memory/findings-ledger.json"},
		{"security", "vuln-verify", "memory/pending-disclosures"},
	}
	for _, c := range cases {
		dir := filepath.Join("..", "..", "examples", c.pack)
		var man struct {
			Permissions map[string]struct {
				Write []string `toml:"write"`
			} `toml:"permissions"`
		}
		if err := decodeTOML(filepath.Join(dir, "pack.toml"), &man); err != nil {
			t.Fatal(err)
		}
		var sk struct {
			WriteScope string `toml:"write_scope"`
		}
		if err := decodeTOML(filepath.Join(dir, "skills", c.skill, "skill.toml"), &sk); err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(filepath.Join(dir, "skills", c.skill, "SKILL.md"))
		if err != nil || !strings.Contains(string(body), c.path) {
			t.Fatalf("%s/SKILL.md no longer mentions %s (%v); update this case", c.skill, c.path, err)
		}
		allow := append(scope.Allowed(sk.WriteScope, c.skill, "<run>"), man.Permissions[c.skill].Write...)
		if !scope.Covers(c.path, allow) {
			t.Errorf("%s writes %s but neither write_scope %s nor [permissions.%s] covers it", c.skill, c.path, sk.WriteScope, c.skill)
		}
	}
}
