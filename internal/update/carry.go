package update

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/aeonfun/aeon-next/internal/merge3"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// A MiniAeon workflow the operator edited is not lost by the migration:
// `aeon update migrate` keeps it as <name>.edited (GitHub Actions only reads
// .yml and .yaml files, so it never runs), and the first update carries its
// edits over to the new workflow. The edits are what the instance changed
// from the MiniAeon template it came from (the lock's base version, read from
// the old repo like every other base file): both get today's names, and that
// pair is merged onto the new template. The managed regions (engine pin,
// outbound mode, schedule, skill secrets) take the new template's bodies on
// both sides, since the update writes them from aeon.toml anyway.

// editedSuffix names the copy migrate keeps of an edited MiniAeon workflow.
const editedSuffix = ".edited"

// legacyWorkflows maps each MiniAeon workflow's file name to today's.
var legacyWorkflows = map[string]string{
	"miniaeon.yml":         "aeon.yml",
	"miniaeon-secrets.yml": "aeon-secrets.yml",
}

// legacyWord is a MiniAeon name in workflow or skill text, with what follows
// it on the line: "aeonfun/miniaeon" (the old engine repo) and "miniaeon"
// followed by "-" are only renamed when they are one of the old engine's own
// names, so an instance repo such as aeonfun/miniaeon-bd keeps its name.
var legacyWord = regexp.MustCompile(`aeonfun/miniaeon(?:-[A-Za-z0-9_.]+)?|miniaeon(?:-[A-Za-z0-9_.]+)?|MINIAEON_|MiniAeon`)

// legacyDashed are the old engine's own names that start with "miniaeon-",
// and its repo.
var legacyDashed = map[string]string{
	"aeonfun/miniaeon":     DefaultRepo,
	"miniaeon-ping":        "aeon-ping",
	"miniaeon-secrets":     "aeon-secrets",
	"miniaeon-secrets.yml": "aeon-secrets.yml",
	"miniaeon-src":         "aeon-src",
	"miniaeon-bin":         "aeon-bin",
	"miniaeon-update":      "aeon-update",
}

// renameLegacyText gives MiniAeon-era text today's names: MINIAEON_ env and
// secret names become AEON_, "MiniAeon" becomes "Aeon Next", the miniaeon
// command, markers, paths and the miniaeon-ping dispatch type become aeon
// ones, and aeonfun/miniaeon becomes aeonfun/aeon-next. Names that only
// start with "miniaeon-" (an instance repo like miniaeon-bd) stay.
func renameLegacyText(s string) string {
	return legacyWord.ReplaceAllStringFunc(s, func(m string) string {
		switch m {
		case "MINIAEON_":
			return "AEON_"
		case "MiniAeon":
			return "Aeon Next"
		case "miniaeon":
			return "aeon"
		}
		if to, ok := legacyDashed[m]; ok {
			return to
		}
		// An instance's own name (aeonfun/miniaeon-bd, miniaeon-bd).
		return m
	})
}

// editedWorkflow is a kept MiniAeon workflow and the new one it carries over to.
type editedWorkflow struct {
	old    string // workspace path of the MiniAeon workflow (as in the base tree)
	edited string // workspace path of the kept copy (old + ".edited")
	data   []byte
}

// keptWorkflow returns the kept MiniAeon workflow that carries over to the
// new workflow at workspace path p, if migrate left one.
func keptWorkflow(ws, p string) (editedWorkflow, bool) {
	dir, name := path.Split(p)
	if !strings.HasSuffix(strings.TrimSuffix(dir, "/"), ".github/workflows") {
		return editedWorkflow{}, false
	}
	for old, now := range legacyWorkflows {
		if now != name {
			continue
		}
		e := editedWorkflow{old: dir + old, edited: dir + old + editedSuffix}
		b, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(e.edited)))
		if err != nil {
			return editedWorkflow{}, false
		}
		e.data = b
		return e, true
	}
	return editedWorkflow{}, false
}

// carryWorkflow merges the edits of a kept MiniAeon workflow (edited, against
// base, the MiniAeon template it came from) onto theirs, the new workflow.
// clean is false when the result has conflict markers.
func carryWorkflow(ctx context.Context, edited, base, theirs []byte, baseLabel, theirsLabel string) (out []byte, clean bool, err error) {
	ours := []byte(renameLegacyText(string(edited)))
	b := []byte(renameLegacyText(string(base)))
	if tr, ok := scaffold.Regions(theirs); ok && len(tr) > 0 {
		ours = scaffold.WithRegions(ours, tr)
		b = scaffold.WithRegions(b, tr)
	}
	return merge3.File(ctx, ours, b, theirs, "your MiniAeon workflow", baseLabel, theirsLabel)
}

