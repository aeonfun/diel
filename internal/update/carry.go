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

	"github.com/aeonfun/diel/internal/merge3"
	"github.com/aeonfun/diel/internal/scaffold"
)

// An old (MiniAeon or Aeon Next) workflow the operator edited is not lost
// by the migration: `diel update migrate` keeps it as <name>.edited (GitHub
// Actions only reads .yml and .yaml files, so it never runs), and the first
// update carries its edits over to the new workflow. The edits are what the
// instance changed from the old template it came from (the lock's base
// version, read from the engine repo like every other base file): both get
// today's names, and that pair is merged onto the new template. The managed
// regions (engine pin, outbound mode, schedule, skill secrets) take the new
// template's bodies on both sides, since the update writes them from
// diel.toml anyway.

// editedSuffix names the copy migrate keeps of an edited old workflow.
const editedSuffix = ".edited"

// legacyWorkflows maps each old workflow's file name to today's.
var legacyWorkflows = map[string]string{
	"miniaeon.yml":         "diel.yml",
	"miniaeon-secrets.yml": "diel-secrets.yml",
	"aeon.yml":             "diel.yml",
	"aeon-secrets.yml":     "diel-secrets.yml",
}

// legacyWord is a MiniAeon name in workflow or skill text, with what follows
// it on the line: "aeonfun/miniaeon" (the old engine repo) and "miniaeon"
// followed by "-" are only renamed when they are one of the old engine's own
// names, so an instance repo such as aeonfun/miniaeon-acme keeps its name.
var legacyWord = regexp.MustCompile(`aeonfun/miniaeon(?:-[A-Za-z0-9_.]+)?|miniaeon(?:-[A-Za-z0-9_.]+)?|MINIAEON_|MiniAeon`)

// legacyDashed are the old engine's own names that start with "miniaeon-",
// and its repo.
var legacyDashed = map[string]string{
	"aeonfun/miniaeon":     DefaultRepo,
	"miniaeon-ping":        "diel-ping",
	"miniaeon-secrets":     "diel-secrets",
	"miniaeon-secrets.yml": "diel-secrets.yml",
	"miniaeon-src":         "diel-src",
	"miniaeon-bin":         "diel-bin",
	"miniaeon-update":      "diel-update",
}

// renameLegacyText gives MiniAeon and Aeon Next text today's names: MINIAEON_
// and AEON_ env and secret names become DIEL_, "MiniAeon" and "Aeon Next"
// become "Diel", the miniaeon and aeon commands, markers, paths and dispatch
// types become diel ones, and aeonfun/miniaeon and aeonfun/aeon-next become
// aeonfun/diel. Names that only start with "miniaeon-" (an instance repo like
// miniaeon-acme) stay, and so do names that are not the engine's: aeonfun/aeon
// (another product), aeon.fun, aeonfun and AEON_FEE_*; a line that names
// aeonfun/aeon or aeon.fun is left whole.
func renameLegacyText(s string) string {
	out, _ := otherAeonLines(s, func(s string) (string, int) { return renameLegacyLine(s), 0 })
	return out
}

// otherAeon names the Aeon product (aeonfun/aeon, not aeon-next) or its
// site: a line with it drives Aeon, whose aeon.yml and AEON_* names are its
// own, so the rename leaves the whole line alone.
var otherAeon = regexp.MustCompile(`aeonfun/aeon(?:[^A-Za-z0-9_-]|$)|aeon\.fun`)

// otherAeonLines applies f to s line by line, skipping lines that name the
// Aeon product (otherAeon), and sums f's counts.
func otherAeonLines(s string, f func(string) (string, int)) (string, int) {
	if !otherAeon.MatchString(s) {
		return f(s)
	}
	var b strings.Builder
	n := 0
	for _, ln := range strings.SplitAfter(s, "\n") {
		if otherAeon.MatchString(ln) {
			b.WriteString(ln)
			continue
		}
		r, k := f(ln)
		b.WriteString(r)
		n += k
	}
	return b.String(), n
}

