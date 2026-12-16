package scope

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOwnMemoryRevert(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "diel.toml"), "version = 1\n")
	mustWrite(t, filepath.Join(root, "memory", "MEMORY.md"), "index\n")
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := Persist(root, before)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CleanupSnap(backup) })

	mustWrite(t, filepath.Join(root, "output", "heartbeat", "status.txt"), "HEARTBEAT_OK\n")
	mustWrite(t, filepath.Join(root, "diel.toml"), "hacked\n")
	mustWrite(t, filepath.Join(root, "evil.txt"), "nope\n")

	after, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	allow := Allowed("own-memory", "heartbeat", "run_1")
	changes := Diff(before, after, allow)
	v := Violations(changes)
	if len(v) < 2 {
		t.Fatalf("expected violations, got %v from %v", v, changes)
	}
	if err := Revert(root, "", backup, before, changes); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "diel.toml"))
	if string(raw) != "version = 1\n" {
		t.Fatalf("diel.toml not restored: %q", raw)
	}
	if _, err := os.Stat(filepath.Join(root, "evil.txt")); !os.IsNotExist(err) {
		t.Fatal("evil.txt should be gone")
	}
	ok, err := os.ReadFile(filepath.Join(root, "output", "heartbeat", "status.txt"))
	if err != nil || string(ok) != "HEARTBEAT_OK\n" {
		t.Fatalf("allowed write lost: %s %v", ok, err)
	}
}

// TestPersistBackupSurvivesWorkspaceDestruction pins #178: the backup Persist
// creates must live outside the workspace root, so a skill running with write
// access to root - hostile or merely careless - cannot destroy the rollback
// data Revert needs, even by wiping the whole workspace. Before this fix the
// backup lived at root/.diel/snap, squarely inside what a skill can touch.
func TestPersistBackupSurvivesWorkspaceDestruction(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "diel.toml"), "version = 1\n")
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := Persist(root, before)
	if err != nil {
		t.Fatal(err)
	}
	defer CleanupSnap(backup)

	if _, err := os.Stat(filepath.Join(root, ".diel", "snap")); !os.IsNotExist(err) {
		t.Fatalf("backup must not live under the workspace root, found one at %v (err=%v)", filepath.Join(root, ".diel", "snap"), err)
	}

	// Simulate the worst case: a skill (or a bug) wipes the entire workspace,
	// not just the old .diel/snap path.
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}

	changes := Diff(before, Snapshot{}, nil) // everything now reads as deleted
	if err := Revert(root, "", backup, before, changes); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "diel.toml"))
	if err != nil || string(raw) != "version = 1\n" {
		t.Fatalf("diel.toml not restored after workspace destruction: %q, err=%v", raw, err)
	}
}

// TestBackupReadRejectsPathEscape: Read must not let a caller walk out of the
// backup directory via a relative path, even though every real caller passes
// a Snapshot-derived path today.
func TestBackupReadRejectsPathEscape(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "diel.toml"), "version = 1\n")
	before, err := Take(root)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := Persist(root, before)
	if err != nil {
		t.Fatal(err)
	}
	defer CleanupSnap(backup)

	for _, bad := range []string{"../diel.toml", "..", "/etc/passwd", "a/../../b"} {
		if _, err := backup.Read(bad); err == nil {
			t.Errorf("Read(%q) should be rejected, got no error", bad)
		}
	}
}

func TestSkillsScopeIsNotWorkspace(t *testing.T) {
	allow := Allowed("skills", "evolve", "run_1")
	ch := Diff(Snapshot{}, Snapshot{
		"skills/heartbeat/SKILL.md": "abc",
		"cmd/diel/main.go":          "nope",
		"internal/runner/runner.go": "nope",
	}, allow)
	v := Violations(ch)
	if len(v) != 2 {
		t.Fatalf("expected go code denied, got %v", v)
	}
	if !IsMutation("skills/heartbeat/SKILL.md") || IsMutation("output/evolve/latest.md") {
		t.Fatal("mutation helper")
	}
}

// TestSkillsScopeAllowsSkillHelperScripts pins that skill-writer (write_scope
// "skills") may add a helper under the new skill's own scripts/ directory, and
// that the write is routed through the proposal flow like SKILL.md itself.
func TestSkillsScopeAllowsSkillHelperScripts(t *testing.T) {
	allow := Allowed("skills", "skill-writer", "run_1")
	paths := []string{
		"skills/feed-watch/SKILL.md",
		"skills/feed-watch/skill.toml",
		"skills/feed-watch/scripts/fetch.py",
		"output/skill-writer/latest.md",
	}
	after := Snapshot{}
	for _, p := range paths {
		after[p] = "abc"
	}
	if v := Violations(Diff(Snapshot{}, after, allow)); len(v) != 0 {
		t.Fatalf("skills scope must allow a skill's helper scripts, got violations %v", v)
	}
	filter := MutationFilter("skills", allow)
	if !filter("skills/feed-watch/scripts/fetch.py") {
		t.Fatal("a helper script under skills/<name>/scripts/ must be a proposal-routed mutation")
	}
	if filter("output/skill-writer/latest.md") {
		t.Fatal("the run's own output must not be routed as a mutation")
	}
	if v := Violations(Diff(Snapshot{}, Snapshot{"skills/feed-watch/scripts/fetch.py": "abc"}, Allowed("own-memory", "skill-writer", "run_1"))); len(v) != 1 {
		t.Fatalf("own-memory scope must not write skill scripts, got %v", v)
	}
}

