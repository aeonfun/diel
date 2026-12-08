package runner

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
)

// commitScopeRepo is writeInstance in a real git repo with one commit, the
// scaffold's .aeon/ ignored. choose makes heartbeat a choose-best skill.
func commitScopeRepo(t *testing.T, choose bool) (string, *config.File) {
	t.Helper()
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	writeInstance(t, root)
	if choose {
		mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"), "name = \"heartbeat\"\nwrite_scope = \"own-memory\"\nfeedback_mode = \"choose-best\"\nchoose_dimension = \"tone\"\n")
	}
	mustWrite(t, filepath.Join(root, ".gitignore"), ".aeon/\n")
	runGit(t, root, "init", "-q")
	runGit(t, root, "config", "user.email", "test@users.noreply.github.com")
	runGit(t, root, "config", "user.name", "test")
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-q", "-m", "init")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return root, cfg
}

// committedSince lists every path the commits after base touched, sorted.
func committedSince(t *testing.T, root, base string) []string {
	t.Helper()
	seen := map[string]bool{}
	for _, ln := range strings.Split(runGit(t, root, "log", "--name-only", "--format=", base+"..HEAD"), "\n") {
		if ln = strings.TrimSpace(ln); ln != "" {
			seen[ln] = true
		}
	}
	var out []string
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func commitScopeDeps(git gitpub.Publisher) Deps {
	return Deps{
		OMP:    &fakeOMP{text: "HEARTBEAT_OK"},
		Git:    git,
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 9, 23, 8, 0, 0, 0, time.UTC) },
	}
}

// TestPublishLeavesOperatorStagedFile: a file the operator staged by hand
// before a run is neither in the run's publish commit nor in its follow-up
// event-sync commit, and it is still staged afterward. The publish commit used
// to commit the whole index, so the run swept it in and pushed it.
func TestPublishLeavesOperatorStagedFile(t *testing.T) {
	root, cfg := commitScopeRepo(t, false)
	mustWrite(t, filepath.Join(root, "notes.txt"), "operator draft\n")
	runGit(t, root, "add", "notes.txt")
	base := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))

	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, NoNotify: true}, commitScopeDeps(gitpub.Git{}))
	if err != nil {
		t.Fatal(err)
	}
	if rec.Publish != "published" {
		t.Fatalf("publish = %q, want published", rec.Publish)
	}
	got := committedSince(t, root, base)
	for _, p := range got {
		if p == "notes.txt" {
			t.Fatalf("the run's commits swept in the operator's staged notes.txt: %v", got)
		}
	}
	if !contains(got, "memory/events/"+rec.ID+".json") {
		t.Fatalf("the run's commits miss its own event file: %v", got)
	}
	if st := strings.TrimSpace(runGit(t, root, "status", "--porcelain")); st != "A  notes.txt" {
		t.Fatalf("status after the run = %q, want only the operator's staged notes.txt", st)
	}
}

// TestChooseCommitsOnlyThisRun: a /choose on one run commits that run's event,
// its own variants and result, and latest.md - not the uncommitted outputs a
// --no-git run of the same skill left in output/<skill>/. Committing the whole
// directory swept those in and pushed them. A later "neither" commits the
// removal of latest.md.
func TestChooseCommitsOnlyThisRun(t *testing.T) {
	root, cfg := commitScopeRepo(t, true)
	other, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, commitScopeDeps(noopGit{}))
	if err != nil {
		t.Fatal(err)
	}
	// A leftover score report from the other run, as a scored run would leave.
	mustWrite(t, filepath.Join(root, "output", "heartbeat", other.ID+".score.json"), "{}\n")
	mine, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, commitScopeDeps(noopGit{}))
	if err != nil {
		t.Fatal(err)
	}
	if other.Choice != "pending" || mine.Choice != "pending" {
		t.Fatalf("want two pending choose-best runs, got %q and %q", other.Choice, mine.Choice)
	}
	base := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
	if _, err := Choose(cfg, mine.ID, "a", gitpub.Git{}, false); err != nil {
		t.Fatal(err)
	}
	got := committedSince(t, root, base)
	want := []string{
		"memory/events/" + mine.ID + ".json",
		"output/heartbeat/" + mine.ID + "-a.md",
		"output/heartbeat/" + mine.ID + "-b.md",
		"output/heartbeat/" + mine.ID + ".md",
		"output/heartbeat/latest.md",
	}
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("choose committed:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, f := range []string{other.ID + "-a.md", other.ID + "-b.md", other.ID + ".md", other.ID + ".score.json"} {
		if _, err := os.Stat(filepath.Join(root, "output", "heartbeat", f)); err != nil {
			t.Fatalf("the other run's %s should stay on disk, uncommitted: %v", f, err)
		}
	}

	// Choose neither on the other run: latest.md is removed, and that removal
	// is committed alongside the other run's own files.
	base = strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
	if _, err := Choose(cfg, other.ID, "neither", gitpub.Git{}, false); err != nil {
		t.Fatal(err)
	}
	// The removed latest.md holds the same bytes as the other run's variant A
	// (the fake engine returns one text), so git would report a rename; list
	// the removal under its own name.
	status := runGit(t, root, "show", "--name-status", "--no-renames", "--format=", "HEAD")
	if !strings.Contains(status, "D\toutput/heartbeat/latest.md") {
		t.Fatalf("choose neither did not commit the latest.md removal:\n%s", status)
	}
	got = committedSince(t, root, base)
	if !contains(got, "output/heartbeat/"+other.ID+".score.json") || contains(got, "output/heartbeat/"+mine.ID+".md") {
		t.Fatalf("choose neither committed %v, want the other run's own files only", got)
	}
}
