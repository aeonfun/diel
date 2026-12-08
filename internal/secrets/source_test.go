package secrets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/skill"
)

// A login a local run needs is met by the omp vault: the row says so and
// nothing fails locally, while the repo secret is still checked for Actions.
func TestRowsLoginMetByVault(t *testing.T) {
	isolateConfig(t)
	ws := t.TempDir()
	t.Setenv("ANTHROPIC_OAUTH_TOKEN", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	login := Item{Name: "ANTHROPIC_OAUTH_TOKEN", Secret: "CLAUDE_CODE_OAUTH_TOKEN", Kind: KindLogin, Local: true, Actions: true, Note: "anthropic"}
	items := []Item{login}
	if !LoginUnsetHere(ws, items) {
		t.Fatal("an unset local login should ask the vault")
	}
	rows := Rows(StatusInput{Items: items, Workspace: ws, Repo: "acme/inst", RepoNames: map[string]bool{}})
	if r := rows[0]; r.LocalState != "unset" || !Failing(rows) {
		t.Fatalf("no vault login: row = %+v", r)
	}
	rows = Rows(StatusInput{Items: items, Workspace: ws, Repo: "acme/inst", RepoNames: map[string]bool{}, LoggedIn: map[string]bool{"anthropic": true}})
	r := rows[0]
	if r.LocalState != "set (omp login)" || len(r.Problems) != 1 || !strings.HasPrefix(r.Problems[0], "missing on acme/inst") {
		t.Fatalf("vault login: row = %+v", r)
	}
	rows = Rows(StatusInput{Items: items, Workspace: ws, Repo: "acme/inst", RepoNames: map[string]bool{"CLAUDE_CODE_OAUTH_TOKEN": true}, LoggedIn: map[string]bool{"anthropic": true}})
	if Failing(rows) {
		t.Fatalf("vault login and repo secret set: %+v", rows[0])
	}
	t.Setenv("ANTHROPIC_OAUTH_TOKEN", "placeholder-durable")
	if LoginUnsetHere(ws, items) {
		t.Fatal("a durable token in the env needs no vault check")
	}
}

// A private engine source makes its token required; a public one drops it;
// an unknown answer keeps it advisory.
func TestApplySourceVisibility(t *testing.T) {
	cfg := testCfg(t, "[actions]\nsource_repo = \"acme/engine\"\n")
	list := []*skill.Skill{sk("scan", "actions", nil)}
	items := RequiredFor(cfg, list, "acme/inst", time.Now())
	it, ok := byName(items)[SourceToken]
	if !ok || !it.Optional || !strings.Contains(it.Note, "read engine source acme/engine") {
		t.Fatalf("source item = %+v", it)
	}
	if got := byName(ApplySourceVisibility(append([]Item(nil), items...), "acme/engine", false, false))[SourceToken]; !got.Optional {
		t.Fatal("an unknown visibility made the source token required")
	}
	if _, ok := byName(ApplySourceVisibility(append([]Item(nil), items...), "acme/engine", false, true))[SourceToken]; ok {
		t.Fatal("a public source still asks for a token")
	}
	got := byName(ApplySourceVisibility(append([]Item(nil), items...), "acme/engine", true, true))[SourceToken]
	if got.Optional || got.Note != "read private engine source acme/engine" {
		t.Fatalf("private source item = %+v", got)
	}
	if _, ok := byName(RequiredFor(cfg, list, "acme/engine", time.Now()))[SourceToken]; ok {
		t.Fatal("a source repo that is origin needs no token")
	}
}

func TestRepoPrivateAsksGH(t *testing.T) {
	fakeBin(t, "gh", `case "$2" in
  repos/acme/engine) echo true ;;
  repos/acme/open) echo false ;;
  *) exit 1 ;;
esac
`)
	ctx := context.Background()
	if p, k := RepoPrivate(ctx, "acme/engine"); !p || !k {
		t.Fatalf("private repo = %v, %v", p, k)
	}
	if p, k := RepoPrivate(ctx, "acme/open"); p || !k {
		t.Fatalf("public repo = %v, %v", p, k)
	}
	if _, k := RepoPrivate(ctx, "acme/gone"); k {
		t.Fatal("a gh error was taken as an answer")
	}
}

// CanReadRepo sends the token as a Bearer header and wants a 200.
func TestCanReadRepo(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		if r.Header.Get("Authorization") != "Bearer placeholder-good" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"private":true}`))
	}))
	t.Cleanup(srv.Close)
	orig := GitHubAPI
	GitHubAPI = srv.URL
	t.Cleanup(func() { GitHubAPI = orig })
	ctx := context.Background()
	if err := CanReadRepo(ctx, "placeholder-good", "acme/engine"); err != nil || path != "/repos/acme/engine" {
		t.Fatalf("good token: %v (path %q)", err, path)
	}
	err := CanReadRepo(ctx, "placeholder-bad", "acme/engine")
	if err == nil || !strings.Contains(err.Error(), "404") || strings.Contains(err.Error(), "placeholder") {
		t.Fatalf("bad token: %v", err)
	}
}
