package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/aeonfun/diel/internal/scaffold"
)

// LabelPrefix starts every per-workspace LaunchAgent label.
const LabelPrefix = "fun.aeon.diel"

// LegacyLabel is the one fixed label every workspace shared in Aeon Next before
// v0.2.3, so installing for a second workspace silently replaced the first
// one's agent. From Aeon Next v0.2.3 until the rename to Diel it was also the
// prefix of the per-workspace label (see PreRenameLabel). It is still recognized so status
// and uninstall can find and clean an old install.
const LegacyLabel = "fun.aeon.aeon"

// PreRenameLabel is the per-workspace label an engine from before the rename
// to Diel wrote for workspace: LegacyLabel in place of LabelPrefix. Install and
// uninstall remove it so an old agent does not keep ticking beside the new one.
func PreRenameLabel(workspace string) string {
	return LegacyLabel + strings.TrimPrefix(Label(workspace), LabelPrefix)
}

// Label is the LaunchAgent label for one workspace: LabelPrefix, the
// workspace's folder name for readability in `launchctl list`, and a short hash
// of its absolute path, so each workspace gets its own agent and plist.
func Label(workspace string) string {
	ws := canonicalDir(workspace)
	sum := sha256.Sum256([]byte(ws))
	name := labelSafe(filepath.Base(ws))
	if name == "" {
		name = "ws"
	}
	return LabelPrefix + "." + name + "-" + hex.EncodeToString(sum[:])[:8]
}

// PlistPath is the LaunchAgent plist for one workspace.
func PlistPath(workspace string) string {
	return agentPath(Label(workspace))
}

// LegacyPlistPath is the fixed-label plist Aeon Next before v0.2.3 wrote.
func LegacyPlistPath() string {
	return agentPath(LegacyLabel)
}

func agentPath(label string) string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist")
}

// canonicalDir resolves a workspace to one absolute, symlink-free path, so the
// same workspace reached as /tmp/ws or /private/tmp/ws hashes to one label.
func canonicalDir(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return filepath.Clean(dir)
}

// labelSafe keeps the characters a launchd label carries cleanly (letters,
// digits, "-" and "_"), lowercased and capped so the label stays short.
func labelSafe(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		}
		if b.Len() >= 24 {
			break
		}
	}
	return strings.Trim(b.String(), "-_")
}

// LogPath is the LaunchAgent's stdout and stderr: <ws>/.diel/daemon.log.
func LogPath(workspace string) string {
	return filepath.Join(workspace, ".diel", "daemon.log")
}

// LogMaxBytes is the size past which RotateLog starts a new daemon.log.
const LogMaxBytes = 8 << 20

// RotateLog moves a daemon.log over LogMaxBytes to daemon.log.1 (replacing
// the previous one), so the log launchd appends to every tick stays bounded at
// two files. The tick that rotates still writes to the moved file, which
// launchd opened before it started; the next tick opens a fresh one. A
// daemon.log that is not a regular file is left alone.
func RotateLog(workspace string) error {
	p := LogPath(workspace)
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= LogMaxBytes {
		return nil
	}
	return os.Rename(p, p+".1")
}

