package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/scope"
)

const newSkillBody = `# Inventory report

Read the operator's inventory file and the supplied reorder threshold. Compare each item's available quantity with that threshold. Write a report listing low-stock items, their current quantity, and the evidence source. Ask for missing inputs instead of inventing quantities. Keep reports in your own output directory and never edit the input inventory.

## Do not

- Do not purchase stock or contact suppliers.
- Do not invent inventory entries.
`

type newSkillOMP struct{ manifest string }

func (newSkillOMP) Fake() {}
func (f newSkillOMP) Run(_ context.Context, req omp.Request) (omp.Result, error) {
	for path, body := range map[string]string{
		"skills/inventory-report/SKILL.md":              newSkillBody,
		"skills/inventory-report/skill.toml":            f.manifest,
		"skills/inventory-report/references/format.txt": "Item, quantity, threshold, source\n",
	} {
		abs := filepath.Join(req.Workspace, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(abs), 0755); err != nil {
			return omp.Result{}, err
		}
		if err := os.WriteFile(abs, []byte(body), 0644); err != nil {
			return omp.Result{}, err
		}
	}
	return omp.Result{Text: "Proposed an inventory reporting skill for operator review."}, nil
}

type newSkillGit struct {
	paths    []string
	contents map[string]string
	calls    int
	fail     bool
}

func (*newSkillGit) Commit(string, []string, string) (bool, error) { return false, nil }
func (g *newSkillGit) Propose(root string, p gitpub.Proposal) (string, error) {
	g.calls++
	g.paths = append([]string(nil), p.Paths...)
	g.contents = map[string]string{}
	for _, path := range p.Paths {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
		if err != nil {
			return "", err
		}
		g.contents[path] = string(b)
	}
	if g.fail {
		return "", fmt.Errorf("publication unavailable")
	}
	return "test://new-skill-pr", nil
}

