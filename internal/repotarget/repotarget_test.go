package repotarget

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// Issue #334: repo-radar and vuln-scanner canonicalize every exact target
// before anything is fetched or cloned. One implementation now serves both
// skills (`diel tool repo-target`), so the feed and the scanner cannot
// drift apart on identity.

func run(args ...string) (string, string, int) {
	var stdout, stderr bytes.Buffer
	code := Main(args, &stdout, &stderr)
	return stdout.String(), stderr.String(), code
}

func TestCanonicalizes(t *testing.T) {
	cases := []struct {
		in   string
		want Target
	}{
		// GitHub keeps the bare owner/repo identity existing ledgers use.
		{"acme/GizMo", Target{Provider: "github", Host: "github.com", Path: "acme/GizMo", Key: "acme/GizMo", Slug: "acme-GizMo",
			WebURL: "https://github.com/acme/GizMo", CloneURL: "https://github.com/acme/GizMo.git", API: "repos/acme/GizMo"}},
		{"acme/GizMo.git", Target{Provider: "github", Key: "acme/GizMo", Slug: "acme-GizMo"}},
		{"https://github.com/acme/GizMo", Target{Provider: "github", Key: "acme/GizMo"}},
		{"https://www.github.com/acme/GizMo.git/", Target{Provider: "github", Key: "acme/GizMo"}},
		{"github.com/acme/GizMo", Target{Provider: "github", Key: "acme/GizMo"}},
		{"https://GitHub.com/example/cli", Target{Provider: "github", Host: "github.com", Key: "example/cli"}},
		// GitLab keeps its host in the key, with the full namespace path.
		{"https://gitlab.com/gitlab-org/gitlab-runner", Target{Provider: "gitlab", Host: "gitlab.com", Path: "gitlab-org/gitlab-runner",
			Key: "gitlab.com/gitlab-org/gitlab-runner", Slug: "gitlab.com-gitlab-org-gitlab-runner",
			WebURL: "https://gitlab.com/gitlab-org/gitlab-runner", CloneURL: "https://gitlab.com/gitlab-org/gitlab-runner.git",
			API: "https://gitlab.com/api/v4/projects/gitlab-org%2Fgitlab-runner"}},
		{"https://gitlab.com/gitlab-org/security-products/analyzers/semgrep.git", Target{Provider: "gitlab",
			Path: "gitlab-org/security-products/analyzers/semgrep", Key: "gitlab.com/gitlab-org/security-products/analyzers/semgrep",
			CloneURL: "https://gitlab.com/gitlab-org/security-products/analyzers/semgrep.git",
			API:      "https://gitlab.com/api/v4/projects/gitlab-org%2Fsecurity-products%2Fanalyzers%2Fsemgrep"}},
		{"https://gitlab.com/aeonfun/aeon/", Target{Provider: "gitlab", Key: "gitlab.com/aeonfun/aeon"}},
		{"gitlab.com/aeonfun/aeon", Target{Provider: "gitlab", Key: "gitlab.com/aeonfun/aeon"}},
		{"https://www.gitlab.com/aeonfun/aeon", Target{Provider: "gitlab", Host: "gitlab.com", Key: "gitlab.com/aeonfun/aeon"}},
	}
	for _, tc := range cases {
		out, errOut, code := run(tc.in)
		if code != 0 {
			t.Errorf("%q: exit %d, stderr %q", tc.in, code, errOut)
			continue
		}
		var got Target
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Errorf("%q: bad JSON %q: %v", tc.in, out, err)
			continue
		}
		check := func(field, want, have string) {
			if want != "" && want != have {
				t.Errorf("%q: %s = %q, want %q", tc.in, field, have, want)
			}
		}
		check("provider", tc.want.Provider, got.Provider)
		check("host", tc.want.Host, got.Host)
		check("path", tc.want.Path, got.Path)
		check("key", tc.want.Key, got.Key)
		check("slug", tc.want.Slug, got.Slug)
		check("web_url", tc.want.WebURL, got.WebURL)
		check("clone_url", tc.want.CloneURL, got.CloneURL)
		check("api", tc.want.API, got.API)
	}
}