func TestOwnMemoryDoesNotAllowCronState(t *testing.T) {
	allow := Allowed("own-memory", "heartbeat", "run_1")
	for _, p := range allow {
		if p == "memory/cron-state.json" {
			t.Fatal("own-memory must not include shared cron-state")
		}
	}
}

func TestOwnMemoryAllowsSkillStateDir(t *testing.T) {
	allow := Allowed("own-memory", "kpi-daily", "run_1")
	ch := Diff(Snapshot{}, Snapshot{
		"memory/kpi-daily/x-followers.json": "abc",
		"memory/skills/kpi-daily/latest.md": "ok",
		"memory/MEMORY.md":                  "nope",
	}, allow)
	v := Violations(ch)
	if len(v) != 1 || v[0] != "added:memory/MEMORY.md" {
		t.Fatalf("expected only MEMORY.md denied, got %v", v)
	}
}

func TestNoneAllowsNothing(t *testing.T) {
	allow := Allowed("none", "heartbeat", "run_1")
	ch := Diff(Snapshot{}, Snapshot{"output/heartbeat/x": "abc"}, allow)
	if len(Violations(ch)) != 1 {
		t.Fatalf("none should deny, got %v", ch)
	}
}

func hasPrefix(list []string, want string) bool {
	for _, p := range list {
		if p == want {
			return true
		}
	}
	return false
}

// TestAllowedScopeWidening pins the extra write prefixes each broader scope adds
// on top of the always-present own-memory set, and that an unknown scope falls
// back to own-memory (fail-safe: never wider than declared).
func TestAllowedScopeWidening(t *testing.T) {
	own := Allowed("own-memory", "s", "run_1")
	// Every non-none scope keeps the own-memory prefixes.
	for _, scope := range []string{"shared-memory", "skills", "config", "global-instructions"} {
		got := Allowed(scope, "s", "run_1")
		for _, p := range own {
			if !hasPrefix(got, p) {
				t.Errorf("scope %q dropped own-memory prefix %q", scope, p)
			}
		}
	}
	if got := Allowed("shared-memory", "s", "run_1"); !hasPrefix(got, "memory/MEMORY.md") {
		t.Errorf("shared-memory must allow memory/MEMORY.md, got %v", got)
	}
	if got := Allowed("config", "s", "run_1"); !hasPrefix(got, "diel.toml") {
		t.Errorf("config must allow diel.toml, got %v", got)
	}
	if got := Allowed("skills", "s", "run_1"); !hasPrefix(got, "scripts") {
		t.Errorf("skills scope must also allow scripts, got %v", got)
	}
	gi := Allowed("global-instructions", "s", "run_1")
	for _, want := range []string{"AGENTS.md", "STRATEGY.md", "soul"} {
		if !hasPrefix(gi, want) {
			t.Errorf("global-instructions must allow %q, got %v", want, gi)
		}
	}
	for _, scope := range []string{"workspace", "external", "computer-use"} {
		if got := Allowed(scope, "s", "run_1"); len(got) != 1 || got[0] != "." {
			t.Errorf("scope %q should allow the whole workspace ['.'], got %v", scope, got)
		}
	}
	// An unrecognized scope must not widen access: it falls back to own-memory.
	unknown := Allowed("banana", "s", "run_1")
	if len(unknown) != len(own) {
		t.Errorf("unknown scope should equal own-memory, got %v vs %v", unknown, own)
	}
}

func TestIsMutationClassification(t *testing.T) {
	mut := []string{
		"diel.toml", "diel.toml/x", "AGENTS.md", "STRATEGY.md",
		"soul", "soul/SOUL.md", "skills", "skills/browse/skill.toml",
		"scripts", "scripts/stage-deploy.sh",
		"./diel.toml", // leading ./ is trimmed before matching
	}
	for _, p := range mut {
		if !IsMutation(p) {
			t.Errorf("IsMutation(%q) = false, want true", p)
		}
	}
	notMut := []string{
		"output/heartbeat/x.md", "memory/heartbeat/state.json",
		"memory/MEMORY.md", "README.md", "diel.tomlx", "soulmate.md",
		"scripts.sh", // a root file named like the dir is not the dir
	}
	for _, p := range notMut {
		if IsMutation(p) {
			t.Errorf("IsMutation(%q) = true, want false", p)
		}
	}
}

