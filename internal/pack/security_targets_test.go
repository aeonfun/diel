package pack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Issue #334: exact targets are canonicalized by `aeon tool repo-target`
// (internal/repotarget, which carries the behaviour tests: accepted forms, the
// 22 reject cases, the whole-list rejection and the feed round trip). One
// implementation serves every skill that takes one, so they cannot drift
// apart on identity.

// The contracts route exact targets through the helper, keep GitLab on
// GitLab adapters, and forward an optional GitLab token.
func TestSecurityContractsHandleGitLabTargets(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..", "examples", "security", "skills")
	want := map[string][]string{
		"repo-radar": {
			"aeon tool repo-target",
			"exact_repos",
			"repos/<owner>/<repo>",
			"never search for substitutes",
			"path_with_namespace",
			"contains `/` or `://`",
			"curl -sf -h @-",
		},
	}
	for name, needles := range want {
		raw, err := os.ReadFile(filepath.Join(root, name, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		body := strings.ToLower(string(raw))
		for _, n := range needles {
			if !strings.Contains(body, strings.ToLower(n)) {
				t.Errorf("%s contract is missing %q", name, n)
			}
		}
		if strings.Contains(body, "repo_target.py") {
			t.Errorf("%s still calls the retired Python helper", name)
		}
		if strings.Contains(body, "private-token: $gitlab_token") || strings.Contains(body, "oauth2:$gitlab_token") {
			t.Errorf("%s puts GITLAB_TOKEN on a command line", name)
		}
		manifest, err := os.ReadFile(filepath.Join(root, name, "skill.toml"))
		if err != nil {
			t.Fatal(err)
		}
		declared := false
		for _, line := range strings.Split(string(manifest), "\n") {
			if strings.HasPrefix(line, "secrets ") && strings.Contains(line, `"GITLAB_TOKEN?"`) {
				declared = true
			}
		}
		if !declared {
			t.Errorf("%s does not forward the optional GITLAB_TOKEN", name)
		}
	}
}
