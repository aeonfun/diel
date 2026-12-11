package daemon

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestPlistContainsRunDue(t *testing.T) {
	body := Plist("/usr/local/bin/diel", "/tmp/ws", "", 90)
	for _, want := range []string{"fun.aeon.diel", "run-due", "/usr/local/bin/diel", "/tmp/ws", "<integer>90</integer>", "/bin/bash", "/opt/homebrew/bin"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in %s", want, body)
		}
	}
}

func TestPlistPrefersLauncher(t *testing.T) {
	isolateConfig(t)
	body := Plist("/usr/local/bin/diel", "/tmp/ws", "/tmp/ws/.diel/checkout", 90)
	// The tick runs the engine's own launcher copy outside the workspace
	// (which rebuilds the pinned engine when its source moved), never the
	// checkout's ./diel, which a pull can change; it falls back to the
	// built binary.
	if !strings.Contains(body, "exec /bin/bash "+xmlEscape(shQuote(LauncherPath("/tmp/ws")))+" run-due") || strings.Contains(body, "./diel") {
		t.Fatalf("plist should run the engine's launcher copy: %s", body)
	}
	for _, want := range []string{"DIEL_LAUNCH_WS=", "DIEL_ENGINE_PIN_FILE=" + xmlEscape(shQuote(EnginePinPath("/tmp/ws"))), "DIEL_ENGINE_DIR=" + xmlEscape(shQuote(EngineDir("/tmp/ws")))} {
		if !strings.Contains(body, want) {
			t.Fatalf("plist lacks %s: %s", want, body)
		}
	}
	if !strings.Contains(body, "exec '/usr/local/bin/diel' run-due") {
		t.Fatalf("plist should keep the binary fallback: %s", body)
	}
	// A workspace from a source build has nothing for the launcher to build, so
	// it is told which installed engine to run instead.
	if !strings.Contains(body, "export DIEL_ENGINE='/usr/local/bin/diel'") {
		t.Fatalf("plist should name the engine to the launcher: %s", body)
	}
}

func TestPlistUsesIsolatedCheckout(t *testing.T) {
	isolateConfig(t)
	body := Plist("/bin/diel", "/tmp/ws", "/tmp/ws/.diel/checkout", 90)
	if !strings.Contains(body, "/tmp/ws/.diel/checkout") {
		t.Fatalf("working dir %s", body)
	}
	// The env file is outside the workspace, so the skill cwd (the checkout)
	// cannot reach it as ../daemon.env.
	if strings.Contains(body, "/tmp/ws/.diel/daemon.env") || !strings.Contains(body, xmlEscape(EnvPath("/tmp/ws"))) {
		t.Fatalf("env should be read from outside the workspace: %s", body)
	}
	if !strings.Contains(body, "/tmp/ws/.diel/daemon.log") {
		t.Fatal("logs should stay in the operator tree")
	}
}

func TestPlistEscapesXML(t *testing.T) {
	body := Plist("/tmp/a&b", "/tmp/<ws>", "", 60)
	if strings.Contains(body, "/tmp/a&b") || strings.Contains(body, "/tmp/<ws>") {
		t.Fatal("unescaped")
	}
	if !strings.Contains(body, "/tmp/a&amp;b") || !strings.Contains(body, "/tmp/&lt;ws&gt;") {
		t.Fatalf("%s", body)
	}
}

func TestPlistMinInterval(t *testing.T) {
	body := Plist("/bin/diel", "/tmp", "", 1)
	if !strings.Contains(body, "<integer>60</integer>") {
		t.Fatalf("%s", body)
	}
}

// fakeHome points the LaunchAgents dir at a temp HOME and stubs launchctl, so a
// test never loads or unloads the operator's real agents.
func fakeHome(t *testing.T) (home string, calls *[]string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	var got []string
	orig := launchctl
	launchctl = func(args ...string) error {
		got = append(got, strings.Join(args, " "))
		return nil
	}
	t.Cleanup(func() { launchctl = orig })
	return home, &got
}

