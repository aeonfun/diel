package gitpub

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParsePRURL(t *testing.T) {
	t.Setenv("GITHUB_API_URL", "") // no override: derive from host.
	cases := []struct {
		url        string
		wantSlug   string
		wantNumber int
		wantBase   string
	}{
		{"https://github.com/aeonfun/aeon/pull/905", "aeonfun/aeon", 905, "https://api.github.com"},
		{"https://ghe.corp/org/repo/pull/12", "org/repo", 12, "https://ghe.corp/api/v3"},
	}
	for _, c := range cases {
		got, err := parsePRURL(c.url)
		if err != nil {
			t.Fatalf("%s: %v", c.url, err)
		}
		if got.slug != c.wantSlug || got.number != c.wantNumber || got.base != c.wantBase {
			t.Fatalf("%s -> %+v, want slug=%s n=%d base=%s", c.url, got, c.wantSlug, c.wantNumber, c.wantBase)
		}
	}
	for _, bad := range []string{"https://github.com/o/r/issues/1", "not a url", "https://github.com/o/r/pull/x"} {
		if _, err := parsePRURL(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestParsePRURLRespectsAPIOverride(t *testing.T) {
	t.Setenv("GITHUB_API_URL", "http://127.0.0.1:41000")
	got, err := parsePRURL("https://github.com/o/r/pull/1")
	if err != nil {
		t.Fatal(err)
	}
	if got.base != "http://127.0.0.1:41000" {
		t.Fatalf("override base not used: %s", got.base)
	}
}

func TestMergePRMethodPayload(t *testing.T) {
	var gotBody, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		_, _ = w.Write([]byte(`{"merged":true,"sha":"abc"}`))
	}))
	defer srv.Close()
	t.Setenv("GITHUB_API_URL", srv.URL) // route REST at the fake server
	t.Setenv("GH_TOKEN", "t")

	// An explicit method rides through.
	sha, err := Git{}.MergePR("/ws", "https://github.com/o/r/pull/12", "rebase", "")
	if err != nil || sha != "abc" {
		t.Fatalf("merge: sha=%q err=%v", sha, err)
	}
	if !strings.Contains(gotBody, `"merge_method":"rebase"`) {
		t.Fatalf("method not in payload: %s", gotBody)
	}
	if !strings.HasSuffix(gotPath, "/repos/o/r/pulls/12/merge") {
		t.Fatalf("path = %s", gotPath)
	}
	// An empty/unknown method falls back to squash.
	if _, err := (Git{}).MergePR("/ws", "https://github.com/o/r/pull/12", "bogus", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotBody, `"merge_method":"squash"`) {
		t.Fatalf("unknown method should fall back to squash: %s", gotBody)
	}
}

func TestMergePRPinsHead(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		_, _ = w.Write([]byte(`{"merged":true,"sha":"abc"}`))
	}))
	defer srv.Close()
	t.Setenv("GITHUB_API_URL", srv.URL)
	t.Setenv("GH_TOKEN", "t")

	head := "447ef8c5268af42f04dca4a4b890522f180c779a"
	if _, err := (Git{}).MergePR("/ws", "https://github.com/o/r/pull/12", "squash", head); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotBody, `"sha":"`+head+`"`) {
		t.Fatalf("head sha not pinned in payload: %s", gotBody)
	}
	if _, err := (Git{}).MergePR("/ws", "https://github.com/o/r/pull/12", "squash", ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(gotBody, `"sha"`) {
		t.Fatalf("an unpinned merge must not send a sha: %s", gotBody)
	}
}

// TestDeleteBranchOnlyAtTheReviewedHead: the proposal branch is deleted only
// while its head is still the reviewed sha; a moved branch is left in place
// with an error, and a branch already gone is not an error.
func TestDeleteBranchOnlyAtTheReviewedHead(t *testing.T) {
	const head = "447ef8c5268af42f04dca4a4b890522f180c779a"
	var remote string // the branch head the fake server reports, "" = gone
	var deletes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/git/ref/heads/diel/evolve-run_x":
			if remote == "" {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(`{"ref":"refs/heads/diel/evolve-run_x","object":{"sha":"` + remote + `"}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/o/r/git/refs/heads/diel/evolve-run_x":
			deletes = append(deletes, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)
		}
	}))
	defer srv.Close()
	t.Setenv("GITHUB_API_URL", srv.URL)
	t.Setenv("GH_TOKEN", "t")
	pr := "https://github.com/o/r/pull/12"

	remote = head
	if ok, err := (Git{}).DeleteBranch("/ws", pr, "diel/evolve-run_x", head); !ok || err != nil || len(deletes) != 1 {
		t.Fatalf("at the reviewed head: ok=%v err=%v deletes=%d", ok, err, len(deletes))
	}
	remote = "1111111111111111111111111111111111111111"
	if ok, err := (Git{}).DeleteBranch("/ws", pr, "diel/evolve-run_x", head); ok || err == nil || !strings.Contains(err.Error(), "moved") || len(deletes) != 1 {
		t.Fatalf("a moved branch must be left in place: ok=%v err=%v deletes=%d", ok, err, len(deletes))
	}
	remote = ""
	if ok, err := (Git{}).DeleteBranch("/ws", pr, "diel/evolve-run_x", head); ok || err != nil {
		t.Fatalf("a branch already gone: ok=%v err=%v", ok, err)
	}
	if _, err := (Git{}).DeleteBranch("/ws", pr, "diel/evolve-run_x", ""); err == nil {
		t.Fatal("no reviewed head must refuse")
	}
}

func TestInspectPRReadsHeadAndBase(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/o/r/pulls/7" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"state":"open","merged":false,"head":{"ref":"diel/evolve-x","sha":"ABC","repo":{"full_name":"o/r"}},"base":{"ref":"main","sha":"d","repo":{"full_name":"o/r"}}}`))
	}))
	defer srv.Close()
	t.Setenv("GITHUB_API_URL", srv.URL)
	t.Setenv("GH_TOKEN", "t")
	got, err := Git{}.InspectPR("", "https://github.com/o/r/pull/7")
	if err != nil {
		t.Fatal(err)
	}
	want := PRInfo{State: "open", HeadRef: "diel/evolve-x", HeadRepo: "o/r", HeadSHA: "abc", BaseRef: "main", BaseRepo: "o/r"}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