func Plist(bin, workspace, checkout string, interval int) string {
	if interval < 60 {
		interval = 60
	}
	if checkout == "" {
		checkout = workspace
	}
	log := LogPath(workspace)
	path := "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	home := ""
	if h, err := os.UserHomeDir(); err == nil {
		home = h
		path = h + "/.local/bin:" + path
	}
	if dir := filepath.Dir(bin); dir != "" && dir != "." {
		path = dir + ":" + path
	}
	// daemon.env lives outside the workspace (EnvPath), where a skill run in the
	// checkout cannot read it as ../daemon.env. The tick's shell does not
	// export it: the engine loads it itself (LoadEnv, which refuses the keys
	// that steer git, the loader, proxies and TLS), and the launcher reads only
	// DIEL_SOURCE_TOKEN from it.
	envFile := EnvPath(workspace)
	launcher := LauncherPath(workspace)
	// launchd often ignores EnvironmentVariables on user agents. Set PATH in the shell instead.
	// WorkingDirectory is an isolated git checkout; logs stay in the operator tree.
	// The tick never runs anything a pull can change: not the checkout's
	// ./diel, and not the engine diel.toml or the workflow names. It runs
	// the launcher `daemon install` copied out of this engine (LauncherPath),
	// which builds the engine pinned at install (EnginePinPath) into its own
	// dir beside daemon.env, polls that pin's source and rebuilds when it
	// moved. Without the copy it runs the installed binary, which
	// DIEL_ENGINE also names for a pin with nothing to build.
	cmd := "export PATH=" + shQuote(path) + "; export HOME=" + shQuote(home) + "; export DIEL_ENGINE=" + shQuote(bin) +
		"; export DIEL_LAUNCH_WS=\"$PWD\" DIEL_ENGINE_DIR=" + shQuote(EngineDir(workspace)) + " DIEL_ENGINE_PIN_FILE=" + shQuote(EnginePinPath(workspace)) + " DIEL_ENV_FILE=" + shQuote(envFile) +
		"; if [ -f " + shQuote(launcher) + " ]; then exec /bin/bash " + shQuote(launcher) + " run-due; else exec " + shQuote(bin) + " run-due; fi"
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>` + xmlEscape(Label(workspace)) + `</string>
  <key>WorkingDirectory</key>
  <string>` + xmlEscape(checkout) + `</string>
  <key>ProgramArguments</key>
  <array>
    <string>/bin/bash</string>
    <string>-c</string>
    <string>` + xmlEscape(cmd) + `</string>
  </array>
  <key>StartInterval</key>
  <integer>` + strconv.Itoa(interval) + `</integer>
  <key>RunAtLoad</key>
  <true/>
  <key>StandardOutPath</key>
  <string>` + xmlEscape(log) + `</string>
  <key>StandardErrorPath</key>
  <string>` + xmlEscape(log) + `</string>
</dict>
</plist>
`
}

// protectedFolders are the home folders macOS privacy protection (TCC) guards.
// A launchd agent has no access to them, so its shell cannot even resolve its
// own working directory there.
var protectedFolders = []string{"Desktop", "Documents", "Downloads", filepath.Join("Library", "Mobile Documents")}

// ProtectedFolder returns the macOS privacy-protected home folder (~/Desktop,
// ~/Documents, ~/Downloads, or iCloud Drive's ~/Library/Mobile Documents) that
// dir sits in, or "" when it is outside all of them.
//
// It checks the account's real home as well as $HOME: TCC protects the
// folders of the login home whatever $HOME says, so an overridden HOME must not
// let a workspace under ~/Downloads through.
func ProtectedFolder(dir string) string {
	dir = canonicalDir(dir)
	for _, home := range homes() {
		for _, f := range protectedFolders {
			p := canonicalDir(filepath.Join(home, f))
			if dir == p || strings.HasPrefix(dir, p+string(filepath.Separator)) {
				return filepath.Join(home, f)
			}
		}
	}
	return ""
}

// homes is $HOME and, when it differs, the account's home from the user
// database (RealHome).
func homes() []string {
	var out []string
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		out = append(out, h)
	}
	if h := RealHome(); h != "" && (len(out) == 0 || canonicalDir(h) != canonicalDir(out[0])) {
		out = append(out, h)
	}
	return out
}

// RealHome is the account's home directory from the user database, which
// launchd uses at login, or "" when it cannot be read.
func RealHome() string {
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		return u.HomeDir
	}
	return ""
}

// HomeOverrideNote names a plist written under an overridden $HOME: launchd
// loads LaunchAgents only from the account's real home at login, so such an
// agent stops after a reboot or logout. "" when $HOME is the real home.
func HomeOverrideNote(plist string) string {
	real := RealHome()
	home, err := os.UserHomeDir()
	if real == "" || err != nil || canonicalDir(real) == canonicalDir(home) {
		return ""
	}
	return fmt.Sprintf("note: HOME is %s, not your account's home %s, so %s is not in the LaunchAgents folder launchd reads at login: the agent runs now but not after a reboot or logout", home, real, plist)
}

// ProtectedFolderError explains why a daemon cannot run a workspace inside a
// privacy-protected folder and what to do instead.
func ProtectedFolderError(workspace, folder string) error {
	return fmt.Errorf("workspace %s is inside %s, which macOS privacy protection (TCC) keeps launchd out of: the first tick hangs reading its own directory and the daemon stops with no error. Move or clone the workspace elsewhere (for example ~/diel/%s), then run diel daemon install there; --force installs anyway", workspace, folder, filepath.Base(workspace))
}

// Install writes and (with load) loads the workspace's LaunchAgent, with the
// engine's launcher and pin, the engine the daemon builds and runs (an
// owner/repo[@ref] pin, or scaffold.PinSelf to run bin itself). It refuses a
// workspace inside a privacy-protected folder unless force is set.
func Install(bin, workspace, pin string, interval int, load, force bool) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", fmt.Errorf("LaunchAgent is macOS only")
	}
	bin, err := filepath.Abs(bin)
	if err != nil {
		return "", err
	}
	workspace, err = filepath.Abs(workspace)
	if err != nil {
		return "", err
	}
	if folder := ProtectedFolder(workspace); folder != "" && !force {
		return "", ProtectedFolderError(workspace, folder)
	}
	if err := os.MkdirAll(filepath.Join(workspace, ".diel"), 0o755); err != nil {
		return "", err
	}
	if _, err := WriteEnv(workspace); err != nil {
		return "", err
	}
	if err := WriteLauncher(workspace); err != nil {
		return "", err
	}
	if err := WriteEnginePin(workspace, pin); err != nil {
		return "", err
	}
	checkout, err := PrepareCheckout(workspace)
	if err != nil {
		return "", err
	}
	path := PlistPath(workspace)
	label := Label(workspace)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	body := Plist(bin, workspace, checkout, interval)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		return "", err
	}
	// A pre-rename agent for this workspace is replaced by the new one.
	if old := agentPath(PreRenameLabel(workspace)); fileExists(old) {
		_ = remove(PreRenameLabel(workspace), old)
	}
	if load {
		_ = launchctl("bootout", "gui/"+uid()+"/"+label)
		// Clear any leftover disabled override before bootstrapping. A prior
		// bootout/disable can leave the label in launchd's disabled-overrides
		// database, which makes bootstrap fail "5: Input/output error" so the
		// agent never registers or fires. Enabling first clears that state.
		_ = launchctl("enable", "gui/"+uid()+"/"+label)
		if err := launchctl("bootstrap", "gui/"+uid(), path); err != nil {
			return path, fmt.Errorf("launchctl: %v", err)
		}
	}
	return path, nil
}

// Uninstall unloads and removes the workspace's LaunchAgent and the engine
// build the daemon kept for it (engine dir, launcher, engine.pin). daemon.env
// stays: the operator's own commands read its keys too. removed is false
// when there was no agent for this workspace.
func Uninstall(workspace string) (removed bool, kept []string, err error) {
	if err := remove(Label(workspace), PlistPath(workspace)); err != nil {
		if !os.IsNotExist(err) {
			return false, nil, err
		}
	} else {
		removed = true
	}
	if old := agentPath(PreRenameLabel(workspace)); fileExists(old) {
		if err := remove(PreRenameLabel(workspace), old); err != nil && !os.IsNotExist(err) {
			return removed, nil, err
		}
		removed = true
	}
	if removed {
		for _, p := range []string{EngineDir(workspace), LauncherPath(workspace), EnginePinPath(workspace)} {
			_ = os.RemoveAll(p)
		}
	}
	if _, err := os.Stat(EnvPath(workspace)); err == nil {
		kept = append(kept, EnvPath(workspace))
	}
	return removed, kept, nil
}

// Agent is an installed per-workspace LaunchAgent.
type Agent struct {
	Label, Plist, Workspace string
	// Missing is set when the workspace or its config (diel.toml, or a legacy aeon.toml) is gone: the agent
	// still ticks (launchd recreates the log folder) but has nothing to run.
	Missing bool
	// Unmounted is set with Missing when the workspace sits on a volume
	// (/Volumes/<name>) that is not mounted now: the workspace may come back
	// when the disk is plugged in, so the agent is not an orphan to remove.
	Unmounted bool
}

// volumesRoot is where macOS mounts external volumes (a test points it at a
// temp folder).
var volumesRoot = "/Volumes"

// unmountedVolume reports whether ws is on a volume under volumesRoot whose
// mount point does not exist, so the volume is not mounted.
func unmountedVolume(ws string) bool {
	rel, err := filepath.Rel(volumesRoot, ws)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return false
	}
	name := strings.Split(rel, string(filepath.Separator))[0]
	_, err = os.Stat(filepath.Join(volumesRoot, name))
	return os.IsNotExist(err)
}

// Agents lists the per-workspace LaunchAgents in this user's LaunchAgents
// folder, the workspace each ticks (from its log path) and whether that
// workspace still exists.
func Agents() []Agent {
	dir := filepath.Dir(agentPath(LabelPrefix))
	matches, _ := filepath.Glob(filepath.Join(dir, LabelPrefix+".*.plist"))
	// Per-workspace agents an engine from before the rename to Diel wrote.
	old, _ := filepath.Glob(filepath.Join(dir, LegacyLabel+".*.plist"))
	matches = append(matches, old...)
	var out []Agent
	for _, p := range matches {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		a := Agent{Label: strings.TrimSuffix(filepath.Base(p), ".plist"), Plist: p}
		if m := stdoutPathRe.FindSubmatch(b); m != nil {
			a.Workspace = trimLogSuffix(xmlUnescape(string(m[1])))
		}
		if a.Workspace == "" || !hasConfig(a.Workspace) {
			a.Missing = true
			a.Unmounted = a.Workspace != "" && unmountedVolume(a.Workspace)
		}
		out = append(out, a)
	}
	return out
}

// RemoveOrphans unloads and removes every agent whose workspace is gone. An
// agent whose workspace is on a volume that is not mounted is kept and
// returned in skipped: the workspace may only be unplugged.
func RemoveOrphans() (gone, skipped []Agent, err error) {
	for _, a := range Agents() {
		if !a.Missing {
			continue
		}
		if a.Unmounted {
			skipped = append(skipped, a)
			continue
		}
		if err := remove(a.Label, a.Plist); err != nil && !os.IsNotExist(err) {
			return gone, skipped, err
		}
		gone = append(gone, a)
	}
	return gone, skipped, nil
}

// UnmountedNote says an agent was kept because its workspace's volume is not
// mounted, and how to remove it if the volume is gone for good.
func UnmountedNote(a Agent) string {
	return fmt.Sprintf("kept %s: it ticks %s, on a volume that is not mounted now; if that disk is gone for good, delete the plist (launchctl bootout gui/%d %s first)", a.Plist, a.Workspace, os.Getuid(), a.Plist)
}

// OrphanNote names agents whose workspace is gone and how to remove them, or
// "" when there are none.
func OrphanNote() string {
	var lines []string
	for _, a := range Agents() {
		if a.Unmounted {
			lines = append(lines, fmt.Sprintf("LaunchAgent %s ticks %s, on a volume that is not mounted now; diel daemon uninstall --orphans keeps it", a.Plist, a.Workspace))
			continue
		}
		if a.Missing {
			ws := a.Workspace
			if ws == "" {
				ws = "an unknown workspace"
			}
			lines = append(lines, fmt.Sprintf("orphaned LaunchAgent %s ticks %s, which no longer holds a diel.toml; remove it with diel daemon uninstall --orphans", a.Plist, ws))
		}
	}
	return strings.Join(lines, "\n")
}

// RemoveLegacy unloads and removes the fixed-label LaunchAgent Aeon Next
// before v0.2.3 wrote.
func RemoveLegacy() error {
	return remove(LegacyLabel, LegacyPlistPath())
}

func remove(label, path string) error {
	if runtime.GOOS == "darwin" {
		_ = launchctl("bootout", "gui/"+uid()+"/"+label)
		_ = launchctl("unload", path)
	}
	return os.Remove(path)
}

// Legacy reports whether the fixed-label LaunchAgent from Aeon Next before v0.2.3 is
// installed, and the workspace it ticks ("" when its plist does not say). The
// workspace is read from the log path, which always sits in the operator tree
// (the working directory may be the isolated checkout).
func Legacy() (workspace string, ok bool) {
	b, err := os.ReadFile(LegacyPlistPath())
	if err != nil {
		return "", false
	}
	m := stdoutPathRe.FindSubmatch(b)
	if m == nil {
		return "", true
	}
	ws := trimLogSuffix(xmlUnescape(string(m[1])))
	if ws == xmlUnescape(string(m[1])) {
		return "", true
	}
	return ws, true
}

// trimLogSuffix strips the daemon log's place in a workspace from an agent's
// log path: .diel/daemon.log, or .aeon/daemon.log for an agent an engine from
// before the rename to Diel wrote. A path with neither comes back unchanged.
func trimLogSuffix(log string) string {
	for _, dir := range []string{".diel", ".aeon"} {
		if suffix := string(filepath.Separator) + filepath.Join(dir, "daemon.log"); strings.HasSuffix(log, suffix) {
			return strings.TrimSuffix(log, suffix)
		}
	}
	return log
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// hasConfig reports whether ws still holds a workspace config: diel.toml, or
// the aeon.toml of a workspace not yet moved to today's names.
func hasConfig(ws string) bool {
	for _, name := range []string{"diel.toml", "aeon.toml"} {
		if _, err := os.Stat(filepath.Join(ws, name)); err == nil {
			return true
		}
	}
	return false
}

var stdoutPathRe = regexp.MustCompile(`<key>StandardOutPath</key>\s*<string>([^<]*)</string>`)

// CleanLegacy removes the legacy fixed-label agent when it ticks workspace (the
// per-workspace agent replaces it) or when all is set. One that ticks another
// workspace is left running, since removing it stops that workspace, and the
// returned note names it and how to clean it.
func CleanLegacy(workspace string, all bool) (removed bool, note string, err error) {
	ws, ok := Legacy()
	if !ok {
		return false, "", nil
	}
	if !all && !SameWorkspace(ws, workspace) {
		return false, LegacyNote(workspace), nil
	}
	if err := RemoveLegacy(); err != nil && !os.IsNotExist(err) {
		return false, "", err
	}
	return true, "", nil
}

// SameWorkspace reports whether two paths name the same workspace directory.
func SameWorkspace(a, b string) bool {
	return a != "" && b != "" && canonicalDir(a) == canonicalDir(b)
}

// Status reports the workspace's LaunchAgent, plus a note when the legacy
// fixed-label agent is still installed, naming how to clean it.
func Status(workspace string) string {
	out := status(Label(workspace), PlistPath(workspace))
	if note := LegacyNote(workspace); note != "" {
		out += "\n" + note
	}
	if note := OrphanNote(); note != "" {
		out += "\n" + note
	}
	return out
}

// LegacyNote describes a still-installed legacy fixed-label agent and how to
// clean it, or "" when there is none.
func LegacyNote(workspace string) string {
	ws, ok := Legacy()
	if !ok {
		return ""
	}
	if SameWorkspace(ws, workspace) {
		return "legacy LaunchAgent " + LegacyPlistPath() + " (label " + LegacyLabel + ") also ticks this workspace; `diel daemon install` moves it to the per-workspace label, `diel daemon uninstall` removes both"
	}
	if ws == "" {
		ws = "an unknown workspace"
	}
	return "legacy LaunchAgent " + LegacyPlistPath() + " (label " + LegacyLabel + ") ticks " + ws + "; reinstall the daemon there to give it its own label, or remove it with `diel daemon uninstall --legacy`"
}

func status(label, path string) string {
	if _, err := os.Stat(path); err != nil {
		return "not installed"
	}
	if runtime.GOOS != "darwin" {
		return "plist at " + path
	}
	cmd := exec.Command("launchctl", "print", "gui/"+uid()+"/"+label)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "plist at " + path + " (not loaded)"
	}
	return strings.TrimSpace(string(out))
}

// launchctl runs launchctl; a variable so tests never touch the operator's real
// launchd agents.
var launchctl = runLaunchctl

func runLaunchctl(args ...string) error {
	cmd := exec.Command("launchctl", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}

func uid() string {
	return strconv.Itoa(os.Getuid())
}

func xmlEscape(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	s = strings.ReplaceAll(s, `"`, "&quot;")
	return s
}

