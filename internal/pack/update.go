package pack

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/merge3"
	"github.com/aeonfun/aeon-next/internal/skill"
	"github.com/pelletier/go-toml/v2"
)

// CatalogSource returns the catalog path ("examples/security") a lock source
// points at, or "" when it is not a catalog pack. A catalog pack ships inside
// the engine source, so it updates with the engine.
func CatalogSource(src string) string {
	if es, ok := ParseEngineSource(src); ok {
		src = es.Dir
	}
	s := filepath.ToSlash(filepath.Clean(src))
	for _, c := range Catalog {
		if c.Path != "" && (s == c.Path || strings.HasSuffix(s, "/"+c.Path)) {
			return c.Path
		}
	}
	return ""
}

var scpLike = regexp.MustCompile(`^[\w.-]+@[\w.-]+:`)

// RemoteSource reports whether a pack source is a git remote rather than a
// directory on this machine.
func RemoteSource(src string) bool {
	return strings.Contains(src, "://") || scpLike.MatchString(src)
}

// Pinned reports whether a pack ref fixes one version (a tag or a commit), so
// `pack update` leaves the pack where it is.
func Pinned(ref string) bool {
	return commitRef.MatchString(ref) || regexp.MustCompile(`^v\d`).MatchString(ref)
}

// RemoteHead is the commit a pack's remote ref points at now. A pinned ref
// answers with "" (nothing to follow).
func RemoteHead(ctx context.Context, src, ref string) (string, error) {
	if Pinned(ref) {
		return "", nil
	}
	src, _, _ = strings.Cut(src, "#")
	// The source comes from lock.json and this runs on every update check, so
	// it gets the same dash guard as fetch, plus a "--" before the URL.
	if err := refuseGitOption(src, ref); err != nil {
		return "", err
	}
	want := "HEAD"
	if ref != "" {
		want = "refs/heads/" + ref
	}
	out, err := runGit(ctx, true, "", "ls-remote", "--", src, want)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 2 && commitRef.MatchString(f[0]) {
			return f[0], nil
		}
	}
	return "", fmt.Errorf("ls-remote %s: no %s", src, want)
}

// UpdateOptions are the choices for one pack update.
type UpdateOptions struct {
	InstallOptions
	// CatalogRoot is the engine source tree a catalog pack is read from (the
	// version an engine update moves to). Empty reads it from where it was
	// installed.
	CatalogRoot string
	// EngineRepo and EngineRef are the engine source a pack fetched from one
	// (owner/repo@ref#dir) moves to: the version CatalogRoot holds, or else
	// the one fetched. Empty keeps what the lock records.
	EngineRepo, EngineRef string
	// CatalogCommit is the commit CatalogRoot holds, recorded as the pack's
	// commit ("" when unknown).
	CatalogCommit string
	// DryRun works out the changes without writing anything.
	DryRun bool
	// Labels name the sides in conflict markers.
	TheirsLabel string
}

// FileChange is one workspace file a pack update writes or leaves.
type FileChange struct {
	Path   string
	Action merge3.Action
}

// UpdateResult is what one pack update did (or, dry, would do).
type UpdateResult struct {
	Name     string
	From, To string
	// Changed is set when the pack's files moved.
	Changed bool
	Files   []FileChange
	// Conflicts are skill files carrying conflict markers for the operator.
	Conflicts []string
	NewSkills []string
	Notes     []string
}

