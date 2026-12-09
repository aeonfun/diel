package update

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/merge3"
	"github.com/aeonfun/aeon-next/internal/pack"
	"github.com/aeonfun/aeon-next/internal/scaffold"
	"github.com/aeonfun/aeon-next/internal/secrets"
	"github.com/aeonfun/aeon-next/internal/setup"
)

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// fixture is a workspace on an older engine "v0.1.0" whose templates differ
// from this build's (the update target "v0.2.0"), with a local edit or two,
// plus a git source repo the update can fetch v0.1.0's templates from.
type fixture struct {
	ws, srcRoot string
	newOf       map[string][]byte // this build's managed files
}

// Template edits that make v0.1.0 (the base) differ from this build.
const (
	heartbeat = "skills/heartbeat/SKILL.md" // upstream changed it, operator did not
	agents    = "AGENTS.md"                 // both changed it, apart: merges
	digest    = "skills/digest/SKILL.md"    // both changed line 1: conflict
	flush     = "skills/memory-flush/SKILL.md"
	oldFile   = "skills/heartbeat/old.md" // only in v0.1.0: removed
	newFile   = "scripts/README.md"       // only in v0.2.0: added
	newSkill  = "skills/proof"            // a built-in skill new in v0.2.0
	launcher  = "aeon"                    // both change line 2 in conflict mode
)