func xmlUnescape(s string) string {
	s = strings.ReplaceAll(s, "&quot;", `"`)
	s = strings.ReplaceAll(s, "&lt;", "<")
	s = strings.ReplaceAll(s, "&gt;", ">")
	s = strings.ReplaceAll(s, "&amp;", "&")
	return s
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// LauncherPath is the launcher the LaunchAgent runs: this engine's own copy of
// the ./diel launcher, beside daemon.env outside the workspace. The
// checkout's copy can change with any pull; this one only when the operator
// runs `diel daemon install`.
func LauncherPath(workspace string) string {
	return filepath.Join(filepath.Dir(EnvPath(workspace)), "launcher")
}

// EnginePinPath holds the engine the daemon builds, as the operator accepted
// it at `diel daemon install`: a pulled change to diel.toml or the
// workflow does not move it.
func EnginePinPath(workspace string) string {
	return filepath.Join(filepath.Dir(EnvPath(workspace)), "engine.pin")
}

// EngineDir is where the daemon's launcher keeps the engine it builds and its
// source: outside the workspace, so no run can swap the binary.
func EngineDir(workspace string) string {
	return filepath.Join(filepath.Dir(EnvPath(workspace)), "engine")
}

// LauncherTemplate is the launcher this engine ships.
func LauncherTemplate() ([]byte, error) {
	return fs.ReadFile(scaffold.Templates(), "diel")
}

// WriteLauncher writes LauncherTemplate to LauncherPath (dir 0700, file 0700).
func WriteLauncher(workspace string) error {
	body, err := LauncherTemplate()
	if err != nil {
		return err
	}
	return writePrivate(LauncherPath(workspace), body, 0o700)
}

// WriteEnginePin records pin as the engine the daemon runs.
func WriteEnginePin(workspace, pin string) error {
	return writePrivate(EnginePinPath(workspace), []byte(strings.TrimSpace(pin)+"\n"), 0o600)
}

// ReadEnginePin is the engine the daemon runs; ok is false before an install
// that recorded one.
func ReadEnginePin(workspace string) (pin string, ok bool) {
	raw, err := os.ReadFile(EnginePinPath(workspace))
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(raw)), true
}

