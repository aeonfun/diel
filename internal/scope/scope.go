package scope

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// Snapshot maps a slash-relative path to its sha256, "dir", a linkPrefix
// target, or a specialPrefix type. A regular file or directory entry may carry
// its permission bits after a modeSep ("<sha256>@0755", "dir@0755"); an entry
// without them is a bare sum and compares by content alone.
type Snapshot map[string]string

// modeSep separates the content sum from the permission bits in a Snapshot
// entry. Neither a hex sum nor "dir" contains it.
const modeSep = "@"

// modeMask selects the bits a snapshot records: permissions plus setuid,
// setgid and sticky, in their unix values.
const modeMask fs.FileMode = 0o7777

// unixBits is the chmod form of m's permission, setuid, setgid and sticky bits.
func unixBits(m fs.FileMode) fs.FileMode {
	bits := m.Perm()
	if m&fs.ModeSetuid != 0 {
		bits |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		bits |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		bits |= 0o1000
	}
	return bits
}

// goMode is the inverse of unixBits, for os.Chmod.
func goMode(bits fs.FileMode) fs.FileMode {
	m := bits.Perm()
	if bits&0o4000 != 0 {
		m |= fs.ModeSetuid
	}
	if bits&0o2000 != 0 {
		m |= fs.ModeSetgid
	}
	if bits&0o1000 != 0 {
		m |= fs.ModeSticky
	}
	return m
}

func modeSuffix(bits fs.FileMode) string {
	return fmt.Sprintf("%s%04o", modeSep, uint64(bits&modeMask))
}

// withMode appends info's mode bits to a content sum. Windows has no unix
// permission bits to track, so it records bare sums.
func withMode(sum string, info fs.FileInfo) string {
	if runtime.GOOS == "windows" {
		return sum
	}
	return sum + modeSuffix(unixBits(info.Mode()))
}

// splitMode separates a regular file or directory entry into its content sum
// and recorded mode bits. ok is false when the entry carries none (a bare sum)
// and for link and special entries, which never do.
func splitMode(entry string) (sum string, bits fs.FileMode, ok bool) {
	if strings.HasPrefix(entry, linkPrefix) || strings.HasPrefix(entry, specialPrefix) {
		return entry, 0, false
	}
	i := strings.LastIndex(entry, modeSep)
	if i < 0 {
		return entry, 0, false
	}
	n, err := strconv.ParseUint(entry[i+1:], 8, 16)
	if err != nil || n > uint64(modeMask) {
		return entry, 0, false
	}
	return entry[:i], fs.FileMode(n), true
}

// IsDir reports whether a Snapshot entry is a directory.
func IsDir(entry string) bool {
	sum, _, _ := splitMode(entry)
	return sum == "dir"
}

// ContentSum is the entry without its mode bits: the sha256 of a regular file.
func ContentSum(entry string) string {
	sum, _, _ := splitMode(entry)
	return sum
}

// WithContent returns entry with its content sum replaced by sum and its mode
// bits kept, for a caller that rewrote the file in place.
func WithContent(entry, sum string) string {
	_, bits, ok := splitMode(entry)
	if !ok {
		return sum
	}
	return sum + modeSuffix(bits)
}

// sameEntry reports whether two snapshot entries describe the same state. Mode
// bits count only when both sides carry them and the entry is a regular file:
// a bare sum has no mode to disagree with, and a directory's mode is recorded
// to restore a deleted one, not to flag a chmod, which would make every tool
// that touches a directory's mode a scope violation.
func sameEntry(a, b string) bool {
	as, am, aok := splitMode(a)
	bs, bm, bok := splitMode(b)
	if as != bs {
		return false
	}
	return as == "dir" || !aok || !bok || am == bm
}

// Backup holds a private copy of a workspace snapshot's file contents,
// created by Persist outside the workspace root - not under .aeon/, which
// a skill's own writes are neither reverted nor flagged for (a separate,
// known gap). A skill under scope enforcement, hostile or merely careless,
// therefore has no path to reach it: Revert can only undo what it can still
// read.
//
// A backup made by PersistVault keeps no tree of its own: it reads each file
// from a content-addressed Vault by the sum its snapshot entry records.
type Backup struct {
	dir   string
	vault Vault
	snap  Snapshot
}

// Read returns one original file's bytes from the backup. rel is a
// workspace-relative snapshot path; Backup never exposes its own root to
// callers, and rejects any path that would escape it.
func (b *Backup) Read(rel string) ([]byte, error) {
	if b == nil || (b.dir == "" && b.vault == "") {
		return nil, fmt.Errorf("no snapshot backup")
	}
	clean := filepath.Clean(rel)
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("invalid snapshot path %q", rel)
	}
	if b.vault != "" {
		entry, ok := b.snap[filepath.ToSlash(clean)]
		if !ok {
			return nil, fmt.Errorf("%s: %w", rel, fs.ErrNotExist)
		}
		return b.vault.read(ContentSum(entry))
	}
	return os.ReadFile(filepath.Join(b.dir, clean))
}

func Take(root string) (Snapshot, error) {
	out := Snapshot{}
	return out, walkInto(out, root, root)
}

func walkInto(out Snapshot, root, start string) error {
	return walkIndexed(&Index{Snap: out}, nil, root, start)
}

