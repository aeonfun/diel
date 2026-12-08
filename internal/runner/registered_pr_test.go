package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/scope"
	"github.com/aeonfun/aeon-next/internal/skill"
)

const testSHA = "447ef8c5268af42f04dca4a4b890522f180c779a"

func registrationFixture(t *testing.T, body string, grants map[string]config.Grant, caps []string, written bool) (*config.File, *skill.Skill, []scope.Change) {
	t.Helper()
	root := t.TempDir()
	cfg := &config.File{WorkspaceDir: root, Grants: grants}
	sk := &skill.Skill{Name: "feature", Capabilities: caps}
	rel := registeredPRRel(sk.Name)
	if body != "" {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var changes []scope.Change
	if written {
		changes = []scope.Change{{Path: rel, Kind: "added", Allowed: true}}
	}
	return cfg, sk, changes
}

func writeGrant(targets ...string) map[string]config.Grant {
	return map[string]config.Grant{"repo-write": {Capabilities: []string{"repository_write"}, Targets: targets}}
}

func validBody(url string) string {
	return `{"url":"` + url + `","head_sha":"` + testSHA + `"}`
}

func TestSkillRegisteredPR(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)
	const url = "https://github.com/example-org/example-repo/pull/96"
	write := []string{"repository_write"}

	cases := []struct {
		name    string
		body    string
		grants  map[string]config.Grant
		caps    []string
		written bool
		wantOK  bool
		wantErr string
	}{
		{name: "valid registration is honoured", body: validBody(url), grants: writeGrant("example-org/example-repo"), caps: write, written: true, wantOK: true},
		// A file left by an earlier run must never be re-offered for merge.
		{name: "stale file from an earlier run is ignored", body: validBody(url), grants: writeGrant("example-org/example-repo"), caps: write, written: false},
		{name: "no registration at all", written: false},
		{name: "skill without repository_write is refused", body: validBody(url), grants: writeGrant("example-org/example-repo"), caps: []string{"repository_read"}, written: true, wantErr: "does not declare repository_write"},
		{name: "non-github url is refused", body: validBody("https://evil.example/owner/repo/pull/1"), grants: writeGrant(), caps: write, written: true, wantErr: "is not https://github.com"},
		{name: "url with trailing path is refused", body: validBody(url + "/files"), grants: writeGrant(), caps: write, written: true, wantErr: "is not https://github.com"},
		{name: "short sha is refused", body: `{"url":"` + url + `","head_sha":"447ef8c5"}`, grants: writeGrant(), caps: write, written: true, wantErr: "40-character sha"},
		{name: "malformed json is refused", body: `{"url":`, grants: writeGrant(), caps: write, written: true, wantErr: "parse"},
		// The grant must cover the repository the PR is on, not the workspace
		// origin: that is the repository a merge would change.
		{name: "pr on a repo the grant does not cover is refused", body: validBody("https://github.com/someone-else/other-repo/pull/7"), grants: writeGrant("example-org/example-repo"), caps: write, written: true, wantErr: "no active repository_write grant covers someone-else/other-repo"},
		{name: "revoked grant is refused", body: validBody(url), grants: map[string]config.Grant{"repo-write": {Capabilities: []string{"repository_write"}, Targets: []string{"example-org/example-repo"}, Revoked: true}}, caps: write, written: true, wantErr: "no active repository_write grant"},
		{name: "no grant at all is refused", body: validBody(url), grants: nil, caps: write, written: true, wantErr: "no active repository_write grant"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, sk, changes := registrationFixture(t, tc.body, tc.grants, tc.caps, tc.written)
			pr, ok, err := skillRegisteredPR(cfg, sk, changes, "local", now)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got ok=%v err=%v", tc.wantErr, ok, err)
				}
				if ok {
					t.Fatal("a refused registration must never report ok")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if ok && (pr.URL != url || pr.HeadSHA != testSHA) {
				t.Errorf("got %+v", pr)
			}
		})
	}
}

// A registration's sha is normalised to lowercase before validation, so a skill
// that copies an uppercase sha is not refused for case alone.
func TestSkillRegisteredPRNormalisesSHA(t *testing.T) {
	t.Parallel()
	body := `{"url":"https://github.com/example-org/example-repo/pull/96","head_sha":"` + strings.ToUpper(testSHA) + `"}`
	cfg, sk, changes := registrationFixture(t, body, writeGrant("example-org/example-repo"), []string{"repository_write"}, true)
	pr, ok, err := skillRegisteredPR(cfg, sk, changes, "local", time.Now())
	if err != nil || !ok || pr.HeadSHA != testSHA {
		t.Fatalf("got pr=%+v ok=%v err=%v", pr, ok, err)
	}
}
