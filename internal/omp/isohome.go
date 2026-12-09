package omp

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// isoKeyFile, inside an isolated home, records the full key (real ~/.omp,
// workspace, profile) its short dir name was hashed from, so a hash collision
// is refused instead of sharing a home between two workspaces.
const isoKeyFile = ".aeon-iso-key"

// isoKeyLen is the hex length of an isolated home's dir name. Short on
// purpose: omp binds unix sockets under $HOME/.omp/run/daemon, and macOS caps
// a socket path at 104 bytes; a per-user $TMPDIR there is already ~49.
const isoKeyLen = 8

// isolatedHome returns (creating on first use) a directory suitable as $HOME
// for an omp run on profile in workspace. Its .omp is a view of the operator's
// real ~/.omp holding only what omp reads for that profile (see linkOmpView),
// so omp resolves its profile and credential vault normally while finding
// none of the operator's home-level MCP discovery configs, and a skill's shell
// finds no other vault through ~ (issue #350).
//
// Each (real ~/.omp, workspace, profile) gets a home of its own under a
// per-user parent (isolatedHomeBase), so neither another local user nor a run
// in another workspace or under another real $HOME shares it: omp's daemon
// state there holds the run's env, provider key included. The parent dir and
// the home must be owned by this user and closed to group and others; if
// they are not, isolatedHome returns an error and the run is refused instead
// of using a dir someone else controls (or falling back to the real $HOME).
//
// It returns "" and no error (no isolation) if the real ~/.omp is missing or
// profile is not one omp accepts. scrub removes the home's omp daemon database
// once that daemon has exited; it is a no-op for a nested run reusing its
// parent's home, whose daemon belongs to the parent.
func isolatedHome(profile, workspace string) (home string, scrub func(), err error) {
	scrub = func() {}
	p, err := isoPaths(profile, workspace)
	if err != nil || p.iso == "" {
		return "", scrub, err
	}
	realHome, realOmp, base, iso, key := p.realHome, p.realOmp, p.base, p.iso, p.key
	profile = p.profile
	// A delegated child's aeon process is spawned by the parent's omp, which
	// already runs with HOME=iso. Rebuilding the view here would relink it
	// under the parent's running omp; a nested run in the same workspace and
	// profile reuses it untouched, and leaves its daemon state to the parent.
	if filepath.Clean(realHome) == iso {
		return iso, scrub, nil
	}
	if err := ensurePrivateDir(iso); err != nil {
		return "", scrub, err
	}
	keyPath := filepath.Join(iso, isoKeyFile)
	if raw, rerr := os.ReadFile(keyPath); rerr == nil {
		if string(raw) != key {
			return "", scrub, fmt.Errorf("isolated omp home %s belongs to another workspace (hash collision); remove it and retry", iso)
		}
	} else if err := os.WriteFile(keyPath, []byte(key), 0o600); err != nil {
		return "", scrub, fmt.Errorf("isolated omp home: %w", err)
	}
	// A run can replace iso/.omp (its HOME is writable) with a link to the
	// operator's real ~/.omp; the scrub and the view's prune below would then
	// delete the real daemon state and links. Only a real dir is kept.
	if err := resetOmpLink(iso); err != nil {
		return "", scrub, err
	}
	resetDotfiles(iso)
	// Left by a run whose daemon outlived its cleanup, here and in every
	// other workspace's home under the same parent.
	scrubSiblings(base)
	marker := filepath.Join(iso, capHomeMarker)
	if raw, rerr := os.ReadFile(marker); rerr != nil || strings.TrimSpace(string(raw)) != realOmp {
		if err := os.WriteFile(marker, []byte(realOmp+"\n"), 0o600); err != nil {
			return "", scrub, fmt.Errorf("isolated omp home: %w", err)
		}
	}
	if err := linkOmpView(realOmp, filepath.Join(iso, ".omp"), profile); err != nil {
		return "", scrub, fmt.Errorf("isolated omp home: %w", err)
	}
	linkCompilerCaches(operatorHome(realOmp), iso)
	return iso, func() { scrubDaemonStateWait(iso, daemonExitWait) }, nil
}

// isoLayout is where isolatedHome puts a run's home, and what it is keyed on.
type isoLayout struct {
	profile, realHome, realOmp, base, iso, key string
}

