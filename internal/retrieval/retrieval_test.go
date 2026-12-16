package retrieval

import (
	"os"
	"path/filepath"
	"testing"
)

// writeTree materializes name->content markdown files under a temp dir and returns
// the dir, so each test indexes a known corpus.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestSearchRanksMostRelevantFirst(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"memory/railway.md":  "# Railway billing\nRailway bills almost entirely on memory usage, CPU near zero.",
		"memory/neon.md":     "# Neon Postgres\nNeon is the app database and auto-pauses when idle.",
		"memory/langfuse.md": "# Langfuse\nTracing project acme on the us cloud host.",
	})
	idx, err := Index(dir)
	if err != nil {
		t.Fatal(err)
	}
	if idx.Len() != 3 {
		t.Fatalf("indexed %d docs, want 3", idx.Len())
	}
	hits := idx.Search("railway memory billing", 3)
	if len(hits) == 0 {
		t.Fatal("no hits for a query that clearly matches railway.md")
	}
	if got := filepath.Base(hits[0].Path); got != "railway.md" {
		t.Fatalf("top hit = %s, want railway.md (hits: %+v)", got, hits)
	}
	if hits[0].Snippet == "" {
		t.Error("top hit has an empty snippet")
	}
}

func TestSearchDropsNonMatches(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"a.md": "# Alpha\napples and oranges",
		"b.md": "# Beta\nbananas only",
	})
	idx, err := Index(dir)
	if err != nil {
		t.Fatal(err)
	}
	hits := idx.Search("apples", 10)
	if len(hits) != 1 {
		t.Fatalf("got %d hits, want exactly 1 (only a.md mentions apples)", len(hits))
	}
	if filepath.Base(hits[0].Path) != "a.md" {
		t.Fatalf("matched %s, want a.md", hits[0].Path)
	}
}

func TestTitleBoostOutranksBodyMention(t *testing.T) {
	// deploy.md is titled for the query; other.md merely mentions deploy once in a
	// long body. The title double-weight should float deploy.md to the top.
	dir := writeTree(t, map[string]string{
		"deploy.md": "# Deploy\nsteps to ship.",
		"other.md":  "# Notes\n" + longFiller() + " deploy " + longFiller(),
	})
	idx, err := Index(dir)
	if err != nil {
		t.Fatal(err)
	}
	hits := idx.Search("deploy", 2)
	if len(hits) == 0 || filepath.Base(hits[0].Path) != "deploy.md" {
		t.Fatalf("title-boost failed; hits=%+v", hits)
	}
}

func TestIndexSkipsMissingRootAndNonMarkdown(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"keep.md":        "# Keep\nfindable content here",
		"skip.txt":       "not markdown, should be ignored",
		".git/config.md": "# hidden\nunder a dotdir, must be skipped",
	})
	idx, err := Index(dir, filepath.Join(dir, "does-not-exist"))
	if err != nil {
		t.Fatalf("missing root should be skipped, not error: %v", err)
	}
	if idx.Len() != 1 {
		t.Fatalf("indexed %d docs, want 1 (only keep.md)", idx.Len())
	}
}

func TestSearchEmptyIndexAndEmptyQuery(t *testing.T) {
	empty := &Keyword{df: map[string]int{}}
	if got := empty.Search("anything", 5); got != nil {
		t.Fatalf("empty index returned %d hits, want none", len(got))
	}
	idx, _ := Index(writeTree(t, map[string]string{"a.md": "# A\ncontent"}))
	if got := idx.Search("   ", 5); got != nil {
		t.Fatalf("empty query returned %d hits, want none", len(got))
	}
}

func TestSingleFileRoot(t *testing.T) {
	dir := writeTree(t, map[string]string{"STRATEGY.md": "# Strategy\nnorth star is growth"})
	idx, err := Index(filepath.Join(dir, "STRATEGY.md"))
	if err != nil {
		t.Fatal(err)
	}
	if idx.Len() != 1 {
		t.Fatalf("single-file root indexed %d, want 1", idx.Len())
	}
	if hits := idx.Search("north star growth", 1); len(hits) != 1 {
		t.Fatalf("got %d hits, want 1", len(hits))
	}
}

func longFiller() string {
	s := ""
	for i := 0; i < 60; i++ {
		s += "lorem ipsum dolor sit amet consectetur "
	}
	return s
}
