package statesync

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/outbound"
)

// A disclosure decided differently on two machines conflicts on its record
// in memory/outbound. The Resolver settles it with outbound.MergeRecord, not a
// key merge: the decline wins over the approval, so nothing is sent, and the
// disagreement is reported for an alert. Two identical approvals merge
// without a note.
func TestResolverMergesOutboundDecisions(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	rel := outbound.Dir + "/acme-x.json"
	record := func(state, decision, operator string) string {
		r := map[string]any{"id": "acme-x", "draft": "memory/pending-disclosures/acme-x.md", "hash": "h1", "token": "t1", "channel": "pvr", "repo": "acme/x", "state": state, "updated_at": "2026-10-09T12:00:00Z"}
		if decision != "" {
			r["decision"] = map[string]any{"decision": decision, "operator": operator, "via": "cli", "hash": "h1", "at": "2026-10-09T12:00:00Z"}
		}
		b, _ := json.MarshalIndent(r, "", "  ")
		return string(b) + "\n"
	}
	for name, tc := range map[string]struct {
		upstream, local string
		want            string
		note            bool
	}{
		"approve vs reject": {record("approved", "approve", "tg:1"), record("declined", "reject", "operator"), "declined", true},
		"reject vs approve": {record("declined", "reject", "tg:1"), record("approved", "approve", "operator"), "declined", true},
		"same approvals":    {record("approved", "approve", "tg:1"), record("approved", "approve", "operator"), "approved", false},
	} {
		t.Run(name, func(t *testing.T) {
			ws := t.TempDir()
			git := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir = ws
				cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
					"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
				if out, err := cmd.CombinedOutput(); err != nil && args[0] != "rebase" {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			write := func(body string) {
				t.Helper()
				p := filepath.Join(ws, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			git("init", "-q", "-b", "main")
			write(record("pending", "", ""))
			git("add", "-A")
			git("commit", "-q", "-m", "base")
			git("checkout", "-q", "-b", "local")
			write(tc.local)
			git("commit", "-q", "-am", "local")
			git("checkout", "-q", "main")
			write(tc.upstream)
			git("commit", "-q", "-am", "upstream")
			git("checkout", "-q", "local")
			git("rebase", "main")
			if u, _ := exec.Command("git", "-C", ws, "ls-files", "-u").Output(); len(u) == 0 {
				t.Fatal("setup: the rebase did not conflict")
			}
			r := &Resolver{}
			if err := r.Resolve(ws, []string{rel}); err != nil {
				t.Fatal(err)
			}
			raw, _ := os.ReadFile(filepath.Join(ws, filepath.FromSlash(rel)))
			var got outbound.Record
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("merged record is not JSON: %v\n%s", err, raw)
			}
			if got.State != tc.want {
				t.Fatalf("merged state %s, want %s\n%s", got.State, tc.want, raw)
			}
			if tc.want == "declined" && (got.Decision == nil || got.Decision.Decision != "reject") {
				t.Fatalf("a declined record kept the approval: %s", raw)
			}
			if hasNote := len(r.Notes()) > 0; hasNote != tc.note || (tc.note && !strings.Contains(r.Notes()[0], "acme-x")) {
				t.Fatalf("notes = %v", r.Notes())
			}
			if _, ok := r.Batch(); ok {
				t.Fatal("an outbound record fell back to keep-upstream")
			}
		})
	}
}
