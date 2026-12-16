package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/gate"
	"github.com/aeonfun/diel/internal/gitpub"
	"github.com/aeonfun/diel/internal/ledger"
	"github.com/aeonfun/diel/internal/omp"
	"github.com/aeonfun/diel/internal/sandbox"
	"github.com/aeonfun/diel/internal/scope"
	"github.com/aeonfun/diel/internal/skill"
)

// verifyProposal is the detect -> propose -> VERIFY -> PR gate (§10). It checks
// that a self-evolution proposal is structurally sound before any branch or PR
// is opened: a proposed diel.toml must parse and validate, a proposed skill.toml
// must parse, a proposed SKILL.md may only call helper scripts the skill
// ships, and no proposed file may be blanked. It returns one reason per
// problem; an empty slice means the proposal is safe to open.
func verifyProposal(workspace string, files []mutationFile) []string {
	var reasons []string
	for _, f := range files {
		if f.Kind == "deleted" || f.IsDir {
			continue
		}
		if len(strings.TrimSpace(string(f.Bytes))) == 0 {
			reasons = append(reasons, f.Path+": proposal blanks the file")
			continue
		}
		base := filepath.Base(f.Path)
		switch {
		case f.Path == "diel.toml":
			if _, err := config.ParseBytes(f.Bytes, workspace); err != nil {
				reasons = append(reasons, "diel.toml: "+err.Error())
			}
		case base == "skill.toml":
			// Load the proposed skill through the real resolution path, not just a
			// parse check: a manifest that parses but points at a nonexistent
			// entrypoint (the classic entrypoint = "<name>/SKILL.md" doubling)
			// would otherwise sail through review and only fail when run.
			dir := filepath.ToSlash(filepath.Dir(f.Path))
			if err := skill.CheckProposal(f.Bytes, filepath.Base(dir), func(rel string) bool {
				return proposalHasFile(files, dir+"/"+filepath.ToSlash(rel)) ||
					fileExistsOnDisk(workspace, dir, rel)
			}); err != nil {
				reasons = append(reasons, f.Path+": "+err.Error())
			}
		case base == "SKILL.md":
			reasons = append(reasons, missingSkillScripts(workspace, files, f)...)
		}
	}
	return reasons
}

// skillScriptRef matches a path under a skill's own scripts/ directory, the
// form skill-writer uses to call a helper (`python3 -I skills/x/scripts/a.py`).
var skillScriptRef = regexp.MustCompile(`skills/([a-z0-9][a-z0-9-]*)/scripts/[A-Za-z0-9_.][A-Za-z0-9_./-]*`)

// missingSkillScripts flags a proposed skills/<name>/SKILL.md that calls a
// helper under its own skills/<name>/scripts/ which neither the proposal adds
// nor the workspace already has, or a reference that climbs out of that
// directory. Moving long inline code out of SKILL.md into scripts is the
// cheaper shape (the model no longer retypes it every run), but a draft that
// names a script it never wrote only fails once it runs. References to other
// skills' scripts are left alone: they are not this proposal's to ship.
func missingSkillScripts(workspace string, files []mutationFile, f mutationFile) []string {
	slash := filepath.ToSlash(f.Path)
	parts := strings.Split(slash, "/")
	if len(parts) != 3 || parts[0] != "skills" {
		return nil
	}
	name := parts[1]
	dir := "skills/" + name
	var reasons []string
	seen := map[string]bool{}
	for _, m := range skillScriptRef.FindAllStringSubmatch(string(f.Bytes), -1) {
		if m[1] != name {
			continue
		}
		ref := strings.TrimRight(m[0], "./")
		if seen[ref] {
			continue
		}
		seen[ref] = true
		clean := path.Clean(ref)
		if !strings.HasPrefix(clean, dir+"/scripts/") {
			reasons = append(reasons, f.Path+": helper path "+ref+" leaves "+dir+"/scripts/")
			continue
		}
		rel := strings.TrimPrefix(clean, dir+"/")
		if !proposalHasFile(files, clean) && !fileExistsOnDisk(workspace, dir, rel) {
			reasons = append(reasons, f.Path+": calls "+clean+", which the proposal does not add and the workspace does not have")
		}
	}
	return reasons
}

