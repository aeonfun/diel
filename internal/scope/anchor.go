package scope

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"syscall"
)

// Anchors holds the identity of the engine's own top-level trees (.git,
// .aeon, .omp). Take skips them by name, so a run that renames one (to
// .GIT, or with mv .git backup) would otherwise either hide the move (the
// workspace is left without its repository) or have the scope check revert
// the tree under its new name, deleting it. The runner pins them before omp
// starts and calls Restore as soon as it exits, which finds each tree by
// identity, wherever in the workspace it now is, and puts it back.
//
// Each tree is held open while pinned, so its inode cannot be freed and reused
// by something else the run creates: a match found later is the same tree.
type Anchors struct {
	root  string
	names []string
	held  map[string]*os.File
	ids   map[string]fs.FileInfo
}

// PinAnchors records the identity of each name (a top-level entry of root)
// that is a real directory or regular file. A name that is absent, a symlink
// or anything else is not pinned.
func PinAnchors(root string, names []string) (*Anchors, error) {
	a := &Anchors{root: root, held: map[string]*os.File{}, ids: map[string]fs.FileInfo{}}
	for _, name := range names {
		p := filepath.Join(root, name)
		info, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			a.Close()
			return nil, err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			continue
		}
		f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			a.Close()
			return nil, err
		}
		held, err := f.Stat()
		if err != nil || !os.SameFile(info, held) {
			f.Close()
			a.Close()
			return nil, fmt.Errorf("pin %s: changed while it was pinned", name)
		}
		a.names = append(a.names, name)
		a.held[name] = f
		a.ids[name] = held
	}
	sort.Strings(a.names)
	return a, nil
}

// Restore puts every pinned tree the run moved back at its name and returns
// one "moved:<name>-><where it was>" violation for each. A tree is moved when
// the directory entry at its exact name is no longer it: renamed in place
// (.git to .GIT, the same entry on a case-insensitive filesystem but still a
// rename), or moved anywhere else under root. Whatever the run left at the
// name instead is first moved aside to a free <name>.displaced name, where the
// scope check sees it as a new path and reverts it. A tree that is nowhere
// under root any more (deleted, or moved out of the workspace) is left to the
// caller's other checks; it cannot be put back.
func (a *Anchors) Restore() ([]string, error) {
	if a == nil || len(a.names) == 0 {
		return nil, nil
	}
	missing, err := a.missing()
	if err != nil || len(missing) == 0 {
		return nil, err
	}
	found, err := a.locate(missing)
	var viol []string
	for _, name := range missing {
		from, ok := found[name]
		if !ok {
			continue
		}
		viol = append(viol, "moved:"+name+"->"+from)
		err = errors.Join(err, a.putBack(name, from))
	}
	return viol, err
}

// missing lists the pinned names whose exact top-level entry is not the
// pinned tree. The directory is listed rather than only stat'ed, because on a
// case-insensitive filesystem a lookup of .git also finds .GIT.
func (a *Anchors) missing() ([]string, error) {
	entries, err := os.ReadDir(a.root)
	if err != nil {
		return nil, err
	}
	present := map[string]bool{}
	for _, e := range entries {
		present[e.Name()] = true
	}
	var out []string
	for _, name := range a.names {
		if present[name] {
			if info, err := os.Lstat(filepath.Join(a.root, name)); err == nil && os.SameFile(info, a.ids[name]) {
				continue
			}
		}
		out = append(out, name)
	}
	return out, nil
}

// locate finds where each missing tree is now, as a slash path relative to
// root. Top-level entries are checked first, the cheap and usual case; only
// trees still not found are searched for in the rest of the workspace.
func (a *Anchors) locate(missing []string) (map[string]string, error) {
	found := map[string]string{}
	match := func(rel string, info fs.FileInfo) bool {
		for _, name := range missing {
			if _, ok := found[name]; !ok && os.SameFile(info, a.ids[name]) {
				found[name] = rel
				return true
			}
		}
		return false
	}
	entries, err := os.ReadDir(a.root)
	if err != nil {
		return found, err
	}
	for _, e := range entries {
		if !e.IsDir() && !e.Type().IsRegular() {
			continue
		}
		if info, err := e.Info(); err == nil {
			match(e.Name(), info)
		}
	}
	if len(found) == len(missing) {
		return found, nil
	}
	err = filepath.WalkDir(a.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// An unreadable corner of the workspace does not stop the search.
			if d != nil && d.IsDir() && p != a.root {
				return fs.SkipDir
			}
			return nil
		}
		if p == a.root || (!d.IsDir() && !d.Type().IsRegular()) {
			return nil
		}
		rel, err := filepath.Rel(a.root, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if match(filepath.ToSlash(rel), info) {
			if len(found) == len(missing) {
				return fs.SkipAll
			}
			if d.IsDir() {
				return fs.SkipDir
			}
		}
		return nil
	})
	return found, err
}

// putBack renames the tree at from back to name, after moving aside anything
// else now at name.
func (a *Anchors) putBack(name, from string) error {
	dst := filepath.Join(a.root, name)
	src := filepath.Join(a.root, filepath.FromSlash(from))
	if cur, err := os.Lstat(dst); err == nil && !os.SameFile(cur, a.ids[name]) {
		aside, err := a.freeName(name + ".displaced")
		if err != nil {
			return err
		}
		if err := os.Rename(dst, aside); err != nil {
			return fmt.Errorf("move aside %s: %w", name, err)
		}
	}
	err := os.Rename(src, dst)
	if errors.Is(err, fs.ErrPermission) && a.ids[name].IsDir() {
		// Moving a directory to another parent rewrites its .. entry, which
		// needs write permission on it; a locked .omp has none. Lend it for
		// the rename only.
		mode := a.ids[name].Mode().Perm()
		if cerr := os.Chmod(src, mode|0o200); cerr == nil {
			err = os.Rename(src, dst)
			_ = os.Chmod(filepath.Join(a.root, name), mode)
			if err != nil {
				_ = os.Chmod(src, mode)
			}
		}
	}
	if err != nil {
		return fmt.Errorf("put back %s from %s: %w", name, from, err)
	}
	return nil
}

// freeName returns an absolute path under root for base, or base with a
// number appended, that nothing occupies.
func (a *Anchors) freeName(base string) (string, error) {
	for i := 0; i < 100; i++ {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		p := filepath.Join(a.root, name)
		if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			return p, nil
		}
	}
	return "", fmt.Errorf("no free name for %s", base)
}

// Close releases the pinned trees. Safe on a nil Anchors.
func (a *Anchors) Close() {
	if a == nil {
		return
	}
	for _, f := range a.held {
		f.Close()
	}
	a.held = nil
}