func renameLegacyLine(s string) string {
	s = legacyWord.ReplaceAllStringFunc(s, func(m string) string {
		switch m {
		case "MINIAEON_":
			return "DIEL_"
		case "MiniAeon":
			return "Diel"
		case "miniaeon":
			return "diel"
		}
		if to, ok := legacyDashed[m]; ok {
			return to
		}
		// An instance's own name (aeonfun/miniaeon-acme, miniaeon-acme).
		return m
	})
	out, _ := replaceTokens(s, aeonWord, func(s string, i, j int) (string, bool) {
		w := s[i:j]
		if j < len(s) && wordByte(s[j]) && !strings.HasPrefix(w, "AEON_") {
			return "", false // aeonfun, "Aeon Nexts"
		}
		switch {
		case w == "Aeon Next":
			return "Diel", true
		case strings.HasPrefix(w, "AEON_"):
			if keptEnv(w) {
				return "", false
			}
			return "DIEL_" + strings.TrimPrefix(w, "AEON_"), true
		case w == "aeon-next-archive":
			return "", false
		case w == "aeon-next":
			return "diel", true
		}
		// "aeon": the engine's name, unless it is the aeonfun/aeon product or
		// the aeon.fun site.
		if strings.HasSuffix(s[:i], "aeonfun/") || strings.HasPrefix(s[j:], ".fun") {
			return "", false
		}
		return "diel", true
	})
	return out
}

// aeonWord is an Aeon Next name candidate; renameLegacyText decides.
var aeonWord = regexp.MustCompile(`Aeon Next|AEON_[A-Z0-9_]*|aeon(?:-next(?:-archive)?)?`)

func wordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// replaceTokens replaces each match of re in s that starts a word (no word
// byte before it) with what to returns for it, when ok; n counts them.
func replaceTokens(s string, re *regexp.Regexp, to func(s string, i, j int) (string, bool)) (out string, n int) {
	var b strings.Builder
	at := 0
	for _, m := range re.FindAllStringIndex(s, -1) {
		i, j := m[0], m[1]
		if i > 0 && wordByte(s[i-1]) {
			continue
		}
		r, ok := to(s, i, j)
		if !ok {
			continue
		}
		b.WriteString(s[at:i])
		b.WriteString(r)
		at = j
		n++
	}
	if n == 0 {
		return s, 0
	}
	b.WriteString(s[at:])
	return b.String(), n
}

// editedWorkflow is a kept old workflow and the new one it carries over to.
type editedWorkflow struct {
	old    string // workspace path of the old workflow (as in the base tree)
	edited string // workspace path of the kept copy (old + ".edited")
	data   []byte
}

// keptWorkflow returns the kept old workflow that carries over to the
// new workflow at workspace path p, if migrate left one.
func keptWorkflow(ws, p string) (editedWorkflow, bool) {
	dir, name := path.Split(p)
	if !strings.HasSuffix(strings.TrimSuffix(dir, "/"), ".github/workflows") {
		return editedWorkflow{}, false
	}
	for _, old := range sortedKeys(legacyWorkflows) {
		if legacyWorkflows[old] != name {
			continue
		}
		e := editedWorkflow{old: dir + old, edited: dir + old + editedSuffix}
		b, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(e.edited)))
		if err != nil {
			continue
		}
		e.data = b
		return e, true
	}
	return editedWorkflow{}, false
}

// carryWorkflow merges the edits of a kept old workflow (edited, against
// base, the old template it came from) onto theirs, the new workflow.
// clean is false when the result has conflict markers.
func carryWorkflow(ctx context.Context, edited, base, theirs []byte, oursLabel, baseLabel, theirsLabel string) (out []byte, clean bool, err error) {
	ours := []byte(renameLegacyText(string(edited)))
	b := []byte(renameLegacyText(string(base)))
	if tr, ok := scaffold.Regions(theirs); ok && len(tr) > 0 {
		ours = scaffold.WithRegions(ours, tr)
		b = scaffold.WithRegions(b, tr)
	}
	return merge3.File(ctx, ours, b, theirs, oursLabel, baseLabel, theirsLabel)
}

