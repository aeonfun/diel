package due

import (
	"os"
	"path/filepath"
	"testing"
)

// LD-4: on a public instance any GitHub user can open an issue or comment.
// Only the owner, members and collaborators count as trusted senders.
func TestGitHubEventSender(t *testing.T) {
	cases := []struct {
		name, payload string
		want          bool
	}{
		{"stranger opens an issue", `{"action":"opened","sender":{"login":"eve"},"repository":{"owner":{"login":"acme"}},"issue":{"number":1,"user":{"login":"eve"},"author_association":"NONE"}}`, false},
		{"contributor opens an issue", `{"action":"opened","sender":{"login":"eve"},"repository":{"owner":{"login":"acme"}},"issue":{"number":1,"user":{"login":"eve"},"author_association":"CONTRIBUTOR"}}`, false},
		{"collaborator opens an issue", `{"action":"opened","sender":{"login":"bob"},"repository":{"owner":{"login":"acme"}},"issue":{"number":1,"user":{"login":"bob"},"author_association":"COLLABORATOR"}}`, true},
		{"stranger comments on the owner's issue", `{"action":"created","sender":{"login":"eve"},"repository":{"owner":{"login":"acme"}},"issue":{"number":1,"user":{"login":"acme"},"author_association":"OWNER"},"comment":{"id":9,"user":{"login":"eve"},"author_association":"NONE"}}`, false},
		{"member comments", `{"action":"created","sender":{"login":"bob"},"repository":{"owner":{"login":"org"}},"issue":{"number":1,"user":{"login":"eve"},"author_association":"NONE"},"comment":{"id":9,"user":{"login":"bob"},"author_association":"MEMBER"}}`, true},
		{"stranger edits a member's issue text", `{"action":"edited","sender":{"login":"eve"},"repository":{"owner":{"login":"acme"}},"issue":{"number":1,"user":{"login":"bob"},"author_association":"MEMBER"}}`, false},
		{"owner edits a stranger's issue", `{"action":"edited","sender":{"login":"acme"},"repository":{"owner":{"login":"acme"}},"issue":{"number":1,"user":{"login":"eve"},"author_association":"NONE"}}`, true},
		{"stranger opens a pull request", `{"action":"opened","sender":{"login":"eve"},"repository":{"owner":{"login":"acme"}},"pull_request":{"number":2,"user":{"login":"eve"},"author_association":"FIRST_TIME_CONTRIBUTOR"}}`, false},
		{"dispatch without an item", `{"action":"diel-ping","sender":{"login":"acme"}}`, true},
	}
	for _, c := range cases {
		path := filepath.Join(t.TempDir(), "event.json")
		if err := os.WriteFile(path, []byte(c.payload), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, _ := GitHubEventSender(path); got != c.want {
			t.Errorf("%s: trusted = %v, want %v", c.name, got, c.want)
		}
	}
	if got, _ := GitHubEventSender(filepath.Join(t.TempDir(), "missing.json")); got {
		t.Error("an unreadable payload is trusted")
	}
}