// carryKept is the update's result for the new workflow at p when migrate
// kept an edited MiniAeon workflow for it: the edits merged onto the new
// template (carried: the kept copy can go), or, when the MiniAeon template
// cannot be read, the new template with a note to carry them by hand (and,
// when the base version could not be fetched at all, the likely token cause
// and how to retry).
func carryKept(ctx context.Context, base *baseTree, kw editedWorkflow, theirs []byte, baseVer, to, p string) (r merge3.Result, note string, carried bool, err error) {
	var old []byte
	if files, ok := base.files(ctx); ok {
		old = files[kw.old]
	}
	if old == nil {
		if repo := base.legacySource(); base.unfetched && repo != "" {
			return merge3.Result{Action: merge3.Add, Content: theirs}, fmt.Sprintf("%s: your edited MiniAeon workflow is kept as %s, but its template (MiniAeon %s) could not be fetched to carry the edits over, most likely because the token cannot read %s (a token for %s only, say): with a gh login or AEON_SOURCE_TOKEN that reads %s, run `aeon update --to %s --here` again (after this update is committed, `aeon update rollback` first; if it stops on conflicts, `aeon update abort` first), or copy the edits to %s by hand, then delete %s", p, kw.edited, baseVer, repo, DefaultRepo, repo, to, p, kw.edited), false, nil
		}
		return merge3.Result{Action: merge3.Add, Content: theirs}, fmt.Sprintf("%s: your edited MiniAeon workflow is kept as %s, but its template (MiniAeon %s) could not be read to carry the edits over: copy them to %s by hand, then delete %s", p, kw.edited, baseVer, p, kw.edited), false, nil
	}
	out, clean, err := carryWorkflow(ctx, kw.data, old, theirs, "MiniAeon "+baseVer, "aeon "+Display(to))
	if err != nil {
		return r, "", false, err
	}
	if clean {
		return merge3.Result{Action: merge3.Merged, Content: out}, fmt.Sprintf("%s: carried over your edits to %s (renamed to today's names; check them, and %s goes)", p, kw.old, kw.edited), true, nil
	}
	return merge3.Result{Action: merge3.Conflict, Content: out}, fmt.Sprintf("%s: your edits to %s were carried over, but some clash with the new version: settle the marked sections (%s goes, it is in git history)", p, kw.old, kw.edited), true, nil
}

// instanceRef rewrites the MiniAeon names an instance's own files still use
// and the engine no longer answers to: MINIAEON_* environment and secret names
// (the engine exports and reads AEON_* only), the old workflow file names
// (gh workflow run miniaeon.yml) and the miniaeon-ping dispatch type.
var instanceRef = regexp.MustCompile(`MINIAEON_|miniaeon-secrets\.yml|miniaeon\.yml|miniaeon-ping`)

func renameInstanceRefs(s string) string {
	return instanceRef.ReplaceAllStringFunc(s, func(m string) string {
		switch m {
		case "MINIAEON_":
			return "AEON_"
		case "miniaeon-ping":
			return "aeon-ping"
		}
		return legacyWorkflows[m]
	})
}

// instanceSkipDirs are not the instance's own text: git, local state, run
// history (memory/ and the runs' output/ record what happened under the old
// names), the pristine pack copies a pack update merges against, and the
// machine's own git-ignored dirs (the launcher's engine checkout, omp's home,
// cloned scan targets). In a git checkout anything git ignores is left out
// too; this list is what holds outside git.
var instanceSkipDirs = map[string]bool{".git": true, ".aeon": true, ".miniaeon": true, ".miniaeon-src": true, ".aeon-src": true, ".omp": true, ".scan": true, "node_modules": true, "memory": true, "output": true, "packs": true}

// instanceFile is an instance-owned file migrate rewrites to today's names.
type instanceFile struct {
	abs     string
	rel     string // workspace-relative, slash-separated (../ for the workflows above a subdirectory workspace)
	content []byte
	refs    int
}

// keyPath is the file on disk a workspace key names: the form the lock and
// legacyRenames use (".github/..." at the repo root, else under ws) or a
// workspace-relative one ("../.github/..." for a subdirectory workspace).
// ws and root are absolute; every key comes out in this one form.
func keyPath(ws, root, key string) string {
	if strings.HasPrefix(key, ".github/") {
		return filepath.Join(root, filepath.FromSlash(key))
	}
	return filepath.Join(ws, filepath.FromSlash(key))
}

// gitIgnored is the set of absolute paths git ignores under root (ignored
// dirs whole, without walking them), or nil outside a git checkout.
func gitIgnored(root string) map[string]bool {
	if !inGit(root) {
		return nil
	}
	out, err := gitRaw(root, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return nil
	}
	set := map[string]bool{}
	for _, p := range strings.Split(out, "\x00") {
		if p = strings.TrimSuffix(p, "/"); p != "" {
			set[filepath.Join(root, filepath.FromSlash(p))] = true
		}
	}
	return set
}