// TestMutationFilterBoundary pins #335: a broad scope (workspace, external,
// computer-use) proposes every write outside memory/, output/ and its explicit
// grants, while every narrow scope keeps exactly the IsMutation rule.
func TestMutationFilterBoundary(t *testing.T) {
	// Engine source, build and release inputs, CI, plugins, examples and repo
	// config: none are run state, so a broad-scope write to any of them is a
	// proposal, not a direct change to the checkout.
	outside := []string{
		"cmd", "cmd/diel/main.go", "internal", "internal/runner/runner.go",
		"go.mod", "go.sum", "test/e2e/e2e_test.go",
		".github", ".github/workflows/test.yml",
		"Makefile", "dev.sh", "install.sh", ".goreleaser.yaml",
		"plugins/claude/plugin.json", "examples/security/pack.toml",
		".gitignore", "README.md", "packs/lock.json", "brand-new-dir/file.txt",
		"memoryx/file", "outputs/file", // a sibling named like a run-state root is not it
		"./go.mod",
	}
	runState := []string{
		"memory", "memory/pvr-log.json", "memory/coder/state.json",
		"memory/events/run_1.json", "memory/proposals/run_1/paths.txt",
		"output", "output/coder/latest.md", "output/.chains/coder.md",
	}
	granted := []string{"docs/reports", "docs/reports/weekly.md", "docs", "notes.txt"}
	for _, ws := range []string{"workspace", "external", "computer-use"} {
		allow := append(Allowed(ws, "coder", "run_1"), "docs/reports", "./notes.txt/")
		isMut := MutationFilter(ws, allow)
		for _, p := range outside {
			if !isMut(p) {
				t.Errorf("%s: %q must be a proposal-routed mutation", ws, p)
			}
		}
		for _, p := range runState {
			if isMut(p) {
				t.Errorf("%s: run-state path %q must not be a mutation", ws, p)
			}
		}
		// An explicit permissions.write grant keeps its writes (and the parent
		// directory they create) out of the proposal flow.
		for _, p := range granted {
			if isMut(p) {
				t.Errorf("%s: granted path %q must not be a mutation", ws, p)
			}
		}
		// A grant never overrides the instruction/config surface.
		for _, p := range []string{"diel.toml", "skills/x/SKILL.md", "soul/SOUL.md", "scripts/x.sh"} {
			if !isMut(p) {
				t.Errorf("%s: %q must stay a mutation", ws, p)
			}
		}
		// The broad scope's own "." is not a grant: with no other entries the
		// flip still applies.
		if !MutationFilter(ws, []string{"."})("go.mod") {
			t.Errorf("%s: the scope's own \".\" must not grant go.mod", ws)
		}
	}
	// Narrow scopes are unchanged: exactly IsMutation, whatever they are granted.
	for _, ws := range []string{"", "none", "own-memory", "shared-memory", "skills", "config", "global-instructions", "banana"} {
		isMut := MutationFilter(ws, Allowed(ws, "coder", "run_1"))
		for _, p := range append(append(append([]string{}, outside...), runState...), "diel.toml", "skills/x/SKILL.md", "AGENTS.md") {
			if got, want := isMut(p), IsMutation(p); got != want {
				t.Errorf("%s: MutationFilter(%q) = %v, want IsMutation's %v", ws, p, got, want)
			}
		}
	}
}

func TestPythonCachePathsRespectScope(t *testing.T) {
	for _, rel := range []string{
		"scripts/worker.pyc",
		"scripts/worker.pyo",
		"skills/helper/__pycache__/instructions.md",
		"scripts/data.pyc/config.json",
	} {
		t.Run(rel, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, filepath.FromSlash(rel))
			mustWrite(t, path, "original")
			before, err := Take(root)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := before[rel]; !ok {
				t.Fatalf("cache-like path missing from snapshot: %s", rel)
			}
			backup, err := Persist(root, before)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { CleanupSnap(backup) })

			mustWrite(t, path, "changed")
			added := filepath.Join(root, "new", filepath.FromSlash(rel))
			mustWrite(t, added, "added")
			after, err := Take(root)
			if err != nil {
				t.Fatal(err)
			}
			published, err := TakeUnder(root, []string{rel, "new"})
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{rel, "new/" + rel} {
				if after[name] == "" || published[name] != after[name] {
					t.Fatalf("cache-like path missing from publish snapshot: %s", name)
				}
			}
			changes := Diff(before, after, Allowed("own-memory", "review", "run_1"))
			if len(Violations(changes)) == 0 {
				t.Fatal("out-of-scope cache-like writes must be violations")
			}
			if err := Revert(root, "", backup, before, changes); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(path)
			if err != nil || string(raw) != "original" {
				t.Fatalf("cache-like path not restored: %q, %v", raw, err)
			}
			if _, err := os.Lstat(added); !os.IsNotExist(err) {
				t.Fatalf("added cache-like path survived rollback: %v", err)
			}
		})
	}
}

func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