func TestFailsClosed(t *testing.T) {
	cases := []struct{ in, reason string }{
		{"https://gitlab.com.evil.example/a/b", "unsupported host"},
		{"https://evilgitlab.com/a/b", "unsupported host"},
		{"https://gitlab.co/a/b", "unsupported host"},
		{"https://evil.example/gitlab.com/a/b", "unsupported host"},
		{"https://gitlab.com@evil.example/a/b", "userinfo"},
		{"https://user@gitlab.com/a/b", "userinfo"},
		{"https://gitlab.com:443/a/b", "ports"},
		{"git@gitlab.com:a/b.git", "userinfo"},
		{"http://gitlab.com/a/b", "only https"},
		{"ssh://gitlab.com/a/b", "only https"},
		{"https://gitlab.example.org/group/project", "unsupported host"},
		{"https://bitbucket.org/a/b", "unsupported host"},
		{"https://gitlab.com/solo", "group[/subgroup...]/project"},
		{"https://gitlab.com/a/b/-/tree/main", "page URL"},
		{"https://gitlab.com/a/../b", "invalid GitLab path segment"},
		{"https://github.com/a/b/tree/main", "exactly owner/repo"},
		{"https://github.com/a/b?tab=readme", "query or fragment"},
		{"https://gitlab.com/a//b", "empty path segment"},
		{"owner/..", "invalid GitHub repository name"},
		{"-bad/repo", "invalid GitHub owner"},
		{"acme", "not a repository"},
		{"", "empty target"},
	}
	if len(cases) != 22 {
		t.Fatalf("%d reject cases, want the 22 from #334", len(cases))
	}
	for _, tc := range cases {
		out, errOut, code := run(tc.in)
		if code != 2 || out != "" {
			t.Errorf("%q: exit %d stdout %q, want exit 2 and no output", tc.in, code, out)
			continue
		}
		if !strings.Contains(errOut, tc.reason) {
			t.Errorf("%q: stderr %q does not name %q", tc.in, errOut, tc.reason)
		}
	}
}

// One bad token rejects the whole list, so a mixed exact list can never fall
// back to scanning only the tokens that happened to parse.
func TestRejectsWholeListOnOneBadToken(t *testing.T) {
	out, errOut, code := run("acme/GizMo", "https://gitlab.com/gitlab-org/gitlab-runner", "https://gitlab.com.evil.example/a/b")
	if code != 2 || out != "" {
		t.Fatalf("exit %d stdout %q, want exit 2 and no output", code, out)
	}
	if !strings.Contains(errOut, "gitlab.com.evil.example") {
		t.Fatalf("stderr %q does not name the rejected token", errOut)
	}
	out, _, code = run("acme/GizMo", "https://gitlab.com/gitlab-org/gitlab-runner")
	if code != 0 || strings.Count(out, "\n") != 2 {
		t.Fatalf("exit %d stdout %q, want two JSON lines", code, out)
	}
}

// A GitLab target survives the repo-radar feed into vuln-scanner selection:
// the feed line repo-radar writes from the helper's key and web_url parses
// back to the same GitLab identity, never a GitHub one.
func TestGitLabTargetRoundTripsThroughFeed(t *testing.T) {
	for _, in := range []string{
		"https://gitlab.com/gitlab-org/gitlab-runner",
		"https://gitlab.com/gitlab-org/security-products/analyzers/semgrep.git",
		"acme/GizMo",
	} {
		out, errOut, code := run(in) // repo-radar
		if code != 0 {
			t.Fatalf("%q: exit %d %s", in, code, errOut)
		}
		var fed Target
		if err := json.Unmarshal([]byte(out), &fed); err != nil {
			t.Fatal(err)
		}
		line := "[" + fed.Key + "](" + fed.WebURL + ")"
		url := line[strings.Index(line, "](")+2 : len(line)-1]
		out, errOut, code = run(url) // vuln-scanner
		if code != 0 {
			t.Fatalf("%q: exit %d %s", url, code, errOut)
		}
		var picked Target
		if err := json.Unmarshal([]byte(out), &picked); err != nil {
			t.Fatal(err)
		}
		if picked != fed {
			t.Errorf("feed line %s selected %+v, want %+v", line, picked, fed)
		}
	}
}