// TestLabelIsPerWorkspace: each workspace gets its own stable label and plist,
// and one workspace reached through a symlink keeps one label.
func TestLabelIsPerWorkspace(t *testing.T) {
	root := t.TempDir()
	a, b := filepath.Join(root, "Alpha WS"), filepath.Join(root, "beta")
	for _, d := range []string{a, b} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "alias")
	if err := os.Symlink(a, link); err != nil {
		t.Fatal(err)
	}
	la, lb := Label(a), Label(b)
	if la == lb {
		t.Fatalf("two workspaces share label %s", la)
	}
	if la != Label(a) || la != Label(link) {
		t.Fatalf("label not stable: %s, %s, %s", la, Label(a), Label(link))
	}
	if !strings.HasPrefix(la, LabelPrefix+".alphaws-") || strings.ContainsAny(la, " /") {
		t.Fatalf("label %q should be %s.<safe name>-<hash>", la, LabelPrefix)
	}
	if PlistPath(a) == PlistPath(b) || filepath.Base(PlistPath(a)) != la+".plist" {
		t.Fatalf("plist paths %s, %s", PlistPath(a), PlistPath(b))
	}
	if body := Plist("/bin/diel", a, "", 60); !strings.Contains(body, "<string>"+la+"</string>") {
		t.Fatalf("plist should carry the workspace label %s:\n%s", la, body)
	}
}

// TestInstallKeepsEachWorkspace pins the bug: installing for a second workspace
// used to overwrite the first one's plist (one fixed label), so the first
// workspace silently stopped ticking.
func TestInstallKeepsEachWorkspace(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent install is macOS only")
	}
	fakeHome(t)
	a, b := t.TempDir(), t.TempDir()
	pa, err := Install("/bin/diel", a, "acme/engine@v1.2.3", 60, false, false)
	if err != nil {
		t.Fatal(err)
	}
	pb, err := Install("/bin/diel", b, "acme/engine@v1.2.3", 60, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if pa == pb {
		t.Fatalf("both workspaces installed to %s", pa)
	}
	for ws, p := range map[string]string{a: pa, b: pb} {
		body, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("plist for %s gone: %v", ws, err)
		}
		if !strings.Contains(string(body), filepath.Join(ws, ".diel", "daemon.log")) {
			t.Fatalf("plist %s does not drive %s:\n%s", p, ws, body)
		}
	}
	removed, _, err := Uninstall(a)
	if err != nil || !removed {
		t.Fatalf("uninstall a: removed=%v err=%v", removed, err)
	}
	if _, err := os.Stat(pb); err != nil {
		t.Fatalf("uninstalling one workspace removed the other's plist: %v", err)
	}
	if _, err := os.Stat(EngineDir(a)); !os.IsNotExist(err) {
		t.Errorf("uninstall left the engine build at %s", EngineDir(a))
	}
	if _, err := os.Stat(LauncherPath(a)); !os.IsNotExist(err) {
		t.Errorf("uninstall left the launcher at %s", LauncherPath(a))
	}
	// A second uninstall finds nothing and says so.
	if removed, _, err := Uninstall(a); err != nil || removed {
		t.Fatalf("second uninstall: removed=%v err=%v, want nothing removed", removed, err)
	}
	// b's workspace goes away: its agent is an orphan, listed and removable.
	if err := os.Remove(filepath.Join(b, "diel.toml")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if note := OrphanNote(); !strings.Contains(note, pb) {
		t.Fatalf("orphan note %q does not name %s", note, pb)
	}
	gone, _, err := RemoveOrphans()
	if err != nil || len(gone) != 1 || gone[0].Plist != pb {
		t.Fatalf("RemoveOrphans = %+v, %v", gone, err)
	}
	if _, err := os.Stat(pb); !os.IsNotExist(err) {
		t.Fatalf("orphan plist still there: %v", err)
	}
}