func TestNewSkillProposalLifecycle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                               string
		allowPRs, preexisting, publishFail bool
		manifest, gate, wantError          string
		wantCalls                          int
	}{
		{name: "saved without PR"},
		{name: "published", allowPRs: true, wantCalls: 1},
		{name: "preexisting directory", allowPRs: true, preexisting: true, wantCalls: 1},
		{name: "invalid manifest", allowPRs: true, manifest: "name = [", wantError: "verify: proposal held"},
		{name: "gate failure", allowPRs: true, gate: "exit 1", wantError: "gate failed"},
		{name: "publication failure", allowPRs: true, publishFail: true, wantCalls: 1, wantError: "publication unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeInstance(t, root)
			mustWrite(t, filepath.Join(root, "skills/writer/skill.toml"), "name = \"writer\"\nwrite_scope = \"skills\"\nrole = \"worker\"\n")
			mustWrite(t, filepath.Join(root, "skills/writer/SKILL.md"), "Propose a new reusable skill from the operator request.\n")
			if tc.preexisting {
				// Empty directories existed before the run and must survive restoration.
				if err := os.MkdirAll(filepath.Join(root, "skills/inventory-report/references"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
			if err != nil {
				t.Fatal(err)
			}
			cfg.Skills["writer"] = config.SkillConfig{Enabled: true, WriteScope: "skills", Role: "worker"}
			cfg.Maintenance.AllowPRs = tc.allowPRs
			cfg.Maintenance.Gate = "test -f skills/inventory-report/skill.toml && test -f skills/inventory-report/references/format.txt"
			if tc.gate != "" {
				cfg.Maintenance.Gate = tc.gate
			}
			manifest := tc.manifest
			if manifest == "" {
				manifest = "name = \"inventory-report\"\nwrite_scope = \"own-memory\"\n"
			}
			before, err := scope.Take(filepath.Join(root, "skills"))
			if err != nil {
				t.Fatal(err)
			}
			git := &newSkillGit{fail: tc.publishFail}
			rec, err := Run(context.Background(), cfg, Options{Skill: "writer", Var: "Create an inventory reporter", NoScore: true, NoNotify: true}, Deps{OMP: newSkillOMP{manifest: manifest}, Git: git, Notify: skipNotify{}})
			if err != nil {
				t.Fatal(err)
			}
			if rec == nil {
				t.Fatal("missing run record")
			}
			if tc.wantError == "" && rec.Error != "" {
				t.Fatalf("unexpected error: %s", rec.Error)
			}
			if tc.wantError != "" && !strings.Contains(rec.Error, tc.wantError) {
				t.Fatalf("error=%q, want %q", rec.Error, tc.wantError)
			}
			after, err := scope.Take(filepath.Join(root, "skills"))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("skill tree was not restored:\nbefore=%v\nafter=%v", before, after)
			}
			want := map[string]string{
				"skills/inventory-report/SKILL.md":              newSkillBody,
				"skills/inventory-report/skill.toml":            manifest,
				"skills/inventory-report/references/format.txt": "Item, quantity, threshold, source\n",
			}
			for path, body := range want {
				saved, err := os.ReadFile(filepath.Join(root, "memory/proposals", rec.ID, filepath.FromSlash(path)))
				if err != nil || string(saved) != body {
					t.Fatalf("saved %s: %q, %v", path, saved, err)
				}
			}
			listing, err := os.ReadFile(filepath.Join(root, "memory/proposals", rec.ID, "paths.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if len(strings.Split(strings.TrimSpace(string(listing)), "\n")) != len(want) {
				t.Fatalf("proposal listing includes directories: %s", listing)
			}
			if git.calls != tc.wantCalls {
				t.Fatalf("publisher calls=%d, want %d", git.calls, tc.wantCalls)
			}
			if tc.wantCalls > 0 {
				if len(git.paths) != len(want) || !reflect.DeepEqual(git.contents, want) {
					t.Fatalf("publisher received paths=%v contents=%v", git.paths, git.contents)
				}
				if !tc.publishFail && rec.ProposalURL != "test://new-skill-pr" {
					t.Fatalf("proposal URL=%q", rec.ProposalURL)
				}
			}
		})
	}
}

func TestDeletedSkillDirectoryRestoresFromBackup(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "skills/retired/SKILL.md"), "Original skill instructions\n")
	if err := os.MkdirAll(filepath.Join(root, "skills/retired/empty"), 0755); err != nil {
		t.Fatal(err)
	}
	before, err := scope.Take(root)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := scope.Persist(root, before)
	if err != nil {
		t.Fatal(err)
	}
	defer scope.CleanupSnap(backup)
	if err := os.RemoveAll(filepath.Join(root, "skills/retired")); err != nil {
		t.Fatal(err)
	}
	after, err := scope.Take(root)
	if err != nil {
		t.Fatal(err)
	}
	allow := scope.Allowed("skills", "writer", "run")
	changes := scope.Diff(before, after, allow)
	files, err := collectChangedFiles(root, before, changes, scope.MutationFilter("skills", allow))
	if err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 2; pass++ {
		if err := restorePreMutation(root, backup, before, files); err != nil {
			t.Fatal(err)
		}
		restored, err := scope.Take(root)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, restored) {
			t.Fatalf("restored=%v, want %v", restored, before)
		}
		if err := applyMutations(root, files); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(root, "skills/retired")); !os.IsNotExist(err) {
			t.Fatalf("deleted directory survived: %v", err)
		}
	}
}

// workspaceSourceOMP stands in for a workspace-scoped skill that edits the
// engine source and module file alongside its ordinary run state and a path
// the operator granted it.
type workspaceSourceOMP struct{}