// Update brings one installed pack up to its source. The pack's pristine copy
// under packs/<name> is the merge base: a skill file the operator never edited
// is replaced, one both sides changed is merged, and a clash is written with
// conflict markers and listed. aeon.toml blocks are never rewritten, so a pack
// that now wants more write paths is reported, not granted.
func Update(ctx context.Context, workspace, name string, opts UpdateOptions) (UpdateResult, error) {
	res := UpdateResult{Name: name}
	lock, err := LoadLock(workspace)
	if err != nil {
		return res, err
	}
	var ent *Entry
	for i := range lock.Packs {
		if lock.Packs[i].Name == name {
			ent = &lock.Packs[i]
		}
	}
	if ent == nil {
		return res, fmt.Errorf("pack %s is not installed", name)
	}
	res.From = ent.Commit
	// A merge over a file still holding the last update's conflict markers
	// nests them; the operator settles those first.
	if left := markedFiles(workspace, name, ent.Skills); len(left) > 0 {
		return res, fmt.Errorf("%s still has conflict markers from the last update: fix the <<<<<<< sections first, then run the update again", strings.Join(left, ", "))
	}
	root, commit, src, cleanup, err := updateSource(*ent, opts)
	if err != nil {
		return res, err
	}
	defer cleanup()
	if root == "" {
		res.To = ent.Commit
		return res, nil
	}
	res.To = commit
	if es, ok := ParseEngineSource(src); ok && commit == "" {
		res.To = es.Ref
	}
	if commit != "" && commit == ent.Commit && src == ent.Source {
		return res, nil
	}
	man, err := loadManifest(root)
	if err != nil {
		return res, err
	}
	skills := man.Skills
	if len(skills) == 0 {
		if skills, err = listSkillDirs(filepath.Join(root, "skills")); err != nil {
			return res, err
		}
	}
	keepOut := map[string]bool{}
	type write struct {
		path    string
		content []byte
		remove  bool
	}
	var writes []write
	// The skill.toml each skill will have on disk once the writes land, for
	// the risk notes (a skill without an entry keeps the file it has).
	finalToml := map[string][]byte{}
	label := opts.TheirsLabel
	if label == "" {
		label = "pack " + name + " " + short(commit)
	}
	for _, s := range skills {
		ours := filepath.Join(workspace, "skills", s)
		if _, err := os.Stat(ours); err != nil {
			if slices.Contains(ent.Skills, s) {
				keepOut[s] = true
				res.Notes = append(res.Notes, fmt.Sprintf("skills/%s: you removed it, so it stays removed", s))
			} else {
				res.NewSkills = append(res.NewSkills, s)
				res.Changed = true
			}
			continue
		}
		if !slices.Contains(ent.Skills, s) {
			// The pack now ships a skill the operator already had under this
			// name. There is no base to merge against, so a merge would only be
			// conflict markers (a skill.toml that no longer parses). Keep theirs
			// installed as the operator's; the pristine copy becomes the base
			// for the next update.
			res.Notes = append(res.Notes, fmt.Sprintf("skills/%s: the pack now ships a skill you already had; yours is kept, compare it with packs/%s/skills/%s", s, name, s))
			res.Changed = true
			continue
		}
		base := filepath.Join(workspace, "packs", name, "skills", s)
		theirs := filepath.Join(root, "skills", s)
		paths := map[string]bool{}
		for _, d := range []string{base, theirs} {
			for _, p := range filesUnder(d) {
				paths[p] = true
			}
		}
		for _, rel := range sortedKeys(paths) {
			wsRel := filepath.ToSlash(filepath.Join("skills", s, rel))
			o := readOrNil(filepath.Join(ours, rel))
			t := readOrNil(filepath.Join(theirs, rel))
			b := readOrNil(filepath.Join(base, rel))
			bh := ""
			if b != nil {
				bh = merge3.Hash(b)
			}
			r, err := merge3.Decide(ctx, merge3.Input{
				Ours: o, Theirs: t, BaseHash: bh,
				Base:      func() ([]byte, bool) { return b, b != nil },
				OursLabel: "yours", BaseLabel: "pack " + name + " " + short(ent.Commit), TheirsLabel: label,
			})
			if err != nil {
				return res, fmt.Errorf("%s: %w", wsRel, err)
			}
			if r.Action == merge3.Same {
				continue
			}
			if r.Action == merge3.Conflict && strings.HasSuffix(rel, ".toml") {
				// Conflict markers would make skill.toml unreadable, and the
				// install below reads it: the whole pack could then never
				// update while the edit stays. Yours stays, except that a
				// stricter risk from the pack still lands in it: keeping
				// yours must never let a pack update fail to raise risk.
				r = merge3.Result{Action: merge3.Keep}
				kept := fmt.Sprintf("%s: you and the pack both changed the same lines; yours is kept, the pack's is in packs/%s/skills/%s/%s: copy over what you want from it", wsRel, name, s, filepath.ToSlash(rel))
				if rel == "skill.toml" {
					raised, risk, err := keepWithStricterRisk(o, t)
					if err != nil {
						return res, fmt.Errorf("%s: you and the pack both changed the same lines and the pack raises its risk, but %v; set risk = %q in your copy (or settle it against packs/%s/skills/%s/skill.toml), then run the update again", wsRel, err, risk, name, s)
					}
					if raised != nil {
						r = merge3.Result{Action: merge3.Merged, Content: raised}
						kept = fmt.Sprintf("%s: you and the pack both changed the same lines; yours is kept with the pack's stricter risk %q set in it, the pack's is in packs/%s/skills/%s/%s: copy over what else you want from it", wsRel, risk, name, s, filepath.ToSlash(rel))
					}
				}
				res.Notes = append(res.Notes, kept)
			}
			res.Files = append(res.Files, FileChange{Path: wsRel, Action: r.Action})
			switch r.Action {
			case merge3.Conflict:
				res.Conflicts = append(res.Conflicts, wsRel)
			case merge3.KeptDeleted:
				res.Notes = append(res.Notes, wsRel+": you deleted it; the pack changed it, so look at packs/"+name+"/skills/"+s+"/"+filepath.ToSlash(rel))
			case merge3.KeptChanged:
				res.Notes = append(res.Notes, wsRel+": the pack dropped it; your edited copy stays")
			}
			if r.Action.Changes() {
				res.Changed = true
				writes = append(writes, write{path: filepath.Join(ours, rel), content: r.Content, remove: r.Action == merge3.Remove})
				if rel == "skill.toml" {
					finalToml[s] = r.Content
				}
			}
		}
	}
	for _, s := range ent.Skills {
		if !slices.Contains(skills, s) {
			res.Notes = append(res.Notes, fmt.Sprintf("skills/%s: the pack no longer ships it; it stays installed until you remove it", s))
		}
	}
	res.Notes = append(res.Notes, grantNotes(workspace, man, skills)...)
	res.Notes = append(res.Notes, riskNotes(workspace, root, skills, finalToml)...)
	if src != ent.Source {
		res.Changed = true
	} else if commit != "" {
		res.Changed = res.Changed || commit != ent.Commit
	} else if !res.Changed {
		// A catalog or local pack has no commit to compare: it moved when its
		// files differ from the pristine copy.
		res.Changed = !sameTree(filepath.Join(workspace, "packs", name), root)
	}
	if opts.DryRun || !res.Changed {
		return res, nil
	}
	// What each write replaces, so a failed install below leaves the skills
	// as they were rather than half on the new version.
	type orig struct {
		path string
		data []byte
	}
	var origs []orig
	for _, w := range writes {
		origs = append(origs, orig{w.path, readOrNil(w.path)})
	}
	undo := func() {
		for _, o := range origs {
			if o.data == nil {
				_ = os.Remove(o.path)
				continue
			}
			_ = ledger.WriteFileAtomic(o.path, o.data, fileMode(o.path))
		}
	}
	for _, w := range writes {
		if w.remove {
			if err := os.Remove(w.path); err != nil && !os.IsNotExist(err) {
				undo()
				return res, err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(w.path), 0o755); err != nil {
			undo()
			return res, err
		}
		if err := ledger.WriteFileAtomic(w.path, w.content, fileMode(w.path)); err != nil {
			undo()
			return res, err
		}
	}
	prev := *ent
	ent2, err := installFrom(workspace, src, ent.Ref, root, commit, opts.InstallOptions, keepOut)
	if err != nil {
		undo()
		return res, err
	}
	// The pack's code changed, so its earlier verification no longer covers
	// it: re-run the lifecycle contract on the new copy.
	if rep, err := VerifyWith(root, "", opts.InstallOptions); err == nil && rep.Passed {
		_ = markVerified(workspace, ent2.Name, time.Now())
	} else if prev.Verified {
		res.Notes = append(res.Notes, "the new version did not pass `aeon pack verify "+name+"`; it is unverified until it does")
	}
	return res, nil
}

// updateSource fetches what a pack updates to, and names the source the lock
// records for it. root "" means pinned: nothing to do.
func updateSource(e Entry, opts UpdateOptions) (root, commit, src string, cleanup func(), err error) {
	cleanup = func() {}
	src = e.Source
	if es, ok := ParseEngineSource(e.Source); ok {
		es.Repo = firstNonEmpty(opts.EngineRepo, es.Repo)
		es.Ref = firstNonEmpty(opts.EngineRef, es.Ref)
		src = es.String()
		if opts.CatalogRoot != "" && CatalogSource(e.Source) != "" {
			return filepath.Join(opts.CatalogRoot, filepath.FromSlash(es.Dir)), opts.CatalogCommit, src, cleanup, nil
		}
		root, commit, cleanup, err = fetchEngine(es)
		return root, commit, src, cleanup, err
	}
	if cat := CatalogSource(e.Source); cat != "" {
		if opts.CatalogRoot != "" {
			return filepath.Join(opts.CatalogRoot, filepath.FromSlash(cat)), "", src, cleanup, nil
		}
		if st, err := os.Stat(e.Source); err == nil && st.IsDir() {
			return e.Source, "", src, cleanup, nil
		}
		return "", "", src, cleanup, fmt.Errorf("pack %s comes with the engine; update it with `aeon update`", e.Name)
	}
	if !RemoteSource(e.Source) {
		if st, err := os.Stat(e.Source); err == nil && st.IsDir() {
			return e.Source, "", src, cleanup, nil
		}
		return "", "", src, cleanup, fmt.Errorf("pack %s source %s is not on this machine", e.Name, e.Source)
	}
	if Pinned(e.Ref) {
		return "", "", src, cleanup, nil
	}
	root, commit, cleanup, err = fetch(e.Source, e.Ref, opts.NonInteractive)
	return root, commit, src, cleanup, err
}

// grantNotes reports write paths a pack's manifest now asks for that its
// installed [skills.<name>.permissions] block does not grant.
func grantNotes(workspace string, man Manifest, skills []string) []string {
	raw, err := os.ReadFile(filepath.Join(workspace, "aeon.toml"))
	if err != nil {
		return nil
	}
	var cfg struct {
		Skills map[string]struct {
			Permissions struct {
				Write []string `toml:"write"`
			} `toml:"permissions"`
		} `toml:"skills"`
	}
	if toml.Unmarshal(raw, &cfg) != nil {
		return nil
	}
	var out []string
	for _, s := range skills {
		var missing []string
		for _, w := range man.Permissions[s].Write {
			if !slices.Contains(cfg.Skills[s].Permissions.Write, w) {
				missing = append(missing, w)
			}
		}
		if len(missing) > 0 {
			out = append(out, fmt.Sprintf("skills/%s now asks to write %s; nothing was granted, add it to [skills.%s.permissions] write if you agree", s, strings.Join(missing, ", "), s))
		}
	}
	return out
}

// riskNotes reports skills whose skill.toml, as it will be on disk after the
// update, asks for a stricter risk than their [skills.<name>] block in
// aeon.toml. The stricter one applies (see skill.StricterRisk); the note says
// so, so the operator can bring aeon.toml in line. final holds the skill.toml
// the update writes; a skill without an entry keeps the workspace file, and a
// skill not installed yet gets the pack's.
func riskNotes(workspace, root string, skills []string, final map[string][]byte) []string {
	raw, err := os.ReadFile(filepath.Join(workspace, "aeon.toml"))
	if err != nil {
		return nil
	}
	var cfg struct {
		Skills map[string]struct {
			Risk string `toml:"risk"`
		} `toml:"skills"`
	}
	if toml.Unmarshal(raw, &cfg) != nil {
		return nil
	}
	var out []string
	for _, s := range skills {
		raw, ok := final[s]
		if !ok {
			raw = readOrNil(filepath.Join(workspace, "skills", s, "skill.toml"))
		}
		if raw == nil {
			raw = readOrNil(filepath.Join(root, "skills", s, "skill.toml"))
		}
		var d skillDefaults
		if raw == nil || toml.Unmarshal(raw, &d) != nil || d.Risk == "" {
			continue
		}
		have := firstNonEmpty(cfg.Skills[s].Risk, "low")
		if _, ok := cfg.Skills[s]; ok && skill.StricterRisk(have, d.Risk) != have {
			out = append(out, fmt.Sprintf("skills/%s is now risk %q (aeon.toml says %q); the stricter %q applies, set [skills.%s] risk = %q to match", s, d.Risk, have, d.Risk, s, d.Risk))
		}
	}
	return out
}

func markVerified(workspace, name string, now time.Time) error {
	lock, err := LoadLock(workspace)
	if err != nil {
		return err
	}
	for i := range lock.Packs {
		if lock.Packs[i].Name == name {
			lock.Packs[i].Verified = true
			lock.Packs[i].VerifiedAt = now.UTC().Format(time.RFC3339)
		}
	}
	return saveLock(workspace, lock)
}

// markedFiles lists the files of the given workspace skills that carry
// conflict markers. A file still identical to the pack's pristine copy is the
// pack's own text (say, docs showing git's markers), not a clash left over.
func markedFiles(workspace, name string, skills []string) []string {
	var out []string
	for _, s := range skills {
		dir := filepath.Join(workspace, "skills", s)
		for _, rel := range filesUnder(dir) {
			b := readOrNil(filepath.Join(dir, rel))
			if b == nil || bytes.Equal(b, readOrNil(filepath.Join(workspace, "packs", name, "skills", s, rel))) {
				continue
			}
			if merge3.HasMarkers(b) {
				out = append(out, filepath.ToSlash(filepath.Join("skills", s, rel)))
			}
		}
	}
	return out
}

// filesUnder lists the files under dir, relative and slash-free of .git.
func filesUnder(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if rel, err := filepath.Rel(dir, p); err == nil {
			out = append(out, rel)
		}
		return nil
	})
	return out
}