// proposalHasFile reports whether the proposal writes a non-blank file at the
// given repo-relative slash path (an added or modified entrypoint that ships
// alongside the skill.toml in the same proposal).
func proposalHasFile(files []mutationFile, slashPath string) bool {
	for _, f := range files {
		if f.IsDir || f.Kind == "deleted" {
			continue
		}
		if filepath.ToSlash(f.Path) == slashPath && len(strings.TrimSpace(string(f.Bytes))) > 0 {
			return true
		}
	}
	return false
}

// fileExistsOnDisk reports whether rel (relative to the skill's dir) already
// exists as a file in the workspace - the case where a proposal edits only the
// skill.toml and its entrypoint is an unchanged file already on disk.
func fileExistsOnDisk(workspace, dir, rel string) bool {
	abs := filepath.Join(workspace, filepath.FromSlash(dir), filepath.FromSlash(rel))
	info, err := os.Stat(abs)
	return err == nil && !info.IsDir()
}

type mutationFile struct {
	Path  string
	Kind  string
	Bytes []byte
	// IsDir retains directory changes for workspace restoration; only files are published.
	IsDir bool
	// regular marks a file whose bytes are read; a symlink is never followed.
	regular bool
}

// collectChangedFiles reads the current content of every allowed change whose
// path passes include (nil means every path), seeding directory/deletion state
// the same way as the proposal pipeline, which plans with the run's
// scope.MutationFilter (scope.IsMutation for a narrow scope, and for a broad one
// every write outside memory/, output/ and the run's explicit grants, issue
// #335). scoreArtifacts passes nil because it needs every allowed write -
// including output/ and memory/, which the proposal filter always excludes - so
// the scorer sees the files an ordinary skill actually wrote instead of none at
// all (issue #216).
func collectChangedFiles(workspace string, before scope.Snapshot, changes []scope.Change, include func(path string) bool) ([]mutationFile, error) {
	plan, err := planChangedFiles(workspace, before, changes, include)
	if err != nil {
		return nil, err
	}
	return readPlanned(workspace, plan)
}

// planChangedFiles classifies each allowed change (file or directory, and
// whether it is a regular file whose bytes can be read) without reading any
// content. The runner plans a run's mutations once, reports their count from
// the plan before scrubFiles masks secrets, and later reads exactly the
// planned set, so the reported count and the staged set cannot drift (#391).
func planChangedFiles(workspace string, before scope.Snapshot, changes []scope.Change, include func(path string) bool) ([]mutationFile, error) {
	var out []mutationFile
	for _, c := range changes {
		if !c.Allowed || (include != nil && !include(c.Path)) {
			continue
		}
		// Seed IsDir from the pre-mutation snapshot. This is the fallback for
		// deleted entries, whose path is gone so the Lstat below can't classify
		// them; for non-deleted changes the Lstat result overwrites it.
		item := mutationFile{Path: c.Path, Kind: c.Kind, IsDir: scope.IsDir(before[c.Path])}
		if c.Kind != "deleted" {
			info, err := os.Lstat(filepath.Join(workspace, filepath.FromSlash(c.Path)))
			if err != nil {
				return nil, err
			}
			item.IsDir = info.IsDir()
			item.regular = info.Mode().IsRegular()
		}
		out = append(out, item)
	}
	return out, nil
}

// readPlanned reads the bytes of every planned regular file. Only regular files
// carry bytes: reading a symlink follows it, and a link to a directory fails the
// whole collection. A planned file that is gone by now is an error, not a
// silently shorter set, and so is one that is no longer a regular file: the
// plan is made before revert, scrub, notify and scoring, and a path swapped
// for a symlink in that window must not be followed into the proposal.
func readPlanned(workspace string, plan []mutationFile) ([]mutationFile, error) {
	out := make([]mutationFile, 0, len(plan))
	for _, item := range plan {
		if item.Kind != "deleted" && item.regular {
			abs := filepath.Join(workspace, filepath.FromSlash(item.Path))
			info, err := os.Lstat(abs)
			if err != nil {
				return nil, err
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%s is no longer a regular file (now %s); refusing to stage it", item.Path, info.Mode().Type())
			}
			b, err := os.ReadFile(abs)
			if err != nil {
				return nil, err
			}
			item.Bytes = b
		}
		out = append(out, item)
	}
	return out, nil
}