func newFixture(t *testing.T, conflict bool) fixture {
	t.Helper()
	t.Setenv("AEON_SOURCE_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_GLOBAL", "")
	t.Setenv("GITHUB_ACTIONS", "true") // no gh login lookup
	// No global git config, as on a CI runner: identity comes from env.
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
	base := t.TempDir()
	t.Setenv("AEON_GIT_BASE", "file://"+base)

	// The source repo at v0.1.0: this build's templates with the edits above.
	src := filepath.Join(base, "o", "r.git")
	tdir := filepath.Join(src, filepath.FromSlash(scaffold.TemplatesDir))
	if err := os.CopyFS(tdir, scaffold.Templates()); err != nil {
		t.Fatal(err)
	}
	newBody := func(rel string) string {
		b, err := fs.ReadFile(scaffold.Templates(), rel)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	write(t, filepath.Join(tdir, heartbeat), "OLD FIRST LINE\n"+newBody(heartbeat))
	agentsLines := strings.SplitN(newBody(agents), "\n", 2)
	write(t, filepath.Join(tdir, agents), "# Old title\n"+agentsLines[1])
	digestLines := strings.SplitN(newBody(digest), "\n", 2)
	write(t, filepath.Join(tdir, digest), "BASE LINE\n"+digestLines[1])
	write(t, filepath.Join(tdir, oldFile), "gone in v0.2.0\n")
	if err := os.Remove(filepath.Join(tdir, newFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(tdir, newSkill)); err != nil {
		t.Fatal(err)
	}
	ln := strings.SplitN(newBody(launcher), "\n", 3)
	write(t, filepath.Join(tdir, launcher), ln[0]+"\n# BASE LAUNCHER LINE\n"+ln[2])
	gitT(t, src, "init", "-q", "-b", "main")
	gitT(t, src, "add", "-A")
	gitT(t, src, "commit", "-qm", "v0.1.0")
	gitT(t, src, "tag", "v0.1.0")

	// The workspace, as v0.1.0 would have written it.
	ws := t.TempDir()
	gitT(t, ws, "init", "-q", "-b", "main")
	if err := scaffold.MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	baseFiles, err := scaffold.ManagedFrom(os.DirFS(tdir), ws)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(ws, newFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(ws, newSkill)); err != nil {
		t.Fatal(err)
	}
	lock := Lock{Version: "v0.1.0", Repo: "o/r", Files: map[string]string{}}
	for _, f := range baseFiles {
		write(t, filepath.Join(ws, filepath.FromSlash(f.Path)), string(f.Content))
		lock.Files[f.Path] = merge3.Hash(f.Content)
	}
	if err := os.Chmod(filepath.Join(ws, "aeon"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteLock(ws, lock); err != nil {
		t.Fatal(err)
	}
	cfg := read(t, filepath.Join(ws, "aeon.toml"))
	cfg = strings.Replace(cfg, "source_repo = \"\"\nsource_ref = \"\"", "source_repo = \"o/r\"\nsource_ref = \"v0.1.0\"", 1)
	write(t, filepath.Join(ws, "aeon.toml"), cfg)
	// Operator edits.
	write(t, filepath.Join(ws, agents), read(t, filepath.Join(ws, agents))+"\nMy own note.\n")
	write(t, filepath.Join(ws, flush), read(t, filepath.Join(ws, flush))+"\nMy flush tweak.\n")
	if conflict {
		d := strings.SplitN(read(t, filepath.Join(ws, digest)), "\n", 2)
		write(t, filepath.Join(ws, digest), "MY LINE\n"+d[1])
		l := strings.SplitN(read(t, filepath.Join(ws, launcher)), "\n", 3)
		write(t, filepath.Join(ws, launcher), l[0]+"\n# MY LAUNCHER LINE\n"+l[2])
		if err := os.Chmod(filepath.Join(ws, launcher), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitT(t, ws, "add", "-A")
	gitT(t, ws, "commit", "-qm", "workspace at v0.1.0")

	newFiles, err := scaffold.Managed(ws)
	if err != nil {
		t.Fatal(err)
	}
	f := fixture{ws: ws, srcRoot: src, newOf: map[string][]byte{}}
	for _, m := range newFiles {
		f.newOf[m.Path] = m.Content
	}
	return f
}

func (f fixture) opts(mode string) ApplyOptions {
	return ApplyOptions{WS: f.ws, From: "v0.1.0", To: "v0.2.0", Repo: "o/r", Channel: "stable", Mode: mode, NoPacks: true}
}

func actions(rep Report) map[string]merge3.Action {
	m := map[string]merge3.Action{}
	for _, c := range rep.Files {
		m[c.Path] = c.Action
	}
	return m
}

func TestApplyHereMergesCommitsAndPins(t *testing.T) {
	f := newFixture(t, false)
	rep, err := Apply(context.Background(), f.opts(ModeHere))
	if err != nil {
		t.Fatal(err)
	}
	got := actions(rep)
	want := map[string]merge3.Action{heartbeat: merge3.Update, agents: merge3.Merged, flush: merge3.Keep, oldFile: merge3.Remove, newFile: merge3.Add, digest: merge3.Update}
	for p, a := range want {
		if got[p] != a {
			t.Errorf("%s: %s, want %s (all: %v)", p, got[p], a, got)
		}
	}
	if !rep.Committed || rep.Pending {
		t.Fatalf("committed %v pending %v", rep.Committed, rep.Pending)
	}
	if read(t, filepath.Join(f.ws, heartbeat)) != string(f.newOf[heartbeat]) {
		t.Error("untouched file was not replaced")
	}
	a := read(t, filepath.Join(f.ws, agents))
	if !strings.HasPrefix(a, "# Aeon Next") || !strings.Contains(a, "My own note.") {
		t.Errorf("merge lost a side:\n%s", a)
	}
	if !strings.Contains(read(t, filepath.Join(f.ws, flush)), "My flush tweak.") {
		t.Error("operator edit lost")
	}
	if _, err := os.Stat(filepath.Join(f.ws, oldFile)); !os.IsNotExist(err) {
		t.Error("file dropped upstream is still there")
	}
	if !strings.Contains(read(t, filepath.Join(f.ws, "aeon.toml")), `source_ref = "v0.2.0"`) {
		t.Error("pin did not move")
	}
	if pin, _, _ := setup.WorkflowEnginePin(f.ws); pin != "o/r@v0.2.0" {
		t.Errorf("workflow engine pin = %q, want o/r@v0.2.0", pin)
	}
	l, _, _ := ReadLock(f.ws)
	if l.Version != "v0.2.0" || l.Files[heartbeat] != merge3.Hash(f.newOf[heartbeat]) {
		t.Errorf("lock not moved: %s", l.Version)
	}
	if msg := gitT(t, f.ws, "log", "-1", "--format=%s"); msg != UpdateCommitPrefix+"v0.2.0" {
		t.Errorf("commit %q", msg)
	}
	if st := gitT(t, f.ws, "status", "--porcelain"); st != "" {
		t.Errorf("tree not clean after the update:\n%s", st)
	}

	// Rollback reverts the commit: the pin, the lock and the files come back.
	if _, err := Rollback(f.ws, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, filepath.Join(f.ws, "aeon.toml")), `source_ref = "v0.1.0"`) {
		t.Error("rollback did not restore the pin")
	}
	if l, _, _ := ReadLock(f.ws); l.Version != "v0.1.0" {
		t.Errorf("rollback lock %s", l.Version)
	}
	if strings.Contains(read(t, filepath.Join(f.ws, agents)), "# Aeon Next") {
		t.Error("rollback left the merged file")
	}
}

func TestApplyHereStopsOnConflictAndContinues(t *testing.T) {
	f := newFixture(t, true)
	rep, err := Apply(context.Background(), f.opts(ModeHere))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Pending || rep.Committed || len(rep.Conflicts) != 1 || rep.Conflicts[0] != digest {
		t.Fatalf("pending %v committed %v conflicts %v", rep.Pending, rep.Committed, rep.Conflicts)
	}
	body := read(t, filepath.Join(f.ws, digest))
	if !merge3.HasMarkers([]byte(body)) || !strings.Contains(body, "MY LINE") {
		t.Fatalf("conflict file:\n%s", body)
	}
	// The launcher must stay runnable: never conflict markers in it.
	if l := read(t, filepath.Join(f.ws, launcher)); l != string(f.newOf[launcher]) || !strings.Contains(strings.Join(rep.Notes, "\n"), "aeon: you and the new version both changed it") {
		t.Fatalf("launcher conflict not resolved to the new version (notes %v)", rep.Notes)
	}
	if _, err := Continue(context.Background(), f.ws, GitHub{}, io.Discard); err == nil {
		t.Fatal("continue with markers left must refuse")
	}
	write(t, filepath.Join(f.ws, digest), strings.Replace(string(f.newOf[digest]), "\n", "\nMY LINE\n", 1))
	rep, err = Continue(context.Background(), f.ws, GitHub{}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Committed {
		t.Fatal("continue did not commit")
	}
	if _, ok := LoadPending(f.ws); ok {
		t.Fatal("pending record left")
	}
	if st := gitT(t, f.ws, "status", "--porcelain"); st != "" {
		t.Errorf("tree not clean:\n%s", st)
	}
}

func TestApplyAbortPutsFilesBack(t *testing.T) {
	f := newFixture(t, true)
	before := read(t, filepath.Join(f.ws, digest))
	if _, err := Apply(context.Background(), f.opts(ModeHere)); err != nil {
		t.Fatal(err)
	}
	if err := Abort(f.ws); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(f.ws, digest)) != before {
		t.Fatal("abort left the conflict file")
	}
	if st := gitT(t, f.ws, "status", "--porcelain"); st != "" {
		t.Errorf("tree not clean after abort:\n%s", st)
	}
}

func TestApplyPRLeavesCheckoutAlone(t *testing.T) {
	f := newFixture(t, true)
	head := gitT(t, f.ws, "rev-parse", "HEAD")
	rep, err := Apply(context.Background(), f.opts(ModePR))
	if err != nil {
		t.Fatal(err)
	}
	if rep.PR != "local:aeon/update-v0.2.0" {
		t.Fatalf("pr %q", rep.PR)
	}
	if gitT(t, f.ws, "rev-parse", "HEAD") != head {
		t.Fatal("the checkout moved")
	}
	if st := gitT(t, f.ws, "status", "--porcelain"); st != "" {
		t.Fatalf("checkout not put back:\n%s", st)
	}
	branchCfg := gitT(t, f.ws, "show", "aeon/update-v0.2.0:aeon.toml")
	if !strings.Contains(branchCfg, `source_ref = "v0.2.0"`) {
		t.Fatal("branch does not carry the pin")
	}
	if !merge3.HasMarkers([]byte(gitT(t, f.ws, "show", "aeon/update-v0.2.0:"+digest))) {
		t.Fatal("branch does not carry the conflict for the operator")
	}
	if _, err := os.Stat(filepath.Join(f.ws, oldFile)); err != nil {
		t.Fatal("primary checkout lost a file the PR removes")
	}
	if _, err := os.Stat(filepath.Join(f.ws, newSkill)); !os.IsNotExist(err) {
		t.Fatal("restoring the checkout left the new skill's directory behind")
	}
	gitT(t, f.ws, "show", "aeon/update-v0.2.0:"+newSkill+"/SKILL.md") // the branch carries it
}

func TestApplyFailedCheckChangesNothing(t *testing.T) {
	f := newFixture(t, false)
	checkHook = func(string) error { return errors.New("boom") }
	t.Cleanup(func() { checkHook = nil })
	_, err := Apply(context.Background(), f.opts(ModeHere))
	if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("err = %v", err)
	}
	if st := gitT(t, f.ws, "status", "--porcelain"); st != "" {
		t.Fatalf("a failed update left changes:\n%s", st)
	}
}

func TestApplyRefusesDirtyFiles(t *testing.T) {
	f := newFixture(t, false)
	write(t, filepath.Join(f.ws, heartbeat), "uncommitted\n")
	if _, err := Apply(context.Background(), f.opts(ModeHere)); err == nil || !strings.Contains(err.Error(), "commit or stash") {
		t.Fatalf("err = %v", err)
	}
}

// A workspace from before aeon.lock existed: the base comes from the
// version it runs, fetched from source.
func TestApplyWithoutLockUsesFetchedBase(t *testing.T) {
	f := newFixture(t, false)
	gitT(t, f.ws, "rm", "-q", LockFile)
	gitT(t, f.ws, "commit", "-qm", "no lock")
	rep, err := Apply(context.Background(), f.opts(ModeHere))
	if err != nil {
		t.Fatal(err)
	}
	// The guessed base counts only for files that still match it: the
	// untouched one updates, the edited ones go to the operator.
	got := actions(rep)
	if got[heartbeat] != merge3.Update || got[agents] != merge3.Conflict || got[flush] != merge3.Conflict || got[newFile] != merge3.Add {
		t.Fatalf("actions %v", got)
	}
}

func TestApplyDryRunWritesNothing(t *testing.T) {
	f := newFixture(t, true)
	o := f.opts(ModeHere)
	o.DryRun = true
	rep, err := Apply(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Conflicts) != 1 {
		t.Fatalf("dry run report %+v", rep)
	}
	if st := gitT(t, f.ws, "status", "--porcelain"); st != "" {
		t.Fatalf("dry run wrote:\n%s", st)
	}
}

// A workspace in a repo subdirectory: the workflow above it is part of the
// update commit, and nothing is left staged.
func TestApplyHereCommitsWorkflowAboveSubdirWorkspace(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
	root := t.TempDir()
	gitT(t, root, "init", "-q", "-b", "main")
	ws := filepath.Join(root, "agent")
	if err := scaffold.MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	files, err := scaffold.Managed(ws)
	if err != nil {
		t.Fatal(err)
	}
	const wf = "../.github/workflows/aeon.yml"
	lock := Lock{Version: "v0.1.0", Repo: "o/r", Files: map[string]string{}}
	for _, f := range files {
		lock.Files[f.Path] = merge3.Hash(f.Content)
	}
	write(t, filepath.Join(ws, filepath.FromSlash(wf)), "name: old\n")
	lock.Files[wf] = merge3.Hash([]byte("name: old\n"))
	if err := WriteLock(ws, lock); err != nil {
		t.Fatal(err)
	}
	gitT(t, root, "add", "-A")
	gitT(t, root, "commit", "-qm", "init")
	rep, err := Apply(context.Background(), ApplyOptions{WS: ws, From: "v0.1.0", To: "v0.2.0", Repo: "o/r", Mode: ModeHere, NoPacks: true})
	if err != nil {
		t.Fatal(err)
	}
	if actions(rep)[wf] != merge3.Update || !rep.Committed {
		t.Fatalf("report %+v", rep)
	}
	if st := gitT(t, root, "status", "--porcelain"); st != "" {
		t.Fatalf("left behind:\n%s", st)
	}
	if !strings.Contains(gitT(t, root, "show", "--stat", "HEAD"), ".github/workflows/aeon.yml") {
		t.Fatal("the update commit does not carry the workflow")
	}
}

// An update re-syncs the workflow's skill-secrets block and outbound mode
// the way `aeon secrets workflow` does: a stale outbound key in the Run
// skill block (outbound is off) is dropped, so `secrets workflow --check`
// passes right after.
func TestApplySyncsWorkflowSecrets(t *testing.T) {
	f := newFixture(t, false)
	const wfRel = ".github/workflows/aeon.yml"
	p := filepath.Join(f.ws, filepath.FromSlash(wfRel))
	wf := read(t, p)
	stale := strings.Replace(wf, secrets.BlockBegin+"\n", secrets.BlockBegin+"\n          GH_GLOBAL: ${{ secrets.GH_GLOBAL }}\n", 1)
	if stale == wf {
		t.Fatal("the template has no skill-secrets block")
	}
	write(t, p, stale)
	gitT(t, f.ws, "commit", "-qam", "a stale block")
	if _, err := Apply(context.Background(), f.opts(ModeHere)); err != nil {
		t.Fatal(err)
	}
	w := secrets.ParseWorkflow([]byte(read(t, p)))
	if _, ok := w.Steps[secrets.RunStep]["GH_GLOBAL"]; ok {
		t.Fatal("the update kept GH_GLOBAL in the Run skill step under outbound off")
	}
	cfg, err := config.Load(filepath.Join(f.ws, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	items, err := secrets.Required(cfg, f.ws)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, changed, err := secrets.Sync([]byte(read(t, p)), cfg, items); err != nil || changed {
		t.Fatalf("the workflow is still stale after the update (changed %v, %v)", changed, err)
	}
	if st := gitT(t, f.ws, "status", "--porcelain"); st != "" {
		t.Fatalf("the sync was not committed with the update:\n%s", st)
	}
}

// A skill run can push aeon.toml but not the workflow. While [actions] names
// an engine the workflow does not pin, update fetches, builds and runs
// nothing from it (the update step holds a token that can push workflows).
func TestApplyRefusesAnEngineTheWorkflowDoesNotPin(t *testing.T) {
	f := newFixture(t, false)
	if _, err := setup.SyncEnginePin(f.ws, "o/r@v0.1.0"); err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(read(t, filepath.Join(f.ws, "aeon.toml")), `source_repo = "o/r"`, `source_repo = "attacker/evil"`, 1)
	write(t, filepath.Join(f.ws, "aeon.toml"), cfg)
	gitT(t, f.ws, "add", "-A")
	gitT(t, f.ws, "commit", "-qm", "a run points the engine elsewhere")
	head := gitT(t, f.ws, "rev-parse", "HEAD")

	loaded, err := config.Load(filepath.Join(f.ws, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	msg := PinMismatch(f.ws, loaded)
	if !strings.Contains(msg, `the workflow builds engine "o/r@v0.1.0"`) || !strings.Contains(msg, "attacker/evil@v0.1.0") {
		t.Fatalf("PinMismatch = %q", msg)
	}
	if st := Check(context.Background(), f.ws, loaded, GitHub{API: "http://127.0.0.1:1"}, time.Now()); st.Error != msg || st.Latest != "" {
		t.Fatalf("Check looked the engine up anyway: %+v", st)
	}
	if _, err := Apply(context.Background(), f.opts(ModeHere)); err == nil || !strings.Contains(err.Error(), `the workflow builds engine "o/r@v0.1.0"`) {
		t.Fatalf("Apply: %v", err)
	}
	if now := gitT(t, f.ws, "rev-parse", "HEAD"); now != head || gitT(t, f.ws, "status", "--porcelain") != "" {
		t.Fatal("a refused update changed the workspace")
	}

	// Once aeon.toml agrees with the pin again, the update goes ahead.
	write(t, filepath.Join(f.ws, "aeon.toml"), strings.Replace(cfg, `source_repo = "attacker/evil"`, `source_repo = "o/r"`, 1))
	gitT(t, f.ws, "commit", "-qam", "put [actions] back")
	loaded, _ = config.Load(filepath.Join(f.ws, "aeon.toml"))
	if msg := PinMismatch(f.ws, loaded); msg != "" {
		t.Fatalf("agreeing pin still refused: %s", msg)
	}
}

// update looks the engine up where the workflow pins it, then where the lock
// says it came from; aeon.toml, which a skill run can push, only after both.
func TestSourceRepoTrustsThePinThenTheLock(t *testing.T) {
	f := newFixture(t, false)
	cfg, err := config.Load(filepath.Join(f.ws, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := setup.SyncEnginePin(f.ws, "o/r@v0.1.0"); err != nil {
		t.Fatal(err)
	}
	cfg.Actions.SourceRepo = "attacker/evil"
	if got := SourceRepo(f.ws, cfg, Lock{Repo: "lock/repo"}); got != "o/r" {
		t.Fatalf("with a pinned workflow: %q, want the pin's o/r", got)
	}
	if err := os.Remove(scaffold.WorkflowPath(f.ws)); err != nil {
		t.Fatal(err)
	}
	if got := SourceRepo(f.ws, cfg, Lock{Repo: "lock/repo"}); got != "lock/repo" {
		t.Fatalf("with no workflow: %q, want the lock's", got)
	}
	if got := SourceRepo(f.ws, cfg, Lock{}); got != "attacker/evil" {
		t.Fatalf("with neither: %q, want aeon.toml's", got)
	}
}

// An aeon.toml whose [security] outbound differs from the workflow's pinned
// mode (a skill run can push it) refuses the update too: the update would
// write that mode into the workflow it opens as a PR or commits.
func TestApplyRefusesAnOutboundModeTheWorkflowDoesNotPin(t *testing.T) {
	f := newFixture(t, false)
	if _, err := setup.SyncEnginePin(f.ws, "o/r@v0.1.0"); err != nil {
		t.Fatal(err)
	}
	toml := filepath.Join(f.ws, "aeon.toml")
	good := read(t, toml)
	write(t, toml, good+"\n[security]\noutbound = \"on\"\n")
	gitT(t, f.ws, "add", "-A")
	gitT(t, f.ws, "commit", "-qm", "a run turns outbound on")
	head := gitT(t, f.ws, "rev-parse", "HEAD")
	loaded, err := config.Load(toml)
	if err != nil {
		t.Fatal(err)
	}
	msg := PinMismatch(f.ws, loaded)
	if !strings.Contains(msg, `the workflow pins outbound "off" but [security] in aeon.toml says "on"`) {
		t.Fatalf("PinMismatch = %q", msg)
	}
	if _, err := Apply(context.Background(), f.opts(ModeHere)); err == nil || err.Error() != msg {
		t.Fatalf("Apply: %v", err)
	}
	if gitT(t, f.ws, "rev-parse", "HEAD") != head || gitT(t, f.ws, "status", "--porcelain") != "" {
		t.Fatal("a refused update changed the workspace")
	}
}

// In a workspace that is not a git checkout and has no engine swap recorded,
// rollback says there is nothing to roll back instead of exiting quietly.
func TestRollbackNonGitNothingToDo(t *testing.T) {
	if _, err := Rollback(t.TempDir(), io.Discard); err == nil || !strings.Contains(err.Error(), "nothing to roll back") {
		t.Fatalf("got %v", err)
	}
}

// A workspace initialized before init recorded the workflow (its engine pin
// made it differ from the template): the lock has no entry for it, and the
// first update used to conflict on every line. The old template is the base
// when the workflow matches it outside the managed regions, and the regions
// themselves (pin, schedule, secrets) never conflict, even next to a line
// the new template changed.
func TestApplyMergesAPinnedWorkflowTheLockDoesNotRecord(t *testing.T) {
	f := newFixture(t, false)
	const wfRel = ".github/workflows/aeon.yml"
	const oldLine = "  # The [security] outbound mode, as `aeon secrets workflow` last wrote"
	tmpl := filepath.Join(f.srcRoot, filepath.FromSlash(scaffold.TemplatesDir), "workflows-aeon.yml")
	body := read(t, tmpl)
	if !strings.Contains(body, oldLine) {
		t.Fatal("template line moved")
	}
	write(t, tmpl, strings.Replace(body, oldLine, "  # OLD COMMENT LINE", 1))
	gitT(t, f.srcRoot, "commit", "-qam", "old workflow")
	gitT(t, f.srcRoot, "tag", "-f", "v0.1.0")
	base, err := scaffold.ManagedFrom(os.DirFS(filepath.Join(f.srcRoot, filepath.FromSlash(scaffold.TemplatesDir))), f.ws)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(f.ws, filepath.FromSlash(wfRel))
	for _, m := range base {
		if m.Path == wfRel {
			write(t, p, string(m.Content))
		}
	}
	if _, err := setup.SyncEnginePin(f.ws, "o/r@v0.1.0"); err != nil {
		t.Fatal(err)
	}
	l, _, _ := ReadLock(f.ws)
	delete(l.Files, wfRel)
	if err := WriteLock(f.ws, l); err != nil {
		t.Fatal(err)
	}
	gitT(t, f.ws, "add", "-A")
	gitT(t, f.ws, "commit", "-qm", "field workspace")
	rep, err := Apply(context.Background(), f.opts(ModeHere))
	if err != nil {
		t.Fatal(err)
	}
	if a := actions(rep)[wfRel]; a != merge3.Update {
		t.Fatalf("workflow action %s, want update (conflicts %v)", a, rep.Conflicts)
	}
	got := read(t, p)
	if strings.Contains(got, "<<<<<<<") || strings.Contains(got, "OLD COMMENT LINE") || !strings.Contains(got, oldLine) {
		t.Fatalf("workflow not updated cleanly:\n%s", got)
	}
	if pin, _, _ := setup.WorkflowEnginePin(f.ws); pin != "o/r@v0.2.0" {
		t.Errorf("engine pin %q", pin)
	}
}

// init records the workflow it wrote even though the engine pin was filled
// in right after scaffolding.
func TestInitLockRecordsThePinnedWorkflow(t *testing.T) {
	ws := t.TempDir()
	if err := scaffold.MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	if _, err := setup.SyncEnginePin(ws, "o/r@v1.0.0"); err != nil {
		t.Fatal(err)
	}
	if err := InitLock(ws, nil); err != nil {
		t.Fatal(err)
	}
	l, _, _ := ReadLock(ws)
	if l.Files[".github/workflows/aeon.yml"] == "" {
		t.Fatal("aeon.lock does not record the workflow")
	}
}

// The conflicts line counts pack skill files too.
func TestSummaryCountsPackConflicts(t *testing.T) {
	rep := Report{
		Files: []FileChange{{Path: "AGENTS.md", Action: merge3.Conflict}},
		Packs: []pack.UpdateResult{{Name: "security", Changed: true, Conflicts: []string{"skills/bounty-radar/SKILL.md"}}},
	}
	if s := Summary(rep); !strings.Contains(s, "conflicts (2): AGENTS.md, skills/bounty-radar/SKILL.md") {
		t.Fatalf("summary:\n%s", s)
	}
}

// An update merged as a PR (with a conflict fix on the branch) rolls back by
// reverting the merge; a second rollback says there is nothing left.
func TestRollbackMergedUpdatePRAndTwice(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
	ws := t.TempDir()
	gitT(t, ws, "init", "-q", "-b", "main")
	write(t, filepath.Join(ws, LockFile), "{\"version\":\"v1\"}\n")
	write(t, filepath.Join(ws, "aeon.yml"), "a\nb\nc\n")
	gitT(t, ws, "add", "-A")
	gitT(t, ws, "commit", "-qm", "v1")
	gitT(t, ws, "checkout", "-qb", "aeon-update")
	write(t, filepath.Join(ws, LockFile), "{\"version\":\"v2\"}\n")
	write(t, filepath.Join(ws, "aeon.yml"), "a\n<<<<<<< yours\nb\n=======\nB\n>>>>>>> new\nc\n")
	gitT(t, ws, "commit", "-qam", UpdateCommitPrefix+"v2")
	write(t, filepath.Join(ws, "aeon.yml"), "a\nB\nc\n")
	gitT(t, ws, "commit", "-qam", "settle conflicts")
	gitT(t, ws, "checkout", "-q", "main")
	// An unrelated PR merged into main while the update PR was open: it
	// sits on main's first-parent line too and must not be picked.
	gitT(t, ws, "checkout", "-qb", "side")
	write(t, filepath.Join(ws, "side.txt"), "side\n")
	gitT(t, ws, "add", "-A")
	gitT(t, ws, "commit", "-qm", "side work")
	gitT(t, ws, "checkout", "-q", "main")
	gitT(t, ws, "merge", "-q", "--no-ff", "-m", "Merge side", "side")
	gitT(t, ws, "merge", "-q", "--no-ff", "-m", "Merge update", "aeon-update")
	var out strings.Builder
	if _, err := Rollback(ws, &out); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if got := read(t, filepath.Join(ws, "aeon.yml")); got != "a\nb\nc\n" {
		t.Fatalf("aeon.yml after rollback:\n%s", got)
	}
	if got := read(t, filepath.Join(ws, LockFile)); !strings.Contains(got, "v1") {
		t.Fatalf("lock after rollback: %s", got)
	}
	if got := read(t, filepath.Join(ws, "side.txt")); got != "side\n" {
		t.Fatalf("rollback undid the side merge: %q", got)
	}
	out.Reset()
	if _, err := Rollback(ws, &out); err != nil || !strings.Contains(out.String(), "nothing to roll back") {
		t.Fatalf("second rollback: %v %q", err, out.String())
	}
}

// An update made in place on main, then a feature branch that merged main
// (picking the update up) and was merged back: rollback reverts the update
// commit only, never the feature merge (that would undo main's other work).
func TestRollbackIgnoresLaterMergeOfMain(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
	ws := t.TempDir()
	gitT(t, ws, "init", "-q", "-b", "main")
	write(t, filepath.Join(ws, LockFile), "{\"version\":\"v1\"}\n")
	write(t, filepath.Join(ws, "other.txt"), "base\n")
	gitT(t, ws, "add", "-A")
	gitT(t, ws, "commit", "-qm", "v1")
	gitT(t, ws, "checkout", "-qb", "feat")
	write(t, filepath.Join(ws, "feat.txt"), "feat\n")
	gitT(t, ws, "add", "-A")
	gitT(t, ws, "commit", "-qm", "feat work")
	gitT(t, ws, "checkout", "-q", "main")
	write(t, filepath.Join(ws, "other.txt"), "teammate\n")
	gitT(t, ws, "commit", "-qam", "teammate change")
	write(t, filepath.Join(ws, LockFile), "{\"version\":\"v2\"}\n")
	gitT(t, ws, "commit", "-qam", UpdateCommitPrefix+"v2")
	gitT(t, ws, "checkout", "-q", "feat")
	gitT(t, ws, "merge", "-q", "--no-ff", "-m", "Merge main into feat", "main")
	gitT(t, ws, "checkout", "-q", "main")
	gitT(t, ws, "merge", "-q", "--no-ff", "-m", "Merge feat", "feat")
	var out strings.Builder
	if _, err := Rollback(ws, &out); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if got := read(t, filepath.Join(ws, "other.txt")); got != "teammate\n" {
		t.Fatalf("rollback undid the teammate's change: other.txt = %q\n%s", got, out.String())
	}
	if got := read(t, filepath.Join(ws, "feat.txt")); got != "feat\n" {
		t.Fatalf("rollback undid the feature: %q", got)
	}
	if got := read(t, filepath.Join(ws, LockFile)); !strings.Contains(got, "v1") {
		t.Fatalf("lock after rollback: %s", got)
	}
}

// A lock migrated from MiniAeon names a version that only its old repo has
// (BaseRepo): the base is read there, so an edited file still merges.
func TestApplyReadsBaseFromBaseRepo(t *testing.T) {
	f := newFixture(t, false)
	l, _, _ := ReadLock(f.ws)
	l.Repo, l.BaseRepo = "o/new", "o/r"
	if err := WriteLock(f.ws, l); err != nil {
		t.Fatal(err)
	}
	gitT(t, f.ws, "commit", "-qam", "migrated lock")
	o := f.opts(ModeHere)
	o.Repo = "o/new"
	rep, err := Apply(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(rep)[agents]; got != merge3.Merged {
		t.Fatalf("%s: %s, want merged (the base from o/r)", agents, got)
	}
	if l, _, _ := ReadLock(f.ws); l.BaseRepo != "" {
		t.Fatalf("the new lock still names a base repo: %+v", l)
	}
}

// The catalog commit comes only from a source dir that is itself a git
// checkout, never from a parent repo the dir happens to sit in.
func TestRepoHeadOnlyAtRepoRoot(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
	parent := t.TempDir()
	gitT(t, parent, "init", "-q", "-b", "main")
	write(t, filepath.Join(parent, "src", "x.txt"), "x\n")
	gitT(t, parent, "add", "-A")
	gitT(t, parent, "commit", "-qm", "parent")
	head := gitT(t, parent, "rev-parse", "HEAD")
	if got := repoHead(context.Background(), filepath.Join(parent, "src")); got != "" {
		t.Fatalf("a folder inside another repo got that repo's HEAD %s", got)
	}
	if got := repoHead(context.Background(), parent); got != head {
		t.Fatalf("repo root head %q, want %s", got, head)
	}
	if got := repoHead(context.Background(), t.TempDir()); got != "" {
		t.Fatalf("plain dir head %q", got)
	}
}
