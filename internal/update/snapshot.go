package update

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

// snapshot holds the bytes of every file under a set of workspace paths before
// an update writes, so a failed check puts each one back and removes what the
// update added.
type snapshot struct {
	ws    string
	roots []string
	files map[string]snapFile
	dirs  map[string]bool
}

type snapFile struct {
	data []byte
	mode os.FileMode
}

func takeSnapshot(ws string, roots []string) (*snapshot, error) {
	s := &snapshot{ws: ws, roots: roots, files: map[string]snapFile{}, dirs: map[string]bool{}}
	for _, r := range roots {
		for _, d := range s.dirsUnder(r) {
			s.dirs[d] = true
		}
		if err := s.walk(r, func(rel string, st os.FileInfo) error {
			b, err := os.ReadFile(filepath.Join(ws, rel))
			if err != nil {
				return err
			}
			s.files[rel] = snapFile{data: b, mode: st.Mode().Perm()}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// walk calls fn for every regular file at or under a workspace path.
func (s *snapshot) walk(root string, fn func(rel string, st os.FileInfo) error) error {
	abs := filepath.Join(s.ws, root)
	st, err := os.Lstat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !st.IsDir() {
		if st.Mode().IsRegular() {
			return fn(filepath.Clean(root), st)
		}
		return nil
	}
	return filepath.WalkDir(abs, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(s.ws, p)
		if err != nil {
			return err
		}
		return fn(rel, info)
	})
}

// dirsUnder lists the directories at or under a workspace path.
func (s *snapshot) dirsUnder(root string) []string {
	var out []string
	_ = filepath.WalkDir(filepath.Join(s.ws, root), func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			if rel, err := filepath.Rel(s.ws, p); err == nil {
				out = append(out, rel)
			}
		}
		return nil
	})
	return out
}

// restore puts the snapshot back: files it held get their old bytes, files
// that appeared under its roots since are removed.
func (s *snapshot) restore() error {
	var firstErr error
	keep := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, r := range s.roots {
		var added []string
		keep(s.walk(r, func(rel string, _ os.FileInfo) error {
			if _, ok := s.files[rel]; !ok {
				added = append(added, rel)
			}
			return nil
		}))
		for _, rel := range added {
			keep(os.Remove(filepath.Join(s.ws, rel)))
		}
		// Directories the update created (a new skill's) go too, deepest
		// first; an empty skills/<name> would otherwise read as a broken skill.
		dirs := s.dirsUnder(r)
		sort.Sort(sort.Reverse(sort.StringSlice(dirs)))
		for _, d := range dirs {
			if !s.dirs[d] {
				_ = os.Remove(filepath.Join(s.ws, d))
			}
		}
	}
	for rel, f := range s.files {
		p := filepath.Join(s.ws, rel)
		keep(os.MkdirAll(filepath.Dir(p), 0o755))
		keep(os.WriteFile(p, f.data, f.mode))
		keep(os.Chmod(p, f.mode))
	}
	return firstErr
}