// TakeUnder is Take restricted to paths (slash form, relative to root; a file
// or a directory tree): the entries Take would record under them, without
// walking the rest of the workspace. A path that does not exist adds nothing.
func TakeUnder(root string, paths []string) (Snapshot, error) {
	out := Snapshot{}
	for _, rel := range paths {
		rel = strings.Trim(filepath.ToSlash(filepath.Clean(rel)), "/")
		if rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
			continue
		}
		start := filepath.Join(root, filepath.FromSlash(rel))
		if _, err := os.Lstat(start); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		if err := walkInto(out, root, start); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// walkIndexed records each entry from start down into idx.Snap, keyed by its
// path relative to root; root itself is not an entry. With idx.Stats set it
// also records each regular file's identity, and reuses prev's sum for one
// whose identity is unchanged (see Index).
func walkIndexed(idx *Index, prev *Index, root, start string) error {
	out := idx.Snap
	return filepath.WalkDir(start, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if skip(root, rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			out[rel] = withMode("dir", info)
			return nil
		}
		// WalkDir does not follow symlinks, but hashing one would: a link to a
		// directory fails with "is a directory" and aborts the whole snapshot,
		// and a link out of the workspace would hash foreign content. Record
		// the link's own target instead, so adding, retargeting or removing a
		// link still shows up as a change.
		if d.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			out[rel] = linkPrefix + target
			return nil
		}
		// A FIFO, socket or device is recorded by type and never opened:
		// reading a FIFO with no writer blocks the snapshot forever, and a
		// device can be endless. Diff flags a new one as a violation.
		if !d.Type().IsRegular() {
			out[rel] = specialSum(d.Type())
			return nil
		}
		// The identity is read before the hash, so a write during the hash
		// leaves a newer identity than the one recorded and is hashed again.
		info, err := d.Info()
		if err != nil {
			return err
		}
		id := ""
		if idx.Stats != nil {
			var sum string
			if id, sum = prev.reuse(rel, info); sum != "" {
				out[rel] = withMode(sum, info)
				idx.Stats[rel] = id
				return nil
			}
		}
		sum, special, err := hashFile(path)
		if err != nil {
			return err
		}
		if special {
			out[rel] = sum
			return nil
		}
		out[rel] = withMode(sum, info)
		if id != "" {
			idx.Stats[rel] = id
		}
		return nil
	})
}

// linkPrefix marks a Snapshot entry that is a symlink; the rest is its target.
const linkPrefix = "link:"

// specialPrefix marks a Snapshot entry that is not a directory, regular file
// or symlink; the rest names its type. It holds no content and is never
// backed up or restored.
const specialPrefix = "special:"

// specialSum is the Snapshot entry for a special file of the given mode.
func specialSum(mode fs.FileMode) string {
	switch {
	case mode&fs.ModeNamedPipe != 0:
		return specialPrefix + "fifo"
	case mode&fs.ModeSocket != 0:
		return specialPrefix + "socket"
	case mode&fs.ModeCharDevice != 0:
		return specialPrefix + "chardev"
	case mode&fs.ModeDevice != 0:
		return specialPrefix + "device"
	}
	return specialPrefix + "irregular"
}

// IsSpecial reports whether a Snapshot entry is a special file (see specialPrefix).
func IsSpecial(sum string) bool { return strings.HasPrefix(sum, specialPrefix) }

// LinkTarget reports whether a Snapshot entry is a symlink and returns its target.
func LinkTarget(sum string) (string, bool) {
	if strings.HasPrefix(sum, linkPrefix) {
		return strings.TrimPrefix(sum, linkPrefix), true
	}
	return "", false
}

// RestoreLink puts back a symlink at rel under root pointing at target,
// replacing whatever is there now. Its parent directories are restored with
// RestoreDir first, so a parent the run swapped for a link is not followed.
func RestoreLink(root, rel, target string) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	name := filepath.FromSlash(rel)
	if err := restoreDirIn(r, filepath.Dir(name), nil); err != nil {
		return err
	}
	if err := removeIn(r, root, name); err != nil {
		return err
	}
	return os.Symlink(target, filepath.Join(root, name))
}

// RestoreDir puts back a real directory at rel under root, and makes every
// parent of it a real directory too. A run can delete a tracked directory and
// put a symlink in its place; os.MkdirAll would follow that link, keep it, and
// let the restore write the directory's files wherever it points, outside the
// workspace (#352). Each component is checked with Lstat inside an os.Root
// instead, and anything that is not a real directory is removed and replaced.
// The os.Root also refuses to resolve any path out of root, so a link swapped
// in after the check still cannot carry a write outside the workspace.
func RestoreDir(root, rel string) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	return restoreDirIn(r, filepath.FromSlash(rel), nil)
}

// Remove removes rel under root, a whole tree when it is a directory, without
// following a symlink at rel. Every parent of rel below root must be a real
// directory: a symlink there is reported, not followed. A missing rel is not
// an error.
func Remove(root, rel string) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	name := filepath.Clean(filepath.FromSlash(rel))
	for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) {
		info, err := r.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("remove %s: %s is not a directory", rel, filepath.ToSlash(dir))
		}
	}
	return removeIn(r, root, name)
}

// EnsureDir is RestoreDir for a directory the engine is about to write into:
// it makes rel and every parent of it a real directory and returns each path
// (slash form, relative to root) where it had to remove a symlink or other
// non-directory first, so the caller can record it as a scope violation.
func EnsureDir(root, rel string) ([]string, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var replaced []string
	err = restoreDirIn(r, filepath.FromSlash(rel), collect(&replaced))
	return replaced, err
}

// RestoreFile puts back a regular file at rel under root holding data. Parent
// directories are restored with RestoreDir first, and a symlink now at rel is
// removed rather than written through. An existing regular file with a single
// link is truncated in place, so it keeps its mode, as os.WriteFile would; a
// hard link is replaced by a new file instead (see writeRegularIn).
func RestoreFile(root, rel string, data []byte) error {
	_, err := WriteFileNoFollow(root, rel, data)
	return err
}