// sameTree reports whether two directories hold the same files.
func sameTree(a, b string) bool {
	fa, fb := filesUnder(a), filesUnder(b)
	if len(fa) != len(fb) {
		return false
	}
	sort.Strings(fa)
	sort.Strings(fb)
	for i := range fa {
		if fa[i] != fb[i] {
			return false
		}
		x, y := readOrNil(filepath.Join(a, fa[i])), readOrNil(filepath.Join(b, fb[i]))
		if x == nil || y == nil || merge3.Hash(x) != merge3.Hash(y) {
			return false
		}
	}
	return true
}

func readOrNil(p string) []byte {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	return b
}

func fileMode(p string) os.FileMode {
	if st, err := os.Stat(p); err == nil {
		return st.Mode().Perm()
	}
	if strings.HasSuffix(p, ".sh") {
		return 0o755
	}
	return 0o644
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func short(c string) string {
	if len(c) > 7 {
		return c[:7]
	}
	if c == "" {
		return "local"
	}
	return c
}

// keepWithStricterRisk is the operator's skill.toml (ours) with the pack's
// risk (theirs) set in it when the pack's is stricter. raised is nil when
// ours is already at least as strict. The risk line is rewritten in place
// (or added before the first table), so comments and the rest of the file
// stay; the result must parse and carry the new risk, else an error.
func keepWithStricterRisk(ours, theirs []byte) (raised []byte, risk string, err error) {
	var o, t skillDefaults
	if err := toml.Unmarshal(theirs, &t); err != nil || t.Risk == "" {
		return nil, "", nil
	}
	risk = t.Risk
	if err := toml.Unmarshal(ours, &o); err != nil {
		return nil, risk, fmt.Errorf("your copy does not parse (%v)", err)
	}
	have := firstNonEmpty(o.Risk, "low")
	if skill.StricterRisk(have, t.Risk) == have {
		return nil, risk, nil
	}
	line := "risk = " + strconv.Quote(t.Risk)
	lines := strings.SplitAfter(string(ours), "\n")
	at, replace := -1, false
	for i, l := range lines {
		trim := strings.TrimSpace(l)
		if strings.HasPrefix(trim, "[") {
			if at < 0 {
				at = i
			}
			break
		}
		if k, _, ok := strings.Cut(trim, "="); ok && strings.TrimSpace(k) == "risk" {
			at, replace = i, true
			break
		}
	}
	switch {
	case replace:
		lines[at] = line + "\n"
	case at >= 0:
		lines = slices.Insert(lines, at, line+"\n")
	default:
		if n := len(lines); n > 0 && !strings.HasSuffix(lines[n-1], "\n") && lines[n-1] != "" {
			lines[n-1] += "\n"
		}
		lines = append(lines, line+"\n")
	}
	out := []byte(strings.Join(lines, ""))
	var check skillDefaults
	if err := toml.Unmarshal(out, &check); err != nil || check.Risk != t.Risk {
		return nil, risk, fmt.Errorf("its risk line could not be set automatically")
	}
	return out, risk, nil
}