// The output lines keep the shape the Python helper printed
// (json.dumps(sort_keys=True)), and rejections quote the token as repr() did.
func TestOutputContract(t *testing.T) {
	out, _, code := run("acme/GizMo")
	want := `{"api": "repos/acme/GizMo", "clone_url": "https://github.com/acme/GizMo.git", "host": "github.com", "key": "acme/GizMo", "path": "acme/GizMo", "provider": "github", "slug": "acme-GizMo", "web_url": "https://github.com/acme/GizMo"}` + "\n"
	if code != 0 || out != want {
		t.Fatalf("exit %d stdout %q, want %q", code, out, want)
	}
	_, errOut, code := run("it's/x", "https://gitlab.co/a/b")
	wantErr := "unsupported target \"it's/x\": invalid GitHub owner \"it's\"\n" +
		"unsupported target 'https://gitlab.co/a/b': unsupported host 'gitlab.co' (supported: github.com, gitlab.com)\n"
	if code != 2 || errOut != wantErr {
		t.Fatalf("exit %d stderr %q, want %q", code, errOut, wantErr)
	}
	if _, errOut, code := run(); code != 2 || !strings.HasPrefix(errOut, "usage: diel tool repo-target") {
		t.Fatalf("no args: exit %d stderr %q", code, errOut)
	}
}

// --deny is the enforcement point for an instance that must never scan its
// own working repository (or any other named one), regardless of what a feed
// or an operator-supplied var selects.
func TestDenyList(t *testing.T) {
	// Denied in its bare form, rejected whatever accepted form the target itself takes.
	for _, in := range []string{"aeonfun/aeon", "github.com/aeonfun/aeon", "https://github.com/aeonfun/aeon.git"} {
		out, errOut, code := run("--deny", "aeonfun/aeon", in)
		if code != 2 || out != "" {
			t.Errorf("%q: exit %d stdout %q, want exit 2 and no output", in, code, out)
			continue
		}
		if !strings.Contains(errOut, "aeonfun/aeon is on the --deny list") {
			t.Errorf("%q: stderr %q does not name the denied key", in, errOut)
		}
	}
	// Owner/repo case does not dodge the list: GitHub resolves it case-insensitively.
	for _, args := range [][]string{{"--deny", "aeonfun/aeon", "AeonFun/Aeon"}, {"--deny", "AEONFUN/AEON", "aeonfun/aeon"}} {
		if out, _, code := run(args...); code != 2 || out != "" {
			t.Errorf("%q: exit %d stdout %q, want exit 2 and no output", args, code, out)
		}
	}
	// A denied token still rejects the whole list, same as an invalid one.
	out, errOut, code := run("--deny", "aeonfun/aeon", "acme/GizMo", "aeonfun/aeon")
	if code != 2 || out != "" {
		t.Fatalf("exit %d stdout %q, want exit 2 and no output", code, out)
	}
	if !strings.Contains(errOut, "aeonfun/aeon is on the --deny list") {
		t.Fatalf("stderr %q does not name the denied token", errOut)
	}
	// An unrelated target is unaffected.
	out, _, code = run("--deny", "aeonfun/aeon", "acme/GizMo")
	if code != 0 || !strings.Contains(out, `"key": "acme/GizMo"`) {
		t.Fatalf("exit %d stdout %q, want acme/GizMo through clean", code, out)
	}
	// An invalid --deny value fails closed too, rather than being silently ignored.
	if _, errOut, code := run("--deny", "not a repo", "acme/GizMo"); code != 2 || !strings.Contains(errOut, "invalid --deny target") {
		t.Fatalf("invalid --deny value: exit %d stderr %q", code, errOut)
	}
	// --deny with no value is a usage error, not silently dropped.
	if _, errOut, code := run("acme/GizMo", "--deny"); code != 2 || !strings.Contains(errOut, "--deny needs a value") {
		t.Fatalf("--deny with no value: exit %d stderr %q", code, errOut)
	}
	// Multiple --deny entries all apply.
	if _, errOut, code := run("--deny", "aeonfun/aeon", "--deny", "acme/GizMo", "acme/GizMo"); code != 2 || !strings.Contains(errOut, "acme/GizMo is on the --deny list") {
		t.Fatalf("second --deny: exit %d stderr %q", code, errOut)
	}
}