// RestoreFileMode is RestoreFile for a file whose snapshot entry records its
// mode: the file ends up with that mode, including when it still exists with
// the right bytes and a different mode, or was made unwritable by the run. An
// entry without a mode behaves as RestoreFile. Neither the write nor the chmod
// goes through a symlink or a hard link the run put at rel: such an entry is
// replaced by a new file, so a file outside the workspace that rel was linked
// to keeps its bytes and its mode.
func RestoreFileMode(root, rel string, data []byte, entry string) error {
	_, bits, ok := splitMode(entry)
	if !ok {
		return RestoreFile(root, rel, data)
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	name := filepath.FromSlash(rel)
	if err := restoreDirIn(r, filepath.Dir(name), nil); err != nil {
		return err
	}
	if err := ownerWritableIn(r, name); err != nil {
		return err
	}
	mode := goMode(bits)
	f, err := openWritableIn(r, name, mode.Perm(), nil)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	// Chmod after the write, so the kernel does not clear a setuid bit, and
	// through the descriptor, so it lands on the file just written.
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// ownerWritableIn adds owner write to name when it is a regular file with a
// single link that lacks it, so a file the run made read-only, in a directory
// the engine cannot write to, is still restored in place. The chmod goes
// through a descriptor checked to be that same file, so it never lands on a
// symlink's target or on a file name is hard linked to. Anything else is left
// for openWritableIn to replace.
func ownerWritableIn(r *os.Root, name string) error {
	info, err := r.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o200 != 0 || sharedInode(info) {
		return nil
	}
	f, err := r.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	got, err := f.Stat()
	if err != nil || !got.Mode().IsRegular() || !os.SameFile(info, got) || sharedInode(got) {
		return nil
	}
	return f.Chmod(got.Mode().Perm() | 0o200)
}

// RestoreDirMode is RestoreDir that also gives rel the mode its snapshot entry
// records. A recorded mode without owner rwx is applied with it added: the
// directory's own files are restored after it, and a directory the engine
// cannot write into would fail them.
func RestoreDirMode(root, rel, entry string) error {
	if err := RestoreDir(root, rel); err != nil {
		return err
	}
	_, bits, ok := splitMode(entry)
	if !ok {
		return nil
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	return r.Chmod(filepath.FromSlash(rel), goMode(bits|0o700))
}

// modeOf returns the permission bits of rel's copy in the backup.
func (b *Backup) modeOf(rel string) (fs.FileMode, bool) {
	if b != nil && b.vault != "" {
		_, bits, ok := splitMode(b.snap[filepath.ToSlash(filepath.Clean(rel))])
		return bits, ok
	}
	if b == nil || b.dir == "" {
		return 0, false
	}
	info, err := os.Stat(filepath.Join(b.dir, filepath.Clean(rel)))
	if err != nil {
		return 0, false
	}
	return unixBits(info.Mode()) & modeMask, true
}

// WriteFileNoFollow writes data to rel under root without following a symlink
// at rel or at any parent of it below root. It is how the engine writes into a
// tree a run could also write (output/<skill>/, a restored path): a symlink a
// skill planted there must not carry the engine's write anywhere else.
// Anything that is not a real directory where a parent belongs, and anything
// that is not a regular file at rel, is removed first; each removed path
// (slash form, relative to root) is returned so the caller can record it as a
// scope violation. The write goes through an os.Root, so a link swapped in
// after the check still cannot carry it outside root.
func WriteFileNoFollow(root, rel string, data []byte) ([]string, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var replaced []string
	err = writeRegularIn(r, filepath.FromSlash(rel), data, 0o644, collect(&replaced))
	return replaced, err
}

// ErrNotRegular is returned by ReadFileNoFollow for a path that is a symlink,
// sits under one, or is not a regular file.
var ErrNotRegular = errors.New("not a regular file")

// ReadFileNoFollow reads rel under root only when it is a regular file and
// every parent of it below root is a real directory. The engine reads a file a
// run could have replaced (a skill's latest.md) this way, so a symlink to a
// file elsewhere is never read back as the skill's output.
func ReadFileNoFollow(root, rel string) ([]byte, fs.FileInfo, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()
	name := filepath.Clean(filepath.FromSlash(rel))
	parts := strings.Split(name, string(filepath.Separator))
	cur := ""
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		info, err := r.Lstat(cur)
		if err != nil {
			return nil, nil, err
		}
		if last := i == len(parts)-1; (!last && !info.IsDir()) || (last && !info.Mode().IsRegular()) {
			return nil, nil, fmt.Errorf("%s: %w", rel, ErrNotRegular)
		}
	}
	f, err := r.Open(name)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s: %w", rel, ErrNotRegular)
	}
	data, err := io.ReadAll(f)
	return data, info, err
}

// writeRegularIn writes data to name inside r as a regular file, making its
// parents real directories first and removing a non-regular entry at name.
// perm applies only to a file it creates; an existing regular file with a
// single link is truncated in place and keeps its mode. A regular file with
// more links (a hard link the run made to a file elsewhere, maybe outside the
// workspace) is replaced by a new file with its mode, so the write never
// reaches the other names of that file. onReplace, when set, is told each
// root-relative path it removed that was not a regular file.
func writeRegularIn(r *os.Root, name string, data []byte, perm fs.FileMode, onReplace func(string)) error {
	f, err := openWritableIn(r, name, perm, onReplace)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// openWritableIn returns name inside r opened for writing and empty, as
// writeRegularIn describes. An existing file is truncated only once its
// descriptor is checked to be the same single-link regular file the Lstat
// saw; anything else is removed and created afresh with O_EXCL, which never
// follows a symlink, so a link swapped in after the check is not written
// through either.
func openWritableIn(r *os.Root, name string, perm fs.FileMode, onReplace func(string)) (*os.File, error) {
	if err := restoreDirIn(r, filepath.Dir(name), onReplace); err != nil {
		return nil, err
	}
	info, err := r.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return createRegularIn(r, name, perm, false)
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		// Remove, not RemoveAll: a directory the run left here still fails
		// the restore, as it always did, instead of losing its contents.
		if err := r.Remove(name); err != nil {
			return nil, err
		}
		if onReplace != nil {
			onReplace(name)
		}
		return createRegularIn(r, name, perm, false)
	}
	if !sharedInode(info) {
		f, err := r.OpenFile(name, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			got, err := f.Stat()
			if err == nil && got.Mode().IsRegular() && os.SameFile(info, got) && !sharedInode(got) {
				if err := f.Truncate(0); err != nil {
					f.Close()
					return nil, err
				}
				return f, nil
			}
			f.Close()
		}
	}
	// A hard link, a file swapped since the Lstat, or one that cannot be
	// opened for writing: unlink this name and write a new file. Other
	// names of the old file keep their bytes and mode.
	if err := r.Remove(name); err != nil {
		return nil, err
	}
	return createRegularIn(r, name, info.Mode().Perm(), true)
}

// createRegularIn creates name inside r with O_EXCL, failing on anything that
// appeared there, and opens it for writing. exact applies perm past the
// umask, for a file that replaces one with that mode.
func createRegularIn(r *os.Root, name string, perm fs.FileMode, exact bool) (*os.File, error) {
	f, err := r.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return nil, err
	}
	if exact {
		if err := f.Chmod(perm); err != nil {
			f.Close()
			return nil, err
		}
	}
	return f, nil
}

