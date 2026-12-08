package omp

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"

	"github.com/aeonfun/aeon-next/internal/scope"
)

// selfBinDir returns a directory holding a single `aeon` symlink to the
// engine binary running this process, so a skill's shell can call
// `aeon <cmd>` (the `aeon tool ...` helpers, `aeon delegate`) from
// omp's bash tool. The engine is not reliably on PATH otherwise: Actions builds
// it to $RUNNER_TEMP/aeon-bin and the local launcher to
// .aeon/bin/aeon, neither on PATH, and a brew-installed copy can be a
// different version than the one running the skill.
//
// The link lives in the workspace's gitignored .aeon/ (scope enforcement
// skips it), in a subdirectory keyed by the binary's path so two engines
// running in one workspace never repoint each other's link. It is replaced by
// an atomic rename, so a concurrent run never sees it missing. Best-effort: ""
// when the workspace or the binary cannot be resolved, and the run proceeds
// with the PATH it had.
//
// The directory goes first on PATH for omp and every MCP server it spawns,
// and a skill can write under .aeon/, so nothing in it is trusted from an
// earlier run: on every call the directory and its parents are made real
// directories (a symlinked one is replaced), every entry but a link to this
// binary is removed, and the link is re-pointed unless it already names this
// binary and resolves to it.
func selfBinDir(workspace string) string {
	if workspace == "" {
		return ""
	}
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return ""
	}
	// A delegated child is started through a parent's link; resolve it so the
	// child's link points at the real binary, not at another link.
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	if abs, err := filepath.Abs(exe); err == nil {
		exe = abs
	}
	self, err := os.Stat(exe)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(exe))
	rel := filepath.Join(".aeon", "self", hex.EncodeToString(sum[:6]))
	if _, err := scope.EnsureDir(workspace, rel); err != nil {
		return ""
	}
	dir := filepath.Join(workspace, rel)
	link := filepath.Join(dir, "aeon")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		// A link to this binary is the engine's own, or a concurrent run's
		// about to be renamed into place; anything else does not belong here.
		if target, err := os.Readlink(p); err == nil && target == exe {
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			return ""
		}
	}
	if target, err := os.Readlink(link); err != nil || target != exe {
		tmp := link + ".tmp" + strconv.Itoa(os.Getpid())
		_ = os.Remove(tmp)
		if err := os.Symlink(exe, tmp); err != nil {
			return ""
		}
		if err := os.Rename(tmp, link); err != nil {
			_ = os.Remove(tmp)
			return ""
		}
	}
	// The link must resolve to the binary running now, not merely name its
	// path: a file swapped in at that path since the Stat above is not the
	// engine.
	if got, err := os.Stat(link); err != nil || !os.SameFile(got, self) {
		return ""
	}
	return dir
}