// instanceRefs finds the instance's own files under ws (and the repo's
// workflows when ws is a subdirectory) that still use MiniAeon names the
// engine no longer reads. Engine-owned files (in the lock, which the update
// replaces or merges), the config and lock, files migrate removes, and
// anything git ignores are left out: an engine-owned file rewritten here
// would read as an edit, and an ignored one would change outside the commit
// with no copy to go back to. An ignored file (not dir) that still uses the
// old names is listed in ignoredHits instead, for the operator to rename.
// Nothing else above ws is read. skip holds workspace keys in any form
// keyPath reads.
func instanceRefs(ws, root string, skip map[string]bool) (out []instanceFile, ignoredHits []string, err error) {
	if ws, err = filepath.Abs(ws); err != nil {
		return nil, nil, err
	}
	if root, err = filepath.Abs(root); err != nil {
		return nil, nil, err
	}
	skipAbs := map[string]bool{}
	for k := range skip {
		abs := keyPath(ws, root, k)
		skipAbs[abs] = true
		// The old workflow's new name is engine-owned too.
		if nb, ok := legacyWorkflows[filepath.Base(abs)]; ok && filepath.Dir(abs) == filepath.Join(root, ".github", "workflows") {
			skipAbs[filepath.Join(filepath.Dir(abs), nb)] = true
		}
	}
	ignored := gitIgnored(root)
	// refsIn is the old-name count of a small text file, 0 for anything else.
	refsIn := func(abs string, d fs.DirEntry) (int, []byte) {
		info, err := d.Info()
		if err != nil || info.Size() > 1<<20 {
			return 0, nil
		}
		b, err := os.ReadFile(abs)
		if err != nil || bytes.IndexByte(b, 0) >= 0 {
			return 0, nil
		}
		return len(instanceRef.FindAllIndex(b, -1)), b
	}
	visit := func(abs string, d fs.DirEntry) error {
		if ignored[abs] {
			if d.IsDir() {
				return filepath.SkipDir
			}
			if d.Type().IsRegular() {
				if n, _ := refsIn(abs, d); n > 0 {
					if rel, err := filepath.Rel(ws, abs); err == nil {
						ignoredHits = append(ignoredHits, filepath.ToSlash(rel))
					}
				}
			}
			return nil
		}
		if d.IsDir() {
			if instanceSkipDirs[d.Name()] && filepath.Dir(abs) == ws {
				return filepath.SkipDir
			}
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || skipAbs[abs] || strings.HasSuffix(abs, editedSuffix) || strings.HasSuffix(abs, backupSuffix) {
			return nil
		}
		n, b := refsIn(abs, d)
		if n == 0 {
			return nil
		}
		rel, err := filepath.Rel(ws, abs)
		if err != nil {
			return err
		}
		out = append(out, instanceFile{abs: abs, rel: filepath.ToSlash(rel), content: []byte(renameInstanceRefs(string(b))), refs: n})
		return nil
	}
	walk := func(dir string) error {
		return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			return visit(p, d)
		})
	}
	if err := walk(ws); err != nil {
		return nil, nil, err
	}
	// A subdirectory workspace's workflows live at the repo root: only that
	// dir is read above ws.
	if wf := filepath.Join(root, ".github", "workflows"); root != ws && !strings.HasPrefix(wf, ws+string(filepath.Separator)) {
		if err := walk(wf); err != nil {
			return nil, nil, err
		}
	}
	return out, ignoredHits, nil
}

// alignToolsOrder gives ours the tools line of theirs when both name the same
// tools in another order (`tools = ["bash", "read"]` against
// `tools = ["read", "bash"]`): a skill.toml merge then sees no change there
// instead of a conflict. Anything else comes back as it was.
func alignToolsOrder(ours, theirs []byte) []byte {
	ol, oi, ok := toolsLine(ours)
	if !ok {
		return ours
	}
	tl, ti, ok := toolsLine(theirs)
	if !ok || ol == tl || !slices.Equal(oi, ti) {
		return ours
	}
	return bytes.Replace(ours, []byte(ol), []byte(tl), 1)
}

// toolsLine finds a one-line `tools = [...]` in a skill.toml and returns it
// with its items sorted; ok is false when there is not exactly one.
func toolsLine(b []byte) (line string, items []string, ok bool) {
	for _, l := range strings.Split(string(b), "\n") {
		t := strings.TrimSpace(l)
		k, v, found := strings.Cut(t, "=")
		if !found || strings.TrimSpace(k) != "tools" {
			continue
		}
		v = strings.TrimSpace(v)
		if line != "" || !strings.HasPrefix(v, "[") || !strings.HasSuffix(v, "]") {
			return "", nil, false
		}
		line = l
		for _, it := range strings.Split(strings.Trim(v, "[]"), ",") {
			if it = strings.Trim(strings.TrimSpace(it), `"'`); it != "" {
				items = append(items, it)
			}
		}
	}
	if line == "" {
		return "", nil, false
	}
	sort.Strings(items)
	return line, items, true
}