// collect returns an onReplace callback that appends each path, in slash
// form, to out.
func collect(out *[]string) func(string) {
	return func(name string) { *out = append(*out, filepath.ToSlash(name)) }
}

// restoreDirIn makes name, a root-relative path, and each of its parents a
// real directory inside r. onReplace, when set, is told each root-relative
// path where it removed something that was not a directory.
func restoreDirIn(r *os.Root, name string, onReplace func(string)) error {
	name = filepath.Clean(name)
	if name == "." {
		return nil
	}
	cur := ""
	for _, part := range strings.Split(name, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		info, err := r.Lstat(cur)
		switch {
		case err == nil && info.IsDir():
			continue
		case err == nil:
			// A symlink or file sits where the directory belongs.
			if err := r.Remove(cur); err != nil {
				return err
			}
			if onReplace != nil {
				onReplace(cur)
			}
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
		if err := r.Mkdir(cur, 0o755); err != nil {
			if !errors.Is(err, fs.ErrExist) {
				return err
			}
			// Something was created here since the Lstat: accept it only if
			// it is a real directory.
			if info, err := r.Lstat(cur); err != nil || !info.IsDir() {
				return fmt.Errorf("restore %s: not a directory", cur)
			}
		}
	}
	return nil
}

// removeIn removes name inside r without following it if it is a link. A real
// directory is removed with its contents; its parents were already restored
// as real directories, so the removal stays inside root.
func removeIn(r *os.Root, root, name string) error {
	info, err := r.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		return os.RemoveAll(filepath.Join(root, name))
	}
	return r.Remove(name)
}

// skipTop are the top-level trees and files Take never records: the engine
// writes them itself, and runGuard pins and restores them around each omp
// invocation instead.
var skipTop = []string{".git", ".aeon", ".omp", "aeon", "aeon.exe"}

// skipFiles are the engine's own counters under memory/ (see skipTop).
var skipFiles = []string{"memory/cron-state.json", "memory/grant-usage.json", "memory/provider-pause.json", "memory/provider-alerts.json"}

func skip(root, rel string) bool {
	top, _, _ := strings.Cut(rel, "/")
	for _, name := range skipTop {
		if sameName(root, top, name) {
			return true
		}
	}
	for _, name := range skipFiles {
		if sameName(root, rel, name) {
			return true
		}
	}
	return false
}

// sameName reports whether rel, a path under root, is the protected path name.
// A differently cased spelling counts only when the filesystem resolves both
// to the same entry: on a case-insensitive one (APFS) a run can rename .git to
// .GIT or memory/grant-usage.json to memory/Grant-Usage.json and still have
// the engine's own tree or counters, which the scope check must not then see
// as a new path and revert. On a case-sensitive filesystem .GIT is a separate
// tree, checked like any other. strings.EqualFold folds case without the
// special cases of strings.ToLower, which maps a Turkish dotted I to a plain i
// (.gİt to .git) and so would hide a new tree no filesystem treats as .git.
func sameName(root, rel, name string) bool {
	if rel == name {
		return true
	}
	if !strings.EqualFold(rel, name) {
		return false
	}
	a, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return false
	}
	b, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name)))
	return err == nil && os.SameFile(a, b)
}

// hashFile returns the sha256 of the regular file at path. The walk already
// classified path as regular, but something can swap it for a FIFO before the
// open, so it is opened without blocking and checked: a path that is no longer
// a regular file returns its specialSum, with special true, unread.
func hashFile(path string) (sum string, special bool, err error) {
	f, info, err := openRegular(path)
	if errors.Is(err, ErrNotRegular) {
		return specialSum(info.Mode()), true, nil
	}
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", false, err
	}
	return hex.EncodeToString(h.Sum(nil)), false, nil
}

// openRegular opens path for reading only if it is a regular file. O_NONBLOCK
// keeps the open itself from waiting on a FIFO with no writer (it has no
// effect on reading a regular file); the opened file is then checked, so a
// FIFO, device or socket is closed unread and returned as ErrNotRegular with
// its info. A symlink is followed, as os.Open would.
func openRegular(path string) (*os.File, fs.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		// A socket cannot be opened at all (ENXIO); report it by type too.
		if info, serr := os.Stat(path); serr == nil && !info.Mode().IsRegular() && !info.IsDir() {
			return nil, info, fmt.Errorf("%s: %w", path, ErrNotRegular)
		}
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, info, fmt.Errorf("%s: %w", path, ErrNotRegular)
	}
	return f, info, nil
}