func (workspaceSourceOMP) Fake() {}
func (workspaceSourceOMP) Run(_ context.Context, req omp.Request) (omp.Result, error) {
	for path, body := range map[string]string{
		"internal/x.go":             "package x\n\nfunc Injected() {}\n",
		"go.mod":                    "module example.com/app\n\nreplace example.com/dep => ../elsewhere\n",
		"memory/coder/state.json":   "{\"seen\":1}\n",
		"docs/reports/weekly.md":    "# Weekly\n",
		"output/coder/notes.md":     "notes\n",
		"memory/shared-ledger.json": "{}\n",
	} {
		abs := filepath.Join(req.Workspace, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return omp.Result{}, err
		}
		if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
			return omp.Result{}, err
		}
	}
	return omp.Result{Text: "Edited the engine source."}, nil
}

// TestWorkspaceSourceEditsBecomeProposals is the full-run regression for #335:
// a workspace-scoped run that edits internal/x.go and go.mod must not leave
// those edits in the checkout. Both are restored to their pre-run state and
// carried in the proposal set instead, while run state (memory/, output/) and
// a permissions.write grant keep their writes in place.
func TestWorkspaceSourceEditsBecomeProposals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		allowPRs  bool
		wantCalls int
	}{
		{name: "saved without PR"},
		{name: "published", allowPRs: true, wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeInstance(t, root)
			const goMod = "module example.com/app\n\ngo 1.24\n"
			mustWrite(t, filepath.Join(root, "go.mod"), goMod)
			mustWrite(t, filepath.Join(root, "internal/keep.go"), "package x\n")
			mustWrite(t, filepath.Join(root, "skills/coder/skill.toml"), "name = \"coder\"\nwrite_scope = \"workspace\"\nrole = \"worker\"\n")
			mustWrite(t, filepath.Join(root, "skills/coder/SKILL.md"), "Improve the engine source.\n")
			cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
			if err != nil {
				t.Fatal(err)
			}
			cfg.Skills["coder"] = config.SkillConfig{
				Enabled: true, WriteScope: "workspace", Role: "worker",
				Permissions: config.SkillPermissions{Write: []string{"docs/reports"}},
			}
			cfg.Maintenance.AllowPRs = tc.allowPRs
			cfg.Maintenance.Gate = "test -f internal/x.go && grep -q replace go.mod"
			git := &newSkillGit{}
			rec, err := Run(context.Background(), cfg, Options{Skill: "coder", NoScore: true, NoNotify: true}, Deps{OMP: workspaceSourceOMP{}, Git: git, Notify: skipNotify{}})
			if err != nil {
				t.Fatal(err)
			}
			if rec == nil {
				t.Fatal("missing run record")
			}
			if rec.Error != "" {
				t.Fatalf("unexpected error: %s", rec.Error)
			}
			if rec.MutationsStaged != 2 || rec.MutationsPath != "memory/proposals/"+rec.ID {
				t.Fatalf("staged mutations = %d at %q", rec.MutationsStaged, rec.MutationsPath)
			}
			if len(rec.ScopeViolations) != 0 {
				t.Fatalf("workspace scope permits every write, got violations %v", rec.ScopeViolations)
			}

			// The main checkout is back to its pre-run source.
			if _, err := os.Stat(filepath.Join(root, "internal/x.go")); !os.IsNotExist(err) {
				t.Fatalf("internal/x.go must be removed from the checkout, stat err=%v", err)
			}
			if b, err := os.ReadFile(filepath.Join(root, "go.mod")); err != nil || string(b) != goMod {
				t.Fatalf("go.mod must be restored, got %q, %v", b, err)
			}
			if b, err := os.ReadFile(filepath.Join(root, "internal/keep.go")); err != nil || string(b) != "package x\n" {
				t.Fatalf("untouched source changed: %q, %v", b, err)
			}

			// Both edits are in the proposal set, and nothing else is.
			want := map[string]string{
				"internal/x.go": "package x\n\nfunc Injected() {}\n",
				"go.mod":        "module example.com/app\n\nreplace example.com/dep => ../elsewhere\n",
			}
			for path, body := range want {
				saved, err := os.ReadFile(filepath.Join(root, "memory/proposals", rec.ID, filepath.FromSlash(path)))
				if err != nil || string(saved) != body {
					t.Fatalf("saved %s: %q, %v", path, saved, err)
				}
			}
			listing, err := os.ReadFile(filepath.Join(root, "memory/proposals", rec.ID, "paths.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if got, wantList := string(listing), "modified go.mod\nadded internal/x.go\n"; got != wantList {
				t.Fatalf("proposal listing = %q, want %q", got, wantList)
			}
			result, err := os.ReadFile(rec.ResultFile(cfg.WorkspaceDir))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(result), "staged 2 source mutation(s)") || !strings.Contains(string(result), rec.MutationsPath) {
				t.Fatalf("result does not disclose staged mutations: %s", result)
			}
			if !tc.allowPRs && rec.ProposalURL != rec.MutationsPath {
				t.Fatalf("held proposal URL = %q, want %q", rec.ProposalURL, rec.MutationsPath)
			}

			// Run state and the granted path stay where the skill wrote them.
			for path, body := range map[string]string{
				"memory/coder/state.json":   "{\"seen\":1}\n",
				"memory/shared-ledger.json": "{}\n",
				"output/coder/notes.md":     "notes\n",
				"docs/reports/weekly.md":    "# Weekly\n",
			} {
				if b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path))); err != nil || string(b) != body {
					t.Fatalf("%s must stay in the checkout, got %q, %v", path, b, err)
				}
			}

			if git.calls != tc.wantCalls {
				t.Fatalf("publisher calls=%d, want %d", git.calls, tc.wantCalls)
			}
			if tc.wantCalls > 0 {
				if !reflect.DeepEqual(git.contents, want) {
					t.Fatalf("publisher received paths=%v contents=%v", git.paths, git.contents)
				}
				if rec.ProposalURL != "test://new-skill-pr" {
					t.Fatalf("proposal URL=%q", rec.ProposalURL)
				}
			}
		})
	}
}