// An agent whose workspace sits on a volume that is not mounted is not an
// orphan: the disk may only be unplugged. uninstall --orphans keeps it and
// says so, and still removes one whose volume is mounted but whose workspace
// is gone.
func TestRemoveOrphansKeepsUnmountedVolume(t *testing.T) {
	fakeHome(t)
	vols, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	orig := volumesRoot
	volumesRoot = vols
	t.Cleanup(func() { volumesRoot = orig })
	if err := os.MkdirAll(filepath.Join(vols, "Here"), 0o755); err != nil {
		t.Fatal(err)
	}
	unplugged := filepath.Join(vols, "Gone", "ws")
	deleted := filepath.Join(vols, "Here", "ws")
	for _, ws := range []string{unplugged, deleted} {
		if err := os.MkdirAll(filepath.Dir(PlistPath(ws)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(PlistPath(ws), []byte(Plist("/bin/diel", ws, "", 60)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if note := OrphanNote(); !strings.Contains(note, "not mounted") || !strings.Contains(note, PlistPath(deleted)) {
		t.Fatalf("orphan note %q should name the deleted one and the unmounted one as kept", note)
	}
	gone, skipped, err := RemoveOrphans()
	if err != nil || len(gone) != 1 || gone[0].Plist != PlistPath(deleted) {
		t.Fatalf("removed %+v, %v; want only %s", gone, err, PlistPath(deleted))
	}
	if len(skipped) != 1 || skipped[0].Plist != PlistPath(unplugged) || !strings.Contains(UnmountedNote(skipped[0]), "not mounted") {
		t.Fatalf("skipped %+v, want %s", skipped, PlistPath(unplugged))
	}
	if _, err := os.Stat(PlistPath(unplugged)); err != nil {
		t.Fatalf("the agent on the unmounted volume was removed: %v", err)
	}
}

// writeLegacy writes the fixed-label plist an install before v0.2.3 left.
func writeLegacy(t *testing.T, ws string) {
	t.Helper()
	body := strings.Replace(Plist("/bin/diel", ws, "", 60), "<string>"+Label(ws)+"</string>", "<string>"+LegacyLabel+"</string>", 1)
	if err := os.MkdirAll(filepath.Dir(LegacyPlistPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(LegacyPlistPath(), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestCleanLegacy: the legacy shared agent is removed when it ticks this
// workspace, kept (and named) when it ticks another, and removed on request.
func TestCleanLegacy(t *testing.T) {
	_, calls := fakeHome(t)
	here, other := t.TempDir(), t.TempDir()

	if removed, note, err := CleanLegacy(here, false); removed || note != "" || err != nil {
		t.Fatalf("no legacy agent: removed=%v note=%q err=%v", removed, note, err)
	}

	writeLegacy(t, other)
	if ws, ok := Legacy(); !ok || !SameWorkspace(ws, other) {
		t.Fatalf("Legacy() = %q, %v; want %s", ws, ok, other)
	}
	removed, note, err := CleanLegacy(here, false)
	if removed || err != nil || !strings.Contains(note, other) || !strings.Contains(note, "--legacy") {
		t.Fatalf("legacy agent of another workspace: removed=%v note=%q err=%v", removed, note, err)
	}
	if !strings.Contains(Status(here), "--legacy") {
		t.Fatalf("status should offer to clean the legacy agent:\n%s", Status(here))
	}
	if removed, _, err := CleanLegacy(here, true); !removed || err != nil {
		t.Fatalf("--legacy: removed=%v err=%v", removed, err)
	}
	if _, err := os.Stat(LegacyPlistPath()); !os.IsNotExist(err) {
		t.Fatalf("legacy plist still there: %v", err)
	}

	writeLegacy(t, here)
	if removed, _, err := CleanLegacy(here, false); !removed || err != nil {
		t.Fatalf("legacy agent of this workspace: removed=%v err=%v", removed, err)
	}
	// launchd is macOS only: elsewhere remove() deletes the plist and never
	// calls launchctl, so only darwin can show the bootout.
	if runtime.GOOS == "darwin" && !slices.Contains(*calls, "bootout gui/"+uid()+"/"+LegacyLabel) {
		t.Fatalf("legacy agent not booted out; launchctl calls %v", *calls)
	}
}

// TestProtectedFolder: a workspace in a macOS privacy-protected home folder
// (where launchd's shell hangs in getcwd) is named; anything else is not.
func TestProtectedFolder(t *testing.T) {
	home, _ := fakeHome(t)
	for _, rel := range []string{"Downloads/diel/ws", "Documents/ws", "Desktop", "Library/Mobile Documents/com~apple~CloudDocs/ws"} {
		dir := filepath.Join(home, rel)
		if got := ProtectedFolder(dir); got == "" || !strings.HasPrefix(dir, got) {
			t.Errorf("ProtectedFolder(%s) = %q, want its protected parent", dir, got)
		}
	}
	for _, rel := range []string{"diel/ws", "DownloadsArchive/ws", "Library/Caches/ws"} {
		if got := ProtectedFolder(filepath.Join(home, rel)); got != "" {
			t.Errorf("ProtectedFolder(%s) = %q, want none", rel, got)
		}
	}
}

// TestInstallRefusesProtectedFolder pins the hang: a LaunchAgent for a
// workspace under ~/Downloads never got past its first tick. Install refuses
// it with what to do, and --force still installs.
func TestInstallRefusesProtectedFolder(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent install is macOS only")
	}
	home, _ := fakeHome(t)
	ws := filepath.Join(home, "Downloads", "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Install("/bin/diel", ws, "self", 60, false, false)
	if err == nil || !strings.Contains(err.Error(), "~/diel/ws") || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("install under ~/Downloads: err = %v, want a refusal naming the fix", err)
	}
	if _, err := os.Stat(PlistPath(ws)); !os.IsNotExist(err) {
		t.Fatalf("refused install still wrote a plist: %v", err)
	}
	if _, err := Install("/bin/diel", ws, "self", 60, false, true); err != nil {
		t.Fatalf("--force: %v", err)
	}
}

// The LaunchAgent runs this engine's own launcher copy and the engine pinned
// at install, both kept outside the workspace; doctor flags an agent that
// still runs the checkout's ./diel, a missing pin and a copy that is not
// this engine's, so a launcher or engine change takes effect on the laptop
// only when the operator reinstalls.
func TestLaunchAgentRunsTheEngineLauncher(t *testing.T) {
	isolateConfig(t)
	ws := t.TempDir()
	if p := LauncherProblem(ws); p != "" {
		t.Fatalf("no agent, but: %s", p)
	}
	if err := WriteLauncher(ws); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{LauncherPath(ws), EnginePinPath(ws), EngineDir(ws)} {
		if strings.HasPrefix(p, ws) {
			t.Fatalf("%s is inside the workspace", p)
		}
	}
	want, err := LauncherTemplate()
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(LauncherPath(ws)); string(got) != string(want) {
		t.Fatal("the launcher copy is not the template")
	}
	plist := PlistPath(ws)
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plist, []byte(Plist("/bin/diel", ws, CheckoutDir(ws), 60)), 0o644); err != nil {
		t.Fatal(err)
	}
	if p := LauncherProblem(ws); !strings.Contains(p, "no engine pin") {
		t.Fatalf("a missing pin is not flagged: %q", p)
	}
	if err := WriteEnginePin(ws, "acme/engine@v1.2.3"); err != nil {
		t.Fatal(err)
	}
	if pin, ok := ReadEnginePin(ws); !ok || pin != "acme/engine@v1.2.3" {
		t.Fatalf("pin = %q, %v", pin, ok)
	}
	if p := LauncherProblem(ws); p != "" {
		t.Fatalf("a fresh install is flagged: %s", p)
	}
	if err := os.WriteFile(LauncherPath(ws), append(want, []byte("# changed\n")...), 0o700); err != nil {
		t.Fatal(err)
	}
	if p := LauncherProblem(ws); !strings.Contains(p, "not this engine's") {
		t.Fatalf("a changed launcher copy is not flagged: %q", p)
	}
	old := "<string>set -a; . env; set +a; if [ -x ./diel ]; then exec ./diel run-due; fi</string>"
	if err := os.WriteFile(plist, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	if p := LauncherProblem(ws); !strings.Contains(p, "runs the checkout's ./diel") {
		t.Fatalf("an agent running the checkout launcher is not flagged: %q", p)
	}
}

func TestRotateLogBoundsDaemonLog(t *testing.T) {
	ws := t.TempDir()
	p := LogPath(ws)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("small\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RotateLog(ws); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p + ".1"); !os.IsNotExist(err) {
		t.Fatal("a small log was rotated")
	}
	if err := os.WriteFile(p, make([]byte, LogMaxBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RotateLog(ws); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(p + ".1"); err != nil || info.Size() != LogMaxBytes+1 {
		t.Fatalf("big log not moved to daemon.log.1: %v", err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("daemon.log still there after rotation")
	}
	if !strings.Contains(Plist("/bin/diel", ws, "", 300), p) {
		t.Fatal("plist does not log to LogPath")
	}
}

// TCC protects the account's real home folders whatever $HOME says, so an
// overridden HOME must not let a workspace under the real ~/Downloads through.
func TestProtectedFolderIgnoresHomeOverride(t *testing.T) {
	real := RealHome()
	if real == "" {
		t.Skip("no user database home")
	}
	t.Setenv("HOME", t.TempDir())
	if got := ProtectedFolder(filepath.Join(real, "Downloads", "inst")); got == "" {
		t.Fatalf("a workspace in %s/Downloads was not refused with HOME overridden", real)
	}
	if HomeOverrideNote(filepath.Join(os.Getenv("HOME"), "Library", "LaunchAgents", "x.plist")) == "" && real != os.Getenv("HOME") {
		t.Fatal("a plist under an overridden HOME must be named")
	}
}

// TestPreRenameAgent: a per-workspace agent an engine from before the rename
// to Diel wrote (fun.aeon.aeon.<name>-<hash>, logging to .aeon/daemon.log) is
// listed with its workspace, kept while that workspace still holds a legacy
// aeon.toml, and removed by uninstall.
func TestPreRenameAgent(t *testing.T) {
	fakeHome(t)
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(Label(ws), LabelPrefix+".") || PreRenameLabel(ws) != LegacyLabel+strings.TrimPrefix(Label(ws), LabelPrefix) {
		t.Fatalf("labels %q / %q", Label(ws), PreRenameLabel(ws))
	}
	old := agentPath(PreRenameLabel(ws))
	body := strings.ReplaceAll(Plist("/bin/aeon", ws, "", 60), Label(ws), PreRenameLabel(ws))
	body = strings.ReplaceAll(body, filepath.Join(".diel", "daemon.log"), filepath.Join(".aeon", "daemon.log"))
	if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	agents := Agents()
	if len(agents) != 1 || agents[0].Plist != old || !SameWorkspace(agents[0].Workspace, ws) || agents[0].Missing {
		t.Fatalf("agents = %+v, want the pre-rename agent for %s, not missing", agents, ws)
	}
	removed, _, err := Uninstall(ws)
	if err != nil || !removed {
		t.Fatalf("uninstall = %v, %v", removed, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("pre-rename plist still there: %v", err)
	}
}

// TestLabelPrefixIsNotLegacy: the new prefix (fun.aeon.diel) shares fun.aeon
// with the old labels but is none of them, so a new agent is listed once and
// never taken for a pre-rename or pre-v0.2.3 one.
func TestLabelPrefixIsNotLegacy(t *testing.T) {
	fakeHome(t)
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "diel.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	la := Label(ws)
	if LabelPrefix != "fun.aeon.diel" || strings.HasPrefix(la, LegacyLabel) || strings.HasPrefix(la, "fun.aeon.miniaeon") {
		t.Fatalf("label %q reads as a legacy one", la)
	}
	p := agentPath(la)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(Plist("/bin/diel", ws, "", 60)), 0o644); err != nil {
		t.Fatal(err)
	}
	agents := Agents()
	if len(agents) != 1 || agents[0].Label != la || agents[0].Missing {
		t.Fatalf("agents = %+v, want only %s", agents, la)
	}
	if LegacyPlistPath() == p || PreRenameLabel(ws) == la {
		t.Fatalf("legacy names collide with %s", la)
	}
}