func Allowed(writeScope, skill, runID string) []string {
	own := []string{
		"memory/skills/" + skill,
		"memory/" + skill,
		"output/" + skill,
		"memory/events/" + runID + ".json",
		"memory/logs",
	}
	if Broad(writeScope) {
		return []string{"."}
	}
	switch writeScope {
	case "", "own-memory":
		return own
	case "none":
		return nil
	case "shared-memory":
		return append(own, "memory/MEMORY.md", "memory/topics", "memory/candidates")
	case "skills":
		// A skill and the helper scripts it shells out to are one authoring
		// unit, so skills scope also grants scripts/ (both are proposal-routed
		// mutations - see IsMutation).
		return append(own, "skills", "scripts", "memory/proposals")
	case "config":
		return append(own, "aeon.toml", "memory/proposals")
	case "global-instructions":
		return append(own, "AGENTS.md", "STRATEGY.md", "soul", "memory/proposals")
	default:
		return own
	}
}

// Broad reports whether writeScope lets a run write anywhere in the workspace
// (Allowed returns ["."] for it) rather than a fixed list of paths.
func Broad(writeScope string) bool {
	switch writeScope {
	case "workspace", "external", "computer-use":
		return true
	default:
		return false
	}
}

// IsMutation reports whether path is part of the agent's own instruction and
// config surface: aeon.toml, AGENTS.md, STRATEGY.md, soul/, skills/ and
// scripts/. A write there is a self-modification under every scope, even one
// permissions.write grants, so it is always restored and routed through the
// proposal flow. MutationFilter builds the full per-run rule on top of it.
func IsMutation(path string) bool {
	path = strings.TrimPrefix(filepath.ToSlash(path), "./")
	switch {
	case path == "aeon.toml" || strings.HasPrefix(path, "aeon.toml/"):
		return true
	case path == "AGENTS.md" || path == "STRATEGY.md":
		return true
	case path == "soul" || strings.HasPrefix(path, "soul/"):
		return true
	case path == "skills" || strings.HasPrefix(path, "skills/"):
		return true
	case path == "scripts" || strings.HasPrefix(path, "scripts/"):
		// Helper executables a skill shells out to. Executing them is an
		// unrestricted read; rewriting one is a self-modification that must
		// route through the proposal/PR flow like a skill or soul edit.
		return true
	default:
		return false
	}
}

// runState reports whether path is under memory/ or output/, the trees a run
// keeps its own state, ledger and deliverables in.
func runState(path string) bool {
	path = strings.TrimPrefix(filepath.ToSlash(path), "./")
	for _, root := range []string{"memory", "output"} {
		if path == root || strings.HasPrefix(path, root+"/") {
			return true
		}
	}
	return false
}

// MutationFilter returns the rule that picks which of a run's allowed writes
// are self-modifications: saved under memory/proposals/<run>/, restored in the
// checkout and offered as a proposal PR instead of being published directly.
//
// The narrow scopes (none, own-memory, shared-memory, skills, config,
// global-instructions) can only write the paths Allowed lists, so IsMutation
// is the whole rule for them. The broad scopes (see Broad) can write anywhere,
// so there the rule flips: every write is a mutation unless it lands in the
// run-state trees (memory/, output/) or under a path the run was explicitly
// granted. That covers the workspace's code, build and release inputs (go.mod,
// package.json, Makefile and the like), CI (.github/), .gitignore and any path
// added later, without a list that has to keep up with the tree.
//
// allow is the run's full allow-list. Its "." entry is the broad scope itself
// and grants nothing; every other entry (a permissions.write path, a delegated
// child's scope) is an explicit grant, and writes under it stay out of the
// proposal flow unless IsMutation claims them.
func MutationFilter(writeScope string, allow []string) func(path string) bool {
	if !Broad(writeScope) {
		return IsMutation
	}
	var granted []string
	for _, a := range allow {
		a = strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(a), "./"), "/")
		if a != "" && a != "." {
			granted = append(granted, a)
		}
	}
	return func(path string) bool {
		if IsMutation(path) {
			return true
		}
		return !runState(path) && !permitted(path, granted)
	}
}

func permitted(path string, allow []string) bool {
	path = strings.TrimPrefix(filepath.ToSlash(path), "./")
	for _, a := range allow {
		a = strings.TrimPrefix(filepath.ToSlash(a), "./")
		a = strings.TrimSuffix(a, "/")
		if a == "." || a == "" {
			return true
		}
		if path == a || strings.HasPrefix(path, a+"/") {
			return true
		}
		// Parent directories of an allowed root must stay (creating output/heartbeat
		// also creates output/).
		if strings.HasPrefix(a, path+"/") {
			return true
		}
	}
	return false
}

// Covers reports whether writing path would be permitted by allow, the same
// allow-list the runner builds from Allowed plus a skill's permissions.write
// extension. It is the exported form of the internal per-change permit check, so
// a preflight (doctor) can tell before a run whether a memory path a skill
// declares would trip a scope_violation.
func Covers(path string, allow []string) bool { return permitted(path, allow) }

type Change struct {
	Path    string
	Kind    string // added, modified, deleted
	Allowed bool
}

