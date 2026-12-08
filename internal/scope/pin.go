package scope

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Pin holds the state of a few engine-owned paths that Take skips, so a run
// cannot leave a change there. They are skipped because the engine itself
// writes them (.git, the staged toolchain, the counter files under memory/),
// but each one is something the engine or a later run executes or trusts:
// a hook or filter driver in .git/config, a binary on omp's PATH, a counter
// that gates max_daily_actions. The runner pins them before omp starts and
// restores them as soon as it exits, before the engine runs git or writes its
// own state.
type Pin struct {
	root   string
	paths  []string
	before Snapshot
	backup *Backup // nil when the pin keeps no copy
}

// PinPaths snapshots paths (slash form, relative to root; a file or a
// directory tree) under root. With keep, the pinned files are copied outside
// the workspace and Restore puts back exactly what was pinned. Without it no
// copy is made and Restore removes whatever changed instead: a toolchain
// binary is too large to copy on every run, and a removed one is simply
// staged again from its recipe the next time a skill needs it. Such a pin
// also reads no file: each one is recorded by its identity (see statID), so
// pinning a staged toolchain of tens of thousands of files around every omp
// call stays cheap.
func PinPaths(root string, paths []string, keep bool) (*Pin, error) {
	snap, err := takePaths(root, paths, !keep)
	if err != nil {
		return nil, err
	}
	p := &Pin{root: root, paths: paths, before: snap}
	if !keep {
		return p, nil
	}
	base, err := os.MkdirTemp("", "aeon-pin-")
	if err != nil {
		return nil, err
	}
	p.backup = &Backup{dir: base}
	for rel, sum := range snap {
		if _, ok := pinnedPerm(sum); !ok {
			continue
		}
		if err := copyFile(filepath.Join(root, filepath.FromSlash(rel)), filepath.Join(base, filepath.FromSlash(rel))); err != nil {
			p.Close()
			return nil, err
		}
	}
	return p, nil
}

// Before returns a pinned file's bytes as they were when it was pinned. ok is
// false when the file did not exist then, was not a regular file, or the pin
// keeps no copy.
func (p *Pin) Before(rel string) ([]byte, bool) {
	if p == nil || p.backup == nil {
		return nil, false
	}
	if _, ok := pinnedPerm(p.before[rel]); !ok {
		return nil, false
	}
	b, err := p.backup.Read(rel)
	return b, err == nil
}

// Restore undoes every change made under the pinned paths since PinPaths and
// returns each one as "kind:path", the form Violations uses. The list is
// returned even when an undo fails, so the caller still records the change.
func (p *Pin) Restore() ([]string, error) {
	if p == nil {
		return nil, nil
	}
	after, err := takePaths(p.root, p.paths, p.backup == nil)
	if err != nil {
		return nil, err
	}
	changes := Diff(p.before, after, nil)
	if len(changes) == 0 {
		return nil, nil
	}
	undone := Violations(changes)
	if p.backup == nil {
		return undone, dropChanges(p.root, changes)
	}
	result := RevertWithOptions(p.root, p.backup, p.before, changes, RevertOptions{})
	// A restored file is written with a default mode and a modified one keeps
	// whatever mode the run gave it, so put the pinned mode back: a hook
	// must not stay executable, nor a pinned binary lose its x bit.
	for _, c := range changes {
		perm, ok := pinnedPerm(p.before[c.Path])
		if !ok || c.Kind == "added" {
			continue
		}
		abs := filepath.Join(p.root, filepath.FromSlash(c.Path))
		if info, err := os.Lstat(abs); err == nil && info.Mode().IsRegular() && info.Mode().Perm() != perm {
			if err := os.Chmod(abs, perm); err != nil {
				result = errors.Join(result, err)
			}
		}
	}
	return undone, result
}

// Close removes the pin's private copy. Safe on a nil Pin.
func (p *Pin) Close() {
	if p != nil {
		CleanupSnap(p.backup)
	}
}

// dropChanges removes every added or modified entry, deepest first, without
// following a link. A deleted entry stays deleted.
func dropChanges(root string, changes []Change) error {
	var drop []string
	for _, c := range changes {
		if c.Kind != "deleted" {
			drop = append(drop, c.Path)
		}
	}
	sort.Slice(drop, func(i, j int) bool { return len(drop[i]) > len(drop[j]) })
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	var result error
	for _, rel := range drop {
		if err := removeIn(r, root, filepath.FromSlash(rel)); err != nil {
			result = errors.Join(result, fmt.Errorf("drop %s: %w", rel, err))
		}
	}
	return result
}

// takePaths snapshots each path under root the way Take does, plus each
// file's mode, which Take ignores but which matters for a hook or a binary.
// Nothing is followed: a parent of a pinned path that is not a real directory
// (a symlink a run swapped in for .git or .omp) is recorded as itself, so
// swapping it in, out or around shows up as a change and is undone, and the
// walk never reaches through it. A special file (a FIFO) is recorded but
// never opened, so it cannot hang the snapshot. With byStat a regular file
// is recorded by its identity rather than its hash.
func takePaths(root string, paths []string, byStat bool) (Snapshot, error) {
	out := Snapshot{}
	for _, rel := range paths {
		rel = strings.Trim(filepath.ToSlash(filepath.Clean(rel)), "/")
		parts := strings.Split(rel, "/")
		reached := true
		for i := 1; i < len(parts); i++ {
			parent := strings.Join(parts[:i], "/")
			info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(parent)))
			if err != nil {
				reached = false
				break
			}
			if !info.IsDir() {
				if err := record(out, root, parent, info, byStat); err != nil {
					return nil, err
				}
				reached = false
				break
			}
		}
		if !reached {
			continue
		}
		start := filepath.Join(root, filepath.FromSlash(rel))
		if _, err := os.Lstat(start); err != nil {
			continue // absent: anything created here later is a change
		}
		err := filepath.WalkDir(start, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			r, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			return record(out, root, filepath.ToSlash(r), info, byStat)
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// record adds one entry to a pin snapshot: "dir", a link target, a special type,
// or a regular file's hash (with byStat, its identity) and mode.
func record(out Snapshot, root, rel string, info fs.FileInfo, byStat bool) error {
	abs := filepath.Join(root, filepath.FromSlash(rel))
	switch {
	case info.IsDir():
		out[rel] = "dir"
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(abs)
		if err != nil {
			return err
		}
		out[rel] = linkPrefix + target
	case info.Mode().IsRegular():
		if byStat {
			if id, ok := statID(info); ok {
				out[rel] = id + permSep + strconv.FormatUint(uint64(info.Mode().Perm()), 8)
				return nil
			}
		}
		sum, special, err := hashFile(abs)
		if err != nil {
			return err
		}
		if special {
			out[rel] = sum // swapped for a special file since the walk
			return nil
		}
		out[rel] = sum + permSep + strconv.FormatUint(uint64(info.Mode().Perm()), 8)
	default:
		out[rel] = specialSum(info.Mode())
	}
	return nil
}

// permSep separates a pinned file's hash from its octal mode.
const permSep = ":mode="

// pinnedPerm returns the mode recorded for a pinned regular file, and false
// for any other entry.
func pinnedPerm(sum string) (fs.FileMode, bool) {
	i := strings.LastIndex(sum, permSep)
	if i < 0 || strings.HasPrefix(sum, linkPrefix) {
		return 0, false
	}
	n, err := strconv.ParseUint(sum[i+len(permSep):], 8, 32)
	if err != nil {
		return 0, false
	}
	return fs.FileMode(n), true
}
