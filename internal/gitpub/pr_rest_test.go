package gitpub

import "testing"

func TestSlugFromRemote(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"https://github.com/aeonfun/aeon-next.git": "aeonfun/aeon-next",
		"https://github.com/aeonfun/aeon-next":     "aeonfun/aeon-next",
		"git@github.com:aeonfun/aeon-next.git":     "aeonfun/aeon-next",
		"https://ghe.example.com/org/repo.git":     "org/repo",
		"http://127.0.0.1:41000/admin/aeon":        "admin/aeon",
		"git@ghe.example.com:team/tool":            "team/tool",
		"":                                         "",
		"not-a-url":                                "",
	}
	for in, want := range cases {
		if got := slugFromRemote(in); got != want {
			t.Errorf("slugFromRemote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGithubAPIBase(t *testing.T) {
	cases := map[string]string{
		"":                               "",
		"https://api.github.com":         "", // github.com Actions default: keep the gh path
		"https://api.github.com/":        "",
		"http://api.github.com":          "",
		"https://ghe.example.com/api/v3": "https://ghe.example.com/api/v3",
		"http://127.0.0.1:41000":         "http://127.0.0.1:41000",
		"http://127.0.0.1:41000/":        "http://127.0.0.1:41000",
	}
	for in, want := range cases {
		t.Setenv("GITHUB_API_URL", in)
		if got := githubAPIBase(); got != want {
			t.Errorf("githubAPIBase() with GITHUB_API_URL=%q = %q, want %q", in, got, want)
		}
	}
}

func TestGithubTokenPrecedence(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_GLOBAL", "gg")
	if got := githubToken(); got != "gg" {
		t.Fatalf("token = %q, want gg (fallback to GH_GLOBAL)", got)
	}
	t.Setenv("GITHUB_TOKEN", "gt")
	if got := githubToken(); got != "gt" {
		t.Fatalf("token = %q, want gt (GITHUB_TOKEN over GH_GLOBAL)", got)
	}
	t.Setenv("GH_TOKEN", "primary")
	if got := githubToken(); got != "primary" {
		t.Fatalf("token = %q, want primary (GH_TOKEN wins)", got)
	}
}