// Diff lists every change from before to after. A change that leaves a special
// file behind (a FIFO, socket or device; see specialPrefix) is never allowed,
// whatever the scope: a skill has no reason to publish one, and the engine
// opens files in its write scope after the run, so Revert removes it.
func Diff(before, after Snapshot, allow []string) []Change {
	seen := map[string]bool{}
	var out []Change
	for p, sum := range after {
		seen[p] = true
		old, ok := before[p]
		if !ok {
			out = append(out, Change{Path: p, Kind: "added", Allowed: !IsSpecial(sum) && permitted(p, allow)})
			continue
		}
		if !sameEntry(old, sum) {
			out = append(out, Change{Path: p, Kind: "modified", Allowed: !IsSpecial(sum) && permitted(p, allow)})
		}
	}
	for p := range before {
		if !seen[p] {
			out = append(out, Change{Path: p, Kind: "deleted", Allowed: permitted(p, allow)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func Violations(changes []Change) []string {
	var v []string
	for _, c := range changes {
		if !c.Allowed {
			v = append(v, c.Kind+":"+c.Path)
		}
	}
	return v
}

// Settled returns the workspace state Revert leaves behind: after, with every
// disallowed change put back as it was before. A special file is never
// restored, so one that was there before is absent.
func Settled(before, after Snapshot, changes []Change) Snapshot {
	out := make(Snapshot, len(after))
	for p, sum := range after {
		out[p] = sum
	}
	for _, c := range changes {
		if c.Allowed {
			continue
		}
		if sum, ok := before[c.Path]; ok && !IsSpecial(sum) {
			out[c.Path] = sum
		} else {
			delete(out, c.Path)
		}
	}
	return out
}

// Drift lists the entries under paths (slash form, relative to the root both
// snapshots were taken of) that differ between want and now, skipping any
// path ignore reports true for. Every change is disallowed: it is a write
// nothing accepted. A directory appearing or going away is not drift by
// itself (git publishes no directory, and the engine makes its own output
// dirs); every entry inside one still is.
func Drift(want, now Snapshot, paths []string, ignore func(string) bool) []Change {
	dirOrNone := func(s Snapshot, p string) bool {
		sum, ok := s[p]
		return !ok || IsDir(sum)
	}
	under := func(p string) bool {
		for _, root := range paths {
			root = strings.Trim(filepath.ToSlash(filepath.Clean(root)), "/")
			if p == root || strings.HasPrefix(p, root+"/") {
				return true
			}
		}
		return false
	}
	var out []Change
	for _, c := range Diff(want, now, nil) {
		if dirOrNone(want, c.Path) && dirOrNone(now, c.Path) {
			continue
		}
		if under(c.Path) && (ignore == nil || !ignore(c.Path)) {
			out = append(out, c)
		}
	}
	return out
}

// Revert undoes every disallowed change, restoring modified/deleted paths from
// backup. backup is nil for a caller that never persisted one (chat's settings
// turns, scoped to "config", historically only ever needed to delete an
// illegally added file) - restoring a modified/deleted path then fails with
// the same "no snapshot backup" it always would have, not a new regression.
//
// quarantine, when non-empty, is a directory the current content of every
// reverted path is copied into before it is destroyed. The workspace is still
// returned to its exact pre-run state, so a skill's illegal writes never
// persist; the copy only means the bytes are recoverable afterwards. The
// snapshot cannot tell who wrote a path - an operator editing the same
// checkout during a run is diffed as skill output and reverted with it - and
// attributing a write is not portably possible, so the fix is to stop
// destroying rather than to guess. Empty disables it and Revert deletes
// outright, which is what chat's settings turns want.
func Revert(root, quarantine string, backup *Backup, before Snapshot, changes []Change) error {
	return RevertWithOptions(root, backup, before, changes, RevertOptions{Quarantine: quarantine})
}

// RevertOptions configures recovery copies made while scope violations are
// undone. Redact runs before bytes reach the private quarantine.
type RevertOptions struct {
	Quarantine string
	Redact     func([]byte) []byte
	// OnLink, when set, is told each path where a symlink (or other entry
	// that was not a real directory or file) was removed from the quarantine
	// before a recovery copy was written there. The path is slash-relative to
	// root when the quarantine lies inside it. The quarantine sits under
	// .aeon/, which scope does not check, so a skill can plant a link
	// there ahead of the copy; the caller records it as a scope violation.
	OnLink func(path string)
}

// RevertWithOptions is Revert with redaction support for quarantined bytes.
// Quarantine failures are reported after rollback is attempted, so an I/O
// error cannot leave an illegal workspace mutation in place.
func RevertWithOptions(root string, backup *Backup, before Snapshot, changes []Change, opts RevertOptions) error {
	// Delete added illegal files first (deepest first), then restore modified/deleted from before.
	var added []Change
	var rest []Change
	for _, c := range changes {
		if c.Allowed {
			continue
		}
		if c.Kind == "added" {
			added = append(added, c)
		} else {
			rest = append(rest, c)
		}
	}
	sort.Slice(added, func(i, j int) bool { return len(added[i].Path) > len(added[j].Path) })
	q := &quarantineDir{root: root, path: opts.Quarantine, onLink: opts.OnLink}
	defer q.close()
	var result error
	// One root for every stray: a stray module cache is tens of thousands of
	// paths. A root that cannot be opened leaves the removals to report.
	var wsRoot *os.Root
	if len(added) > 0 {
		if r, err := os.OpenRoot(root); err == nil {
			wsRoot = r
			defer wsRoot.Close()
		}
	}
	for _, c := range added {
		p := filepath.Join(root, filepath.FromSlash(c.Path))
		if err := quarantinePath(q, p, c.Path, opts.Redact); err != nil {
			result = errors.Join(result, err)
		}
		if err := removeStray(wsRoot, p, c.Path, before); err != nil {
			result = errors.Join(result, err)
		}
	}
	for _, c := range rest {
		p := filepath.Join(root, filepath.FromSlash(c.Path))
		if c.Kind == "deleted" || c.Kind == "modified" {
			if c.Kind == "modified" {
				if err := quarantinePath(q, p, c.Path, opts.Redact); err != nil {
					result = errors.Join(result, err)
				}
			}
			if err := restore(backup, root, c.Path, before); err != nil {
				result = errors.Join(result, &RevertFailure{Path: c.Path, Err: err})
			}
		}
	}
	return result
}

// RevertFailure is a disallowed change Revert could not undo. Path is slash
// form, relative to the root.
type RevertFailure struct {
	Path string
	Err  error
}

func (f *RevertFailure) Error() string { return f.Err.Error() }
func (f *RevertFailure) Unwrap() error { return f.Err }

// Unreverted lists the paths of every RevertFailure inside err, including
// ones nested in joined errors.
func Unreverted(err error) []string {
	var out []string
	var walk func(error)
	walk = func(e error) {
		switch v := e.(type) {
		case nil:
		case *RevertFailure:
			out = append(out, v.Path)
		case interface{ Unwrap() []error }:
			for _, c := range v.Unwrap() {
				walk(c)
			}
		case interface{ Unwrap() error }:
			walk(v.Unwrap())
		}
	}
	walk(err)
	return out
}

// removeStray removes the added path rel (abs is its absolute form) and
// reports a RevertFailure when it is still there. A pre-existing parent that
// had to be unlocked for the removal gets its recorded mode back afterwards,
// also when the removal failed; a failure to do that is reported but is no
// RevertFailure, since the stray itself is gone. r may be nil when the root
// could not be opened: the removal is then tried as is.
func removeStray(r *os.Root, abs, rel string, before Snapshot) (err error) {
	if r != nil {
		if relock := makeRemovable(r, rel, before); relock != nil {
			defer func() {
				if rerr := relock(); rerr != nil {
					err = errors.Join(err, fmt.Errorf("revert added %s: restore the mode of its directory: %w", rel, rerr))
				}
			}()
		}
	}
	if err := os.RemoveAll(abs); err != nil {
		return &RevertFailure{Path: rel, Err: fmt.Errorf("revert added %s: %w", rel, err)}
	}
	return nil
}

// makeRemovable gives the owner write access to every directory under rel,
// plus rel's parent when the run created that too, so RemoveAll can unlink a
// stray tree whose dirs are 0555 (module caches, vendored trees, cloned
// repos). A parent that existed before the run is unlocked only through
// unlockRecordedParent, and the returned func, when not nil, puts its recorded
// mode back once the removal is done. Unlinking a file needs write on its
// directory only, so files are never chmodded: a hard link would carry the
// mode change to a file outside the workspace. Symlinks are never followed and
// errors are left for the removal itself to report.
func makeRemovable(r *os.Root, rel string, before Snapshot) (relock func() error) {
	name := filepath.FromSlash(rel)
	if parent := filepath.Dir(name); parent != "." {
		if _, existed := before[filepath.ToSlash(parent)]; !existed {
			allowWrite(r, parent)
		} else {
			relock = unlockRecordedParent(r, parent, before)
		}
	}
	var walk func(string)
	walk = func(n string) {
		info, err := r.Lstat(n)
		if err != nil || !info.IsDir() {
			return
		}
		_ = r.Chmod(n, info.Mode().Perm()|0o700)
		d, err := r.Open(n)
		if err != nil {
			return
		}
		entries, _ := d.ReadDir(-1)
		d.Close()
		for _, e := range entries {
			walk(filepath.Join(n, e.Name()))
		}
	}
	walk(name)
	return relock
}

// unlockRecordedParent makes dir, a directory the before snapshot records
// with its mode, owner-writable again when the run left it without owner
// write (a run that chmods memory/topics to 0555 after adding a stray to it),
// so the stray can be unlinked. It sets the recorded mode plus owner rwx, and
// the returned func sets the recorded mode itself. It returns nil, changing
// nothing, for a directory the snapshot does not record with a mode, one that
// is still owner-writable, and one any component of which is no longer a real
// directory: a symlink on the way is never followed. Both chmods go through
// one descriptor checked to be the directory found, so they cannot land on
// anything swapped in meanwhile. When the directory cannot be opened or the
// chmod fails, the removal fails as before and the stray is reported.
func unlockRecordedParent(r *os.Root, dir string, before Snapshot) func() error {
	entry, ok := before[filepath.ToSlash(dir)]
	if !ok || !IsDir(entry) {
		return nil
	}
	_, bits, ok := splitMode(entry)
	if !ok {
		return nil
	}
	var info fs.FileInfo
	for cur := dir; cur != "."; cur = filepath.Dir(cur) {
		got, err := r.Lstat(cur)
		if err != nil || !got.IsDir() {
			return nil
		}
		if cur == dir {
			info = got
		}
	}
	if info.Mode().Perm()&0o200 != 0 {
		return nil
	}
	f, err := r.Open(dir)
	if err != nil {
		return nil
	}
	if got, err := f.Stat(); err != nil || !got.IsDir() || !os.SameFile(info, got) {
		f.Close()
		return nil
	}
	mode := goMode(bits)
	if err := f.Chmod(mode | 0o700); err != nil {
		f.Close()
		return nil
	}
	return func() error {
		defer f.Close()
		return f.Chmod(mode)
	}
}

func allowWrite(r *os.Root, name string) {
	if info, err := r.Lstat(name); err == nil && info.IsDir() {
		_ = r.Chmod(name, info.Mode().Perm()|0o700)
	}
}

// quarantinePath copies the live content at abs into quarantine under rel,
// preserving the workspace-relative layout so a recovered tree can be diffed
// or copied straight back. A directory is recreated rather than walked - its
// files arrive as their own changes, each with its own quarantine call. A
// missing path is not an error: a deleted-then-reverted path has nothing live
// to keep.
func quarantinePath(q *quarantineDir, abs, rel string, redact func([]byte) []byte) error {
	if q.path == "" {
		return nil
	}
	info, err := os.Lstat(abs)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("quarantine %s: %w", rel, err)
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return nil
	}
	r, err := q.open()
	if err != nil {
		return fmt.Errorf("quarantine %s: %w", rel, err)
	}
	name := filepath.FromSlash(rel)
	if info.IsDir() {
		if err := restoreDirIn(r, name, q.report); err != nil {
			return fmt.Errorf("quarantine %s: %w", rel, err)
		}
		return nil
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return fmt.Errorf("quarantine %s: %w", rel, err)
	}
	if redact != nil {
		data = redact(data)
	}
	if err := writeRegularIn(r, name, data, info.Mode().Perm(), q.report); err != nil {
		return fmt.Errorf("quarantine %s: %w", rel, err)
	}
	return nil
}

// quarantineDir is Revert's recovery directory, opened on first use as an
// os.Root so no copy into it follows a symlink. When it lies inside the
// workspace (the runner's .aeon/<run>/reverted, which scope does not
// check) every directory from the workspace root down to it is made real
// first, so a skill cannot point the copy somewhere else by planting a link
// on the way.
type quarantineDir struct {
	root, path string
	onLink     func(string)
	prefix     string // workspace-relative slash path of the dir, "" outside root
	r          *os.Root
	err        error
}

func (q *quarantineDir) open() (*os.Root, error) {
	if q.r != nil || q.err != nil {
		return q.r, q.err
	}
	rel, err := filepath.Rel(q.root, q.path)
	if err == nil && rel != "." && rel != ".." && !filepath.IsAbs(rel) && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		ws, err := os.OpenRoot(q.root)
		if err != nil {
			q.err = err
			return nil, err
		}
		defer ws.Close()
		if err := restoreDirIn(ws, rel, q.reportRoot); err != nil {
			q.err = err
			return nil, err
		}
		q.prefix = filepath.ToSlash(rel)
		q.r, q.err = ws.OpenRoot(rel)
		return q.r, q.err
	}
	if err := os.MkdirAll(q.path, 0o755); err != nil {
		q.err = err
		return nil, err
	}
	q.r, q.err = os.OpenRoot(q.path)
	return q.r, q.err
}

// report is told each path removed inside the quarantine dir.
func (q *quarantineDir) report(name string) {
	if q.onLink == nil {
		return
	}
	if q.prefix != "" {
		q.onLink(q.prefix + "/" + filepath.ToSlash(name))
		return
	}
	q.onLink(filepath.Join(q.path, name))
}

// reportRoot is told each workspace-relative path removed on the way down to
// the quarantine dir.
func (q *quarantineDir) reportRoot(name string) {
	if q.onLink != nil {
		q.onLink(filepath.ToSlash(name))
	}
}

func (q *quarantineDir) close() {
	if q.r != nil {
		q.r.Close()
	}
}

func restore(backup *Backup, root, rel string, before Snapshot) error {
	sum, ok := before[rel]
	if !ok {
		return nil
	}
	if IsDir(sum) {
		return RestoreDirMode(root, rel, sum)
	}
	if target, ok := LinkTarget(sum); ok {
		return RestoreLink(root, rel, target)
	}
	if IsSpecial(sum) {
		// A special file has no content to put back and is not recreated:
		// whatever the run left in its place is removed, and a deleted one
		// stays deleted.
		r, err := os.OpenRoot(root)
		if err != nil {
			return err
		}
		defer r.Close()
		name := filepath.FromSlash(rel)
		if err := restoreDirIn(r, filepath.Dir(name), nil); err != nil {
			return err
		}
		return removeIn(r, root, name)
	}
	data, err := backup.Read(rel)
	if err != nil {
		return fmt.Errorf("cannot restore %s: %w (modified files need a snap copy)", rel, err)
	}
	if _, _, ok := splitMode(sum); !ok {
		// A bare sum records no mode; the backup copy still has the original's.
		if mode, ok := backup.modeOf(rel); ok {
			sum += modeSuffix(mode)
		}
	}
	return RestoreFileMode(root, rel, data, sum)
}

// Persist copies snap's file contents into a fresh backup outside the
// workspace root, so a skill running with write access to root cannot reach
// - and cannot delete or tamper with - the data Revert needs to undo an
// out-of-scope write. The caller must CleanupSnap it when the run settles.
func Persist(root string, snap Snapshot) (*Backup, error) {
	base, err := os.MkdirTemp("", "aeon-snap-")
	if err != nil {
		return nil, err
	}
	backup := &Backup{dir: base}
	fail := func(err error) (*Backup, error) {
		_ = os.RemoveAll(base)
		return nil, err
	}
	for rel, sum := range snap {
		if IsDir(sum) {
			if err := os.MkdirAll(filepath.Join(base, filepath.FromSlash(rel)), 0o755); err != nil {
				return fail(err)
			}
			continue
		}
		if _, ok := LinkTarget(sum); ok {
			continue // the snapshot entry itself holds everything restore needs
		}
		if IsSpecial(sum) {
			continue // never opened, never restored
		}
		dst := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return fail(err)
		}
		if err := copyFile(filepath.Join(root, filepath.FromSlash(rel)), dst); err != nil {
			return fail(err)
		}
	}
	return backup, nil
}

func copyFile(src, dst string) error {
	in, _, err := openRegular(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	inInfo, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, inInfo.Mode().Perm())
	if err != nil {
		return err
	}
	defer out.Close()
	// The create mode is masked by the umask; the backup keeps the original's.
	if err := out.Chmod(inInfo.Mode().Perm()); err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

// CleanupSnap removes a backup's temp directory. Safe on a nil backup (the
// no-Persist callers - see Revert) and on a backup Persist already cleaned up
// on failure.
func CleanupSnap(backup *Backup) {
	if backup != nil && backup.dir != "" {
		_ = os.RemoveAll(backup.dir)
	}
}