// IsolatedHomeFor returns the per-user parent of every isolated omp home and
// the one a run on profile in workspace gets (home is "" when the run is not
// isolated). The sandbox denies the parent and reopens only home, so a run
// cannot read another workspace's omp daemon state.
func IsolatedHomeFor(profile, workspace string) (base, home string, err error) {
	p, err := isoPaths(profile, workspace)
	if err != nil {
		return "", "", err
	}
	if p.base == "" {
		if b, berr := isolatedHomeBase(); berr == nil {
			p.base = b
		}
	}
	return p.base, p.iso, nil
}

// isoPaths computes isolatedHome's paths, creating only the parent dir. iso
// is "" (no isolation) when the real ~/.omp is missing or profile is not one
// omp accepts.
func isoPaths(profile, workspace string) (p isoLayout, err error) {
	profile = ompProfile(profile)
	p.profile = profile
	if strings.ContainsRune(profile, filepath.Separator) || strings.HasPrefix(profile, ".") {
		return p, nil // not a profile omp accepts; omp rejects the run itself
	}
	realHome, herr := os.UserHomeDir()
	if herr != nil {
		return p, nil
	}
	realOmp := filepath.Join(realHome, ".omp")
	// A child of an isolated or max_output_tokens run inherits that run's
	// temporary $HOME; link the operator's real ~/.omp it records, not the
	// temporary view.
	if raw, rerr := os.ReadFile(filepath.Join(realHome, capHomeMarker)); rerr == nil {
		if p := strings.TrimSpace(string(raw)); p != "" {
			realOmp = p
		}
	}
	if _, serr := os.Stat(realOmp); serr != nil {
		return p, nil
	}
	if workspace != "" {
		if abs, aerr := filepath.Abs(workspace); aerr == nil {
			workspace = abs
		}
	}
	base, err := isolatedHomeBase()
	if err != nil {
		return p, err
	}
	key := realOmp + "\x00" + workspace + "\x00" + profile
	sum := sha256.Sum256([]byte(key))
	p.realHome, p.realOmp, p.base, p.key = realHome, realOmp, base, key
	p.iso = filepath.Join(base, hex.EncodeToString(sum[:])[:isoKeyLen])
	return p, nil
}

// resetOmpLink removes iso/.omp when it is anything but a real dir (a
// symlink a run planted, a file), so linkOmpView rebuilds it as a fresh view.
// os.Remove on a link removes the link, never its target.
func resetOmpLink(iso string) error {
	dst := filepath.Join(iso, ".omp")
	fi, err := os.Lstat(dst)
	if err != nil || fi.IsDir() {
		return nil
	}
	if err := os.Remove(dst); err != nil {
		return fmt.Errorf("isolated omp home: %s is not a directory and cannot be removed: %w", dst, err)
	}
	return nil
}

// resetDotfiles removes the top-level dotfiles (and ~/.config) a run left in
// its isolated home: a planted .bashrc, .gitconfig, .curlrc, .netrc or
// .config/git/config would otherwise shape every later run of every skill in
// the same workspace. The engine's own markers, .omp and the compiler cache
// links (linkCompilerCaches) stay.
func resetDotfiles(iso string) {
	entries, err := os.ReadDir(iso)
	if err != nil {
		return
	}
	keep := map[string]bool{".omp": true, isoKeyFile: true, capHomeMarker: true}
	for _, rel := range compilerCacheDirs {
		keep[strings.SplitN(rel, string(filepath.Separator), 2)[0]] = true
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, ".") || keep[name] {
			continue
		}
		if e.IsDir() && name != ".config" {
			continue // caches (.cache, .npm, ...) are not read as config
		}
		_ = os.RemoveAll(filepath.Join(iso, name))
	}
}

// scrubSiblings scrubs the daemon state of every isolated home under base
// whose daemon has exited: a run in workspace A cleans what a run in B left,
// so no daemon.db waits days for B's next run.
func scrubSiblings(base string) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() && e.Type()&os.ModeSymlink == 0 {
			scrubDaemonState(filepath.Join(base, e.Name()))
		}
	}
}