func writePrivate(path string, body []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, body, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LauncherProblem says what is wrong with what the workspace's LaunchAgent
// runs, or "" when there is no agent or nothing is: an agent from before
// LauncherPath still runs the checkout's ./diel and sources daemon.env,
// or the launcher copy or the engine pin is missing, or the copy is not this
// engine's.
func LauncherProblem(workspace string) string {
	plist, err := os.ReadFile(PlistPath(workspace))
	if err != nil {
		return ""
	}
	path := LauncherPath(workspace)
	if !bytes.Contains(plist, []byte(xmlEscape(shQuote(path)))) {
		return "the LaunchAgent runs the checkout's ./diel, and the engine diel.toml names, which any pull can change (a skill run on Actions can push them); run `diel daemon install` so it runs the engine's own launcher and pinned engine"
	}
	have, err := os.ReadFile(path)
	if err != nil {
		return "the LaunchAgent's launcher " + path + " is missing, so it runs the engine binary directly; run `diel daemon install`"
	}
	if _, ok := ReadEnginePin(workspace); !ok {
		return "the LaunchAgent has no engine pin (" + EnginePinPath(workspace) + "), so it runs the installed engine; run `diel daemon install`"
	}
	if want, err := LauncherTemplate(); err == nil && !bytes.Equal(have, want) {
		return "the LaunchAgent's launcher " + path + " is not this engine's (an update changed it); run `diel daemon install` to take the new one"
	}
	return ""
}