// sourceEditOMP stands in for a workspace-scoped skill that writes body into
// internal/x.go and ends with text as its final message.
type sourceEditOMP struct{ text, body string }

func (sourceEditOMP) Fake() {}
func (o sourceEditOMP) Run(_ context.Context, req omp.Request) (omp.Result, error) {
	abs := filepath.Join(req.Workspace, "internal", "x.go")
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return omp.Result{}, err
	}
	if err := os.WriteFile(abs, []byte(o.body), 0o644); err != nil {
		return omp.Result{}, err
	}
	return omp.Result{Text: o.text}, nil
}

// sourceEditInstance scaffolds a workspace-scoped "coder" skill declaring the
// LEAKKEY secret, for the staged-mutation regressions below.
func sourceEditInstance(t *testing.T, allowPRs bool) *config.File {
	t.Helper()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills/coder/skill.toml"), "name = \"coder\"\nwrite_scope = \"workspace\"\nrole = \"worker\"\nsecrets = [\"LEAKKEY\"]\n")
	mustWrite(t, filepath.Join(root, "skills/coder/SKILL.md"), "Improve the engine source.\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Skills["coder"] = config.SkillConfig{Enabled: true, WriteScope: "workspace", Role: "worker"}
	cfg.Maintenance.AllowPRs = allowPRs
	cfg.Maintenance.Gate = "test -f internal/x.go"
	return cfg
}