// carryKept is the update's result for the new workflow at p when migrate
// kept an edited old workflow for it: the edits merged onto the new
// template (carried: the kept copy can go; with no edits outside the managed
// regions it just goes, unsaid), or, when the old template
// cannot be read, the new template with a note to carry them by hand (and,
// when the base version could not be fetched at all, the likely token cause
// and how to retry).
func carryKept(ctx context.Context, base *baseTree, kw editedWorkflow, theirs []byte, baseVer, to, p string) (r merge3.Result, note string, carried bool, err error) {
	product := productOf(kw.old)
	var old []byte
	if files, ok := base.files(ctx); ok {
		old = files[kw.old]
	}
	if old == nil {
		if repo := base.legacySource(); base.unfetched && repo != "" {
			return merge3.Result{Action: merge3.Add, Content: theirs}, fmt.Sprintf("%s: your %s workflow is kept as %s in case you edited it, but its template (%s %s) could not be fetched to carry any edits over, most likely because the token cannot read %s (a token for %s only, say): with a gh login or DIEL_SOURCE_TOKEN that reads %s, run `diel update --to %s --here` again (after this update is committed, `diel update rollback` first; if it stops on conflicts, `diel update abort` first), or, if you edited it, copy the edits to %s by hand; then delete %s", p, product, kw.edited, product, baseVer, repo, DefaultRepo, repo, to, p, kw.edited), false, nil
		}
		return merge3.Result{Action: merge3.Add, Content: theirs}, fmt.Sprintf("%s: your %s workflow is kept as %s in case you edited it, but its template (%s %s) could not be read to carry any edits over: if you edited it, copy the edits to %s by hand; then delete %s", p, product, kw.edited, product, baseVer, p, kw.edited), false, nil
	}
	// Only the managed regions differ (init filled the engine pin): no
	// edits, so the kept copy just goes.
	if scaffold.SameOutsideRegions([]byte(renameLegacyText(string(kw.data))), []byte(renameLegacyText(string(old)))) {
		return merge3.Result{Action: merge3.Add, Content: theirs}, "", true, nil
	}
	out, clean, err := carryWorkflow(ctx, kw.data, old, theirs, "your "+product+" workflow", product+" "+baseVer, "diel "+Display(to))
	if err != nil {
		return r, "", false, err
	}
	if clean {
		return merge3.Result{Action: merge3.Merged, Content: out}, fmt.Sprintf("%s: carried over your edits to %s (renamed to today's names; check them, and %s goes)", p, kw.old, kw.edited), true, nil
	}
	return merge3.Result{Action: merge3.Conflict, Content: out}, fmt.Sprintf("%s: your edits to %s were carried over, but some clash with the new version: settle the marked sections (%s goes, it is in git history)", p, kw.old, kw.edited), true, nil
}

// legacyBase reports whether files, the base version's engine-owned files,
// are an old (MiniAeon or Aeon Next) version's: they ship an old workflow.
func legacyBase(files map[string][]byte) bool {
	for p := range files {
		dir, name := path.Split(p)
		if _, ok := legacyWorkflows[name]; ok && strings.HasSuffix(strings.TrimSuffix(dir, "/"), ".github/workflows") {
			return true
		}
	}
	return false
}

// renameEdited gives an engine-owned file the operator edited today's names
// when its base is an old version's (the first update after migrate, which
// leaves engine-owned files alone): ours and the base both go through
// renameLegacyText, as a kept workflow does, so the edits merge under the new
// names instead of keeping the old ones. It reports whether ours changed.
func renameEdited(ctx context.Context, in *merge3.Input, base *baseTree, p string) bool {
	if in.Ours == nil || in.BaseHash == "" || merge3.Hash(in.Ours) == in.BaseHash {
		return false
	}
	files, ok := base.files(ctx)
	if !ok || !legacyBase(files) {
		return false
	}
	if b, ok := files[p]; ok && merge3.Hash(b) == in.BaseHash {
		nb := []byte(renameLegacyText(string(b)))
		in.BaseHash = merge3.Hash(nb)
		in.Base = func() ([]byte, bool) { return nb, true }
	}
	ours := []byte(renameLegacyText(string(in.Ours)))
	if bytes.Equal(ours, in.Ours) {
		return false
	}
	in.Ours = ours
	return true
}

// instanceRef finds the old names an instance's own files still use and the
// engine no longer answers to: MINIAEON_* and AEON_* environment and secret
// names (the engine exports and reads DIEL_* only), the old workflow file
// names (gh workflow run miniaeon.yml), the miniaeon-ping and aeon-ping
// dispatch types, and Aeon Next's config, lock, state dir and launcher
// (aeon.toml, aeon.lock, .aeon/, ./aeon), and MiniAeon's state dir, launcher
// and commands an earlier move to Aeon Next left behind (.miniaeon/,
// ./miniaeon, `miniaeon run`). Each must start a word, so miniaeon.yml is not
// read as aeon.yml; AEON_FEE_* is not the engine's, nor is a line that names
// the Aeon product (gh workflow run aeon.yml -R aeonfun/aeon).
var instanceRef = regexp.MustCompile(`MINIAEON_|miniaeon-secrets\.yml|miniaeon\.yml|miniaeon-ping|miniaeon [a-z][a-z-]*|\.miniaeon/|\./miniaeon|AEON_[A-Z0-9_]*|aeon-secrets\.yml|aeon\.yml|aeon-ping|aeon\.toml|aeon\.lock|\.aeon/|\./aeon`)