// isolatedHomeBase returns the per-user parent of every isolated home,
// creating it 0700. On Linux it prefers $XDG_RUNTIME_DIR (per-user, 0700, on
// tmpfs), so another local user cannot squat the name in a shared /tmp; else
// it is <temp dir>/aeon-omp-<uid>. Either way the dir must be this user's own
// and closed to group and others, or it is refused: an existing dir someone
// else created (or opened up) could plant ~/.curlrc, a python usercustomize
// or a .netrc that every tool in the run reads through $HOME.
func isolatedHomeBase() (string, error) {
	uid := os.Getuid()
	if runtime.GOOS != "darwin" {
		if x := os.Getenv("XDG_RUNTIME_DIR"); x != "" && filepath.IsAbs(x) && checkPrivateDir(x) == nil {
			base := filepath.Join(x, "aeon-omp")
			if err := ensurePrivateDir(base); err != nil {
				return "", err
			}
			removeLegacyIsolatedHome()
			return base, nil
		}
	}
	base := filepath.Join(os.TempDir(), "aeon-omp-"+strconv.Itoa(uid))
	if err := ensurePrivateDir(base); err != nil {
		return "", err
	}
	removeLegacyIsolatedHome()
	return base, nil
}

// ensurePrivateDir creates dir 0700 if missing, then checks it is a real dir
// (not a symlink) owned by this user with no group or other access.
func ensurePrivateDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("isolated omp home: %w", err)
	}
	return checkPrivateDir(dir)
}

// checkPrivateDir reports why dir is not safe as a private home, or nil.
func checkPrivateDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("isolated omp home: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("isolated omp home %s is not a directory (a symlink or file is refused); remove it and retry", dir)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("isolated omp home %s: cannot read its owner", dir)
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("isolated omp home %s is owned by uid %d, not you (uid %d): refusing to run with it as $HOME; remove it or set TMPDIR to a private dir", dir, st.Uid, os.Getuid())
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("isolated omp home %s has mode %04o, want 0700: refusing to run with it as $HOME; run chmod 700 on it after checking its contents", dir, fi.Mode().Perm())
	}
	return nil
}

// daemonDir is where omp keeps its per-$HOME daemon state.
func daemonDir(home string) string {
	return filepath.Join(home, ".omp", "run", "daemon")
}

// scrubDaemonState removes omp's daemon database under home (it stores the
// env of the runs it served, provider keys included) when no daemon answers
// on its socket. A live daemon is left alone; the next run in the same home
// scrubs what it leaves.
func scrubDaemonState(home string) { scrubDaemonStateWait(home, 0) }

// daemonExitWait is how long a run's cleanup waits for its omp daemon to
// exit (omp stops it shortly after its last client) before leaving the
// scrub to the next run start (scrubSiblings).
var daemonExitWait = 3 * time.Second

// scrubDaemonStateWait is scrubDaemonState, first waiting up to wait for a
// live daemon to exit.
func scrubDaemonStateWait(home string, wait time.Duration) {
	// Every hop from home down is Lstat'ed: a run can swap .omp or .omp/run
	// for a link into the operator's real ~/.omp, and a scrub through it
	// would delete the operator's own daemon state.
	for _, rel := range []string{".omp", filepath.Join(".omp", "run"), filepath.Join(".omp", "run", "daemon")} {
		if fi, err := os.Lstat(filepath.Join(home, rel)); err != nil || !fi.IsDir() {
			return // missing, or a link into the operator's real ~/.omp (default profile)
		}
	}
	dir := daemonDir(home)
	for deadline := time.Now().Add(wait); daemonAlive(dir); {
		if !time.Now().Before(deadline) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, name := range []string{"daemon.db", "daemon.db-wal", "daemon.db-shm", "daemon.db-journal"} {
		_ = os.Remove(filepath.Join(dir, name))
	}
}

// daemonAlive reports whether an omp daemon answers on dir's socket.
func daemonAlive(dir string) bool {
	c, err := net.DialTimeout("unix", filepath.Join(dir, "daemon.sock"), 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// removeLegacyIsolatedHome removes the pre-0.7.3 shared home
// (<temp dir>/aeon-omp-home/<profile>), whose omp daemon database kept run
// envs with provider keys, once no daemon runs there. Only a dir this user
// owns is touched; RemoveAll removes the view's links, never their targets.
func removeLegacyIsolatedHome() {
	legacy := filepath.Join(os.TempDir(), "aeon-omp-home")
	fi, err := os.Lstat(legacy)
	if err != nil || !fi.IsDir() {
		return
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
		return
	}
	entries, err := os.ReadDir(legacy)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() && daemonAlive(daemonDir(filepath.Join(legacy, e.Name()))) {
			return
		}
	}
	_ = os.RemoveAll(legacy)
}