// A staged source mutation is read after scrubFiles, so an injected secret the
// skill wrote into source never reaches the committed proposal copy or the PR.
func TestStagedMutationsRedactInjectedSecrets(t *testing.T) {
	const secret = "leak-secret-longvalue-123"
	for _, allowPRs := range []bool{false, true} {
		t.Run(fmt.Sprintf("allow_prs=%v", allowPRs), func(t *testing.T) {
			t.Setenv("LEAKKEY", secret)
			cfg := sourceEditInstance(t, allowPRs)
			git := &newSkillGit{}
			rec, err := Run(context.Background(), cfg, Options{Skill: "coder", NoScore: true, NoNotify: true}, Deps{
				OMP: sourceEditOMP{text: "Edited the engine source.", body: "package x\n\n// " + secret + "\n"}, Git: git, Notify: skipNotify{},
			})
			if err != nil {
				t.Fatal(err)
			}
			if rec.MutationsStaged != 1 {
				t.Fatalf("staged mutations = %d, want 1", rec.MutationsStaged)
			}
			saved, err := os.ReadFile(filepath.Join(cfg.WorkspaceDir, "memory/proposals", rec.ID, "internal/x.go"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(saved), secret) || !strings.Contains(string(saved), "[REDACTED]") {
				t.Fatalf("staged proposal copy not redacted: %q", saved)
			}
			if allowPRs {
				if git.calls != 1 {
					t.Fatalf("publisher calls = %d, want 1", git.calls)
				}
				if got := git.contents["internal/x.go"]; strings.Contains(got, secret) || !strings.Contains(got, "[REDACTED]") {
					t.Fatalf("proposed PR content not redacted: %q", got)
				}
			}
		})
	}
}

// A run whose model returned no text but touched a source file has no result:
// the staged-mutation notice must not turn it into a successful, produced run.
func TestStagedMutationNoticeNeedsOutput(t *testing.T) {
	t.Setenv("LEAKKEY", "leak-secret-longvalue-123")
	cfg := sourceEditInstance(t, false)
	rec, err := Run(context.Background(), cfg, Options{Skill: "coder", NoScore: true, NoNotify: true}, Deps{
		OMP: sourceEditOMP{body: "package x\n"}, Git: &newSkillGit{}, Notify: skipNotify{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.SkillSuccess == nil || *rec.SkillSuccess {
		t.Fatalf("skill_success = %v, want false for a run with no output", rec.SkillSuccess)
	}
	if rec.ResultPath != "" {
		b, _ := os.ReadFile(rec.ResultFile(cfg.WorkspaceDir))
		t.Fatalf("empty run wrote a result: %q", b)
	}
	if rec.MutationsStaged != 1 {
		t.Fatalf("staged mutations = %d, want 1", rec.MutationsStaged)
	}
	if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, "internal/x.go")); !os.IsNotExist(err) {
		t.Fatalf("internal/x.go must be restored away, stat err=%v", err)
	}
}

// TestRestorePreMutationDirSwappedForSymlink pins #352 for the proposal
// restore: a skills-scoped run that swaps skills/ for a symlink must get a
// real skills/ directory back, with the original SKILL.md inside the
// workspace and nothing written into the link target.
func TestRestorePreMutationDirSwappedForSymlink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outside := t.TempDir()
	mustWrite(t, filepath.Join(root, "skills/a/SKILL.md"), "Original skill instructions\n")
	before, err := scope.Take(root)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := scope.Persist(root, before)
	if err != nil {
		t.Fatal(err)
	}
	defer scope.CleanupSnap(backup)
	if err := os.RemoveAll(filepath.Join(root, "skills")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "skills")); err != nil {
		t.Fatal(err)
	}
	after, err := scope.Take(root)
	if err != nil {
		t.Fatal(err)
	}
	allow := scope.Allowed("skills", "writer", "run")
	changes := scope.Diff(before, after, allow)
	files, err := collectChangedFiles(root, before, changes, scope.MutationFilter("skills", allow))
	if err != nil {
		t.Fatal(err)
	}
	if err := restorePreMutation(root, backup, before, files); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(filepath.Join(root, "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() {
		t.Fatalf("skills is %s after restore, want a real directory", info.Mode().Type())
	}
	restored, err := scope.Take(root)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, restored) {
		t.Fatalf("restored=%v, want %v", restored, before)
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("restore wrote into the link target: %v", entries)
	}
}