// miniaeonCommands are the engine commands a `miniaeon <command>` call is
// renamed for; any other word after "miniaeon " is prose.
var miniaeonCommands = map[string]bool{"run": true, "run-due": true, "run-event": true, "tool": true, "delegate": true, "due": true, "status": true, "trace": true, "logs": true, "skills": true, "auth": true, "secrets": true, "doctor": true, "sync": true, "pull": true, "fetch": true, "pack": true, "update": true, "init": true, "grants": true, "approve": true, "approvals": true, "outbound": true, "outbox": true, "heartbeat": true, "selfcheck": true, "daemon": true, "recall": true, "history": true, "campaign": true, "source": true, "resume": true, "wake": true, "evidence": true, "intentions": true, "reconcile": true, "watchdog": true, "health": true, "usage": true, "version": true}

var instanceTo = map[string]string{
	"MINIAEON_":     "DIEL_",
	"miniaeon-ping": "diel-ping",
	"aeon-ping":     "diel-ping",
	"aeon.toml":     "diel.toml",
	"aeon.lock":     "diel.lock",
	".aeon/":        ".diel/",
	"./aeon":        "./diel",
	".miniaeon/":    ".diel/",
	"./miniaeon":    "./diel",
}

// renameInstanceRefs gives s today's names (see instanceRef), and counts them.
func renameInstanceRefs(s string) (string, int) {
	return otherAeonLines(s, renameInstanceLine)
}

func renameInstanceLine(s string) (string, int) {
	return replaceTokens(s, instanceRef, func(s string, i, j int) (string, bool) {
		m := s[i:j]
		launcher := m == "./aeon" || m == "./miniaeon"
		if launcher && i > 0 && s[i-1] == '.' {
			return "", false // ../aeon
		}
		if cmd, ok := strings.CutPrefix(m, "miniaeon "); ok {
			if !miniaeonCommands[cmd] || j < len(s) && wordByte(s[j]) {
				return "", false
			}
			return "diel " + cmd, true
		}
		if strings.HasPrefix(m, "AEON_") {
			if keptEnv(m) {
				return "", false
			}
			return "DIEL_" + strings.TrimPrefix(m, "AEON_"), true
		}
		if !strings.HasSuffix(m, "_") && !strings.HasSuffix(m, "/") && j < len(s) && (wordByte(s[j]) || s[j] == '-' || (launcher && (s[j] == '.' || s[j] == '/'))) {
			return "", false // aeon-ping-x, ./aeon.fun, ./aeon-src
		}
		if to, ok := instanceTo[m]; ok {
			return to, true
		}
		return legacyWorkflows[m], true
	})
}

// instanceSkipDirs are not the instance's own text: git, local state, run
// history (memory/ and the runs' output/ record what happened under the old
// names), the pristine pack copies a pack update merges against, and the
// machine's own git-ignored dirs (the launcher's engine checkout, omp's home,
// cloned scan targets). In a git checkout anything git ignores is left out
// too; this list is what holds outside git.
var instanceSkipDirs = map[string]bool{".git": true, ".diel": true, ".miniaeon": true, ".miniaeon-src": true, ".aeon": true, ".aeon-src": true, ".diel-src": true, ".omp": true, ".scan": true, "node_modules": true, "memory": true, "output": true, "packs": true}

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
// workflows when ws is a subdirectory) that still use old names the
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
		_, n := renameInstanceRefs(string(b))
		return n, b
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
		// A .gitignore keeps ignoring the old state dirs, still on disk
		// until the operator deletes them.
		if !d.Type().IsRegular() || d.Name() == ".gitignore" || skipAbs[abs] || strings.HasSuffix(abs, editedSuffix) || strings.HasSuffix(abs, backupSuffix) || strings.HasSuffix(abs, oldBackupSuffix) {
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
		renamed, _ := renameInstanceRefs(string(b))
		out = append(out, instanceFile{abs: abs, rel: filepath.ToSlash(rel), content: []byte(renamed), refs: n})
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