// plannedFileCount is the number of files a plan stages; directories are only
// restored, never published.
func plannedFileCount(plan []mutationFile) int {
	n := 0
	for _, f := range plan {
		if !f.IsDir {
			n++
		}
	}
	return n
}

func restorePreMutation(workspace string, backup *scope.Backup, before scope.Snapshot, files []mutationFile) error {
	var addedDirs []string
	for _, f := range files {
		if f.IsDir && f.Kind == "added" {
			addedDirs = append(addedDirs, f.Path)
			continue
		}
		abs := filepath.Join(workspace, filepath.FromSlash(f.Path))
		switch f.Kind {
		case "added":
			if err := os.RemoveAll(abs); err != nil {
				return err
			}
		default:
			sum, ok := before[f.Path]
			if !ok {
				_ = os.RemoveAll(abs)
				continue
			}
			// The scope.Restore* helpers never follow a symlink the run put in
			// place of a tracked path or one of its parents (#352).
			if scope.IsDir(sum) {
				if err := scope.RestoreDirMode(workspace, f.Path, sum); err != nil {
					return err
				}
				continue
			}
			if target, ok := scope.LinkTarget(sum); ok {
				if err := scope.RestoreLink(workspace, f.Path, target); err != nil {
					return err
				}
				continue
			}
			// backup lives outside the workspace (see scope.Persist), so the
			// mutation this run applied cannot have touched its own rollback data.
			if in, err := backup.Read(f.Path); err == nil {
				if err := scope.RestoreFileMode(workspace, f.Path, in, sum); err != nil {
					return err
				}
				continue
			}
		}
	}
	// Remove children before parents, and only remove empty directories created by this run.
	sort.Slice(addedDirs, func(i, j int) bool { return len(addedDirs[i]) > len(addedDirs[j]) })
	for _, path := range addedDirs {
		if err := os.Remove(filepath.Join(workspace, filepath.FromSlash(path))); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func applyMutations(workspace string, files []mutationFile) error {
	for _, f := range files {
		abs := filepath.Join(workspace, filepath.FromSlash(f.Path))
		if f.Kind == "deleted" {
			if err := os.RemoveAll(abs); err != nil {
				return err
			}
			continue
		}
		if f.IsDir {
			if err := os.MkdirAll(abs, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(abs, f.Bytes, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func saveProposalFiles(workspace, runID string, files []mutationFile) error {
	dir := filepath.Join(workspace, "memory", "proposals", runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var listing strings.Builder
	for _, f := range files {
		if f.IsDir {
			continue
		}
		listing.WriteString(f.Kind)
		listing.WriteByte(' ')
		listing.WriteString(f.Path)
		listing.WriteByte('\n')
		if f.Kind == "deleted" || len(f.Bytes) == 0 {
			continue
		}
		dst := filepath.Join(dir, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, f.Bytes, 0o644); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(dir, "paths.txt"), []byte(listing.String()), 0o644)
}

func proposeMutations(ctx context.Context, cfg *config.File, runID, skillName string, files []mutationFile, git gitpub.Publisher, before scope.Snapshot, backup *scope.Backup) (string, error) {
	if len(files) == 0 {
		return "", nil
	}
	workspace := cfg.WorkspaceDir
	_ = saveProposalFiles(workspace, runID, files)

	// Cheap structural pre-filter first: a proposal that cannot even parse never
	// gets to burn a subprocess gate.
	if reasons := verifyProposal(workspace, files); len(reasons) > 0 {
		return "memory/proposals/" + runID, fmt.Errorf("verify: proposal held, not opened as PR: %s", strings.Join(reasons, "; "))
	}

	// Crystallization (decision 5): a proposal that adds a brand-new skill must
	// pass the novelty and generalizability checks before it can be opened.
	if reasons := crystallizeCheck(workspace, runID, files); len(reasons) > 0 {
		return "memory/proposals/" + runID, fmt.Errorf("crystallize: proposal held: %s", strings.Join(reasons, "; "))
	}

	if !cfg.Maintenance.AllowPRs {
		return "memory/proposals/" + runID, fmt.Errorf("proposal skipped: allow_prs=false")
	}
	prop, ok := git.(gitpub.Proposer)
	if !ok {
		return "memory/proposals/" + runID, nil
	}
	var paths []string
	for _, f := range files {
		if f.IsDir {
			continue
		}
		paths = append(paths, f.Path)
	}

	spec := gate.Spec{Command: cfg.Maintenance.Gate, Files: cfg.Maintenance.GateFiles, Env: gateEnv()}
	if strings.TrimSpace(spec.Command) != "" {
		var cleanup func()
		spec.SandboxProfile, cleanup = gateSandbox(workspace)
		defer cleanup()
	}
	hashBefore := gate.Hash(workspace, spec)

	if err := applyMutations(workspace, files); err != nil {
		return "", err
	}

	// Verify by running the SAME gate a human PR runs, as a subprocess against
	// the applied proposal - never a reimplemented check that could drift.
	res := gate.Run(ctx, workspace, spec, 0)
	hashAfter := gate.Hash(workspace, spec)
	gateModified := gate.Modifies(spec, paths) || hashAfter != hashBefore
	saveGateRecord(workspace, runID, spec, res, hashBefore, hashAfter, gateModified)

	if res.Err != "" {
		if rerr := restorePreMutation(workspace, backup, before, files); rerr != nil {
			return "", rerr
		}
		return "memory/proposals/" + runID, fmt.Errorf("verify: gate could not run: %s", res.Err)
	}
	if !res.Skipped && !res.Passed {
		if rerr := restorePreMutation(workspace, backup, before, files); rerr != nil {
			return "", rerr
		}
		return "memory/proposals/" + runID, fmt.Errorf("verify: gate failed, proposal held: %s", oneLine(res.Output))
	}

	body := proposalBody(skillName, runID, spec, res, gateModified)
	if PublishDeferred() {
		// This job's token only reads: stage the pull request for the prs
		// job, which runs no skill, to check and open (OpenStagedPRs). The
		// run's record gets its approval there, once the PR exists.
		if rerr := restorePreMutation(workspace, backup, before, files); rerr != nil {
			return "", rerr
		}
		if err := stagePRRequest(workspace, runID, skillName, "diel: "+skillName+" "+runID, body, "", files); err != nil {
			return "memory/proposals/" + runID, fmt.Errorf("stage pull request: %w", err)
		}
		return "memory/proposals/" + runID, nil
	}
	url, err := prop.Propose(workspace, gitpub.Proposal{
		Branch: proposalBranch(runID),
		Title:  "diel: " + skillName + " " + runID,
		Body:   body,
		Paths:  paths,
	})
	return url, err
}

// proposalBranch names the branch proposeMutations pushes for a run.
func proposalBranch(runID string) string {
	return "diel/evolve-" + runID
}

// proposalHeadSHA returns the commit proposeMutations pushed as the head of the
// run's proposal branch, or "" when the publisher cannot report it. The
// approval pins its merge to this sha, so a branch that moves after the card is
// sent (a later push by anyone with write access) is refused by GitHub instead
// of merging commits the operator never saw.
func proposalHeadSHA(git gitpub.Publisher, workspace, runID string) string {
	bh, ok := git.(gitpub.BranchHeader)
	if !ok {
		return ""
	}
	sha, err := bh.BranchSHA(workspace, proposalBranch(runID))
	if err != nil {
		return ""
	}
	sha = strings.ToLower(strings.TrimSpace(sha))
	if !registeredSHA.MatchString(sha) {
		return ""
	}
	return sha
}

// crystallizeCheck runs the novelty, generalizability, and rating gate for any
// brand-new skill a proposal adds (decision 5). It returns one reason per failure.
func crystallizeCheck(workspace, runID string, files []mutationFile) []string {
	var reasons []string
	rank := reactionRank(workspace, runID)
	for _, f := range files {
		if f.IsDir || f.Kind != "added" || filepath.Base(f.Path) != "SKILL.md" {
			continue
		}
		// skills/<name>/SKILL.md
		parts := strings.Split(filepath.ToSlash(f.Path), "/")
		if len(parts) < 3 || parts[len(parts)-3] != "skills" {
			continue
		}
		name := parts[len(parts)-2]
		reasons = append(reasons, gate.Crystallize(name, string(f.Bytes), runID, rank, existingSkills(workspace, name))...)
	}
	return reasons
}

// reactionRank loads the single reward record for the source run so the rating
// gate (decision 2) can veto crystallizing a run the operator rated down. A run
// with no reaction returns "", leaving the gate open.
func reactionRank(workspace, runID string) string {
	rec, err := ledger.New(workspace).Load(runID)
	if err != nil || rec == nil || rec.Reaction == nil {
		return ""
	}
	return rec.Reaction.Rank
}

// existingSkills lists the installed skills (other than the one being proposed)
// with their bodies, for the novelty comparison.
func existingSkills(workspace, exclude string) []gate.ExistingSkill {
	root := filepath.Join(workspace, "skills")
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []gate.ExistingSkill
	for _, e := range ents {
		if !e.IsDir() || e.Name() == exclude {
			continue
		}
		body, _ := os.ReadFile(filepath.Join(root, e.Name(), "SKILL.md"))
		out = append(out, gate.ExistingSkill{Name: e.Name(), Body: string(body)})
	}
	return out
}

func saveGateRecord(workspace, runID string, spec gate.Spec, res gate.Result, before, after string, modified bool) {
	dir := filepath.Join(workspace, "memory", "proposals", runID)
	_ = os.MkdirAll(dir, 0o755)
	rec := map[string]any{
		"command":       spec.Command,
		"skipped":       res.Skipped,
		"passed":        res.Passed,
		"error":         res.Err,
		"hash_before":   before,
		"hash_after":    after,
		"gate_modified": modified,
		"output_tail":   res.Output,
	}
	b, _ := json.MarshalIndent(rec, "", "  ")
	_ = os.WriteFile(filepath.Join(dir, "gate.json"), b, 0o644)
}

func proposalBody(skillName, runID string, spec gate.Spec, res gate.Result, gateModified bool) string {
	var b strings.Builder
	b.WriteString("Diel self-evolution proposal from skill " + skillName + ".\n\nRun: " + runID + "\n\n")
	switch {
	case res.Skipped:
		b.WriteString("Gate: none configured; structural checks only.\n")
	case res.Passed:
		b.WriteString("Gate: passed `" + strings.TrimSpace(spec.Command) + "` as a subprocess.\n")
	}
	if gateModified {
		b.WriteString("\nWARNING: this proposal edits the gate itself, so its gate hash changed. It cannot ride a prior approval and must be reviewed on its own merits.\n")
	}
	b.WriteString("\nAuto-merge is off. Review the diff and merge or close.\n")
	return b.String()
}

func oneLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(s)
}

// gateEnv is the gate's environment: what a skill's shell gets with no
// provider, no repository credential and outbound off. The gate runs code the
// proposal may have written, so it never sees the engine's tokens or the
// daemon.env keys the LaunchAgent exports.
func gateEnv() []string {
	return omp.BuildEnv(os.Environ(), omp.EnvSpec{Providers: []string{}, BlockRepoCredentials: true, NoOutbound: true})
}

// gateSandbox writes the sandbox profile a local run gets, for the gate, on
// macOS where sandbox-exec applies; elsewhere (Actions, Linux, a nested
// sandbox) it returns "" and the gate runs with gateEnv alone.
func gateSandbox(workspace string) (string, func()) {
	none := func() {}
	if runtime.GOOS != "darwin" || !sandbox.ExecAvailable() || sandbox.Nested() {
		return "", none
	}
	home, err := os.UserHomeDir()
	if err != nil || sandboxWorkspaceConflict(home, workspace) != "" {
		return "", none
	}
	o := sandboxOptions(home, workspace, os.Environ())
	// The gate runs no omp: every isolated omp home stays closed to it.
	if base, _, err := omp.IsolatedHomeFor("", ""); err == nil && base != "" {
		o.ReadDeny = append(o.ReadDeny, base)
	}
	path, cleanup, err := sandbox.WriteProfile(sandbox.MacOSProfile(o))
	if err != nil {
		return "", none
	}
	return path, cleanup
}
