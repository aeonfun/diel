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
	"strings"
	"time"
)

// Index is a Snapshot plus the stat identity (statID) of every regular file it
// hashed, so a later TakeIndexed can reuse a file's sum while its identity is
// unchanged instead of reading it again. Only the kernel sets the change time
// in that identity, so a write cannot keep it: a file whose bytes changed
// always has a new identity and is hashed.
type Index struct {
	Snap  Snapshot          `json:"snap"`
	Stats map[string]string `json:"stats,omitempty"`
	// At is when the walk began. A file changed less than racyWindow before
	// it may have been written again inside the timestamp granularity after
	// it was hashed, so its identity is not trusted on reuse.
	At time.Time `json:"at"`
}

const racyWindow = 2 * time.Second

// TakeIndexed is Take that records each regular file's stat identity and
// reuses prev's sum for a file whose identity matches prev's. prev must come
// from the engine (this process, or the engine-owned state dir a sandboxed run
// cannot reach), never from the workspace. A nil prev hashes every file.
func TakeIndexed(root string, prev *Index) (*Index, error) {
	idx := &Index{Snap: Snapshot{}, Stats: map[string]string{}, At: time.Now()}
	return idx, walkIndexed(idx, prev, root, root)
}

// reuse returns prev's content sum for rel when info is the identity prev
// recorded for it, or "".
func (prev *Index) reuse(rel string, info fs.FileInfo) (id, sum string) {
	id, ok := statID(info)
	if !ok {
		return "", ""
	}
	if prev == nil || prev.Stats[rel] != id {
		return id, ""
	}
	if ct, ok := changeTime(info); !ok || !ct.Before(prev.At.Add(-racyWindow)) {
		return id, ""
	}
	if s := ContentSum(prev.Snap[rel]); validSum(s) {
		return id, s
	}
	return id, ""
}

func validSum(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Vault is a content-addressed store of file bytes, named by their sha256,
// outside the workspace. A run's backup (PersistVault) copies only the files
// whose bytes are not in it yet, and survives the engine process, so the next
// run can still revert a killed run's out-of-scope writes. Every read checks
// the bytes against their name, so a damaged or planted blob fails a restore
// instead of being written into the workspace.
type Vault string

func (v Vault) blob(sum string) string {
	return filepath.Join(string(v), sum[:2], sum)
}

// PersistVault backs snap's regular files up into vault and returns the
// backup Revert reads. A file whose bytes are already there is not copied.
// A file copied whose bytes no longer match its entry (it changed since the
// walk) has its entry updated to what was saved, so the snapshot always
// describes the backup. CleanupSnap leaves a vault backup in place; PruneVault
// drops the blobs no snapshot still needs.
func PersistVault(root string, snap Snapshot, vault Vault) (*Backup, error) {
	if err := os.MkdirAll(string(vault), 0o700); err != nil {
		return nil, err
	}
	for rel, entry := range snap {
		sum := ContentSum(entry)
		if !validSum(sum) {
			continue // dir, link or special: the entry holds all restore needs
		}
		if info, err := os.Lstat(vault.blob(sum)); err == nil && info.Mode().IsRegular() {
			continue
		}
		got, err := vault.store(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, err
		}
		if got != sum {
			snap[rel] = WithContent(entry, got)
		}
	}
	return &Backup{vault: vault, snap: snap}, nil
}

// store copies the regular file at path into the vault and returns its sum.
func (v Vault) store(path string) (string, error) {
	in, _, err := openRegular(path)
	if err != nil {
		return "", err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(string(v), ".tmp-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), in); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if err := os.MkdirAll(filepath.Dir(v.blob(sum)), 0o700); err != nil {
		return "", err
	}
	return sum, os.Rename(tmp.Name(), v.blob(sum))
}

// read returns the bytes stored under sum, checked against it.
func (v Vault) read(sum string) ([]byte, error) {
	if !validSum(sum) {
		return nil, fmt.Errorf("no content sum %q", sum)
	}
	data, err := os.ReadFile(v.blob(sum))
	if err != nil {
		return nil, err
	}
	got := sha256.Sum256(data)
	if hex.EncodeToString(got[:]) != sum {
		return nil, fmt.Errorf("vault blob %s does not match its sum", sum[:12])
	}
	return data, nil
}

// OpenVault returns a backup reading snap's files from vault: the backup of a
// run that PersistVault saved and whose process is gone.
func OpenVault(vault Vault, snap Snapshot) *Backup {
	return &Backup{vault: vault, snap: snap}
}

// PruneVault removes every blob no snapshot in keep refers to, and temp files
// a killed copy left. It returns how many files it removed.
func PruneVault(vault Vault, keep ...Snapshot) (int, error) {
	want := map[string]bool{}
	for _, s := range keep {
		for _, entry := range s {
			if sum := ContentSum(entry); validSum(sum) {
				want[sum] = true
			}
		}
	}
	tops, err := os.ReadDir(string(vault))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	for _, top := range tops {
		p := filepath.Join(string(vault), top.Name())
		if strings.HasPrefix(top.Name(), ".tmp-") {
			if info, err := top.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
				if os.Remove(p) == nil {
					n++
				}
			}
			continue
		}
		if !top.IsDir() {
			continue
		}
		blobs, err := os.ReadDir(p)
		if err != nil {
			return n, err
		}
		for _, b := range blobs {
			if !want[b.Name()] && os.Remove(filepath.Join(p, b.Name())) == nil {
				n++
			}
		}
	}
	return n, nil
}
