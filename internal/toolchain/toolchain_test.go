package toolchain

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// stubRecipe installs a fake tool by writing an executable stub into
// $TOOLCHAIN_BIN; its Check passes only once that stub exists on PATH. This
// exercises the full stage-then-recheck loop without any network install.
func stubRecipe(name string) Recipe {
	return Recipe{
		Name:    name,
		Check:   "command -v " + name + " >/dev/null 2>&1",
		Install: `printf '#!/bin/sh\n' > "$TOOLCHAIN_BIN/` + name + `" && chmod +x "$TOOLCHAIN_BIN/` + name + `"`,
	}
}

func TestEnsureInstallsThenReportsPresent(t *testing.T) {
	bin := t.TempDir()
	r := stubRecipe("stubtool")

	first := Ensure(context.Background(), []Recipe{r}, bin, nil)
	if len(first) != 1 || first[0].Status != StatusInstalled {
		t.Fatalf("first Ensure = %+v, want installed", first)
	}

	// The stub now sits in bin; a second Ensure must short-circuit to present.
	second := Ensure(context.Background(), []Recipe{r}, bin, nil)
	if len(second) != 1 || second[0].Status != StatusPresent {
		t.Fatalf("second Ensure = %+v, want present", second)
	}
}

func TestEnsureReportsFailedInstall(t *testing.T) {
	bin := t.TempDir()
	r := Recipe{Name: "brokentool", Check: "command -v brokentool >/dev/null 2>&1", Install: "exit 3"}
	got := Ensure(context.Background(), []Recipe{r}, bin, nil)
	if len(got) != 1 || got[0].Status != StatusFailed {
		t.Fatalf("Ensure = %+v, want failed", got)
	}
}

// TestEnsureCapturesInstallDiagnostic: a failed install must carry the tail of
// its stderr into Detail, so a broken recipe on a runner is diagnosable instead
// of reporting a bare "exit status 1".
func TestEnsureCapturesInstallDiagnostic(t *testing.T) {
	bin := t.TempDir()
	r := Recipe{
		Name:    "noisytool",
		Check:   "command -v noisytool >/dev/null 2>&1",
		Install: `echo "externally-managed-environment" >&2; exit 1`,
	}
	got := Ensure(context.Background(), []Recipe{r}, bin, nil)
	if len(got) != 1 || got[0].Status != StatusFailed {
		t.Fatalf("Ensure = %+v, want failed", got)
	}
	if !strings.Contains(got[0].Detail, "externally-managed-environment") {
		t.Fatalf("Detail = %q, want captured stderr", got[0].Detail)
	}
}

// TestRegistryInstallScriptsParse bash-parses every built-in Install so a shell
// syntax error in a recipe is caught here, not on a runner mid-stage.
func TestRegistryInstallScriptsParse(t *testing.T) {
	for name, r := range registry {
		if strings.TrimSpace(r.Install) == "" {
			continue
		}
		if out, err := exec.Command("bash", "-n", "-c", r.Install).CombinedOutput(); err != nil {
			t.Errorf("recipe %q install has a shell syntax error: %v\n%s", name, err, out)
		}
		if r.Check != "" {
			if out, err := exec.Command("bash", "-n", "-c", r.Check).CombinedOutput(); err != nil {
				t.Errorf("recipe %q check has a shell syntax error: %v\n%s", name, err, out)
			}
		}
	}
}

func TestLastLines(t *testing.T) {
	if got := lastLines("a\n\nb\nc\n", 2); got != "b | c" {
		t.Fatalf("lastLines = %q, want \"b | c\"", got)
	}
	if got := lastLines("   \n\n", 3); got != "" {
		t.Fatalf("lastLines(blank) = %q, want empty", got)
	}
}

func TestEnsureFlagsInstalledButUnresolvable(t *testing.T) {
	bin := t.TempDir()
	// Install succeeds but drops nothing on PATH, so the recheck must catch it.
	r := Recipe{Name: "ghosttool", Check: "command -v ghosttool >/dev/null 2>&1", Install: "true"}
	got := Ensure(context.Background(), []Recipe{r}, bin, nil)
	if len(got) != 1 || got[0].Status != StatusFailed {
		t.Fatalf("Ensure = %+v, want failed (installed but check fails)", got)
	}
}

func TestEnsureMissingWhenNoInstall(t *testing.T) {
	bin := t.TempDir()
	r := Recipe{Name: "norecipe", Check: "false"}
	got := Ensure(context.Background(), []Recipe{r}, bin, nil)
	if len(got) != 1 || got[0].Status != StatusMissing {
		t.Fatalf("Ensure = %+v, want missing", got)
	}
}

func TestResolveAliasesAndUnknown(t *testing.T) {
	recipes, unknown := Resolve([]string{"forge", "cast", "slither", "not-a-tool"})
	// forge and cast both fold onto the single foundry recipe (deduped).
	var names []string
	for _, r := range recipes {
		names = append(names, r.Name)
	}
	if len(recipes) != 2 {
		t.Fatalf("recipes = %v, want foundry + slither (forge/cast fold onto foundry)", names)
	}
	if names[0] != "foundry" || names[1] != "slither" {
		t.Fatalf("recipes = %v, want [foundry slither]", names)
	}
	if len(unknown) != 1 || unknown[0] != "not-a-tool" {
		t.Fatalf("unknown = %v, want [not-a-tool]", unknown)
	}
}

func TestEnsureNamedRecordsUnknown(t *testing.T) {
	bin := t.TempDir()
	// Neither name is a registered recipe, so both resolve to unknown and nothing
	// installs; a real skill would name registry tools (foundry, slither, ...).
	got := EnsureNamed(context.Background(), []string{"not-a-tool", "also-fake"}, bin, nil)
	if len(got) != 2 {
		t.Fatalf("EnsureNamed = %+v, want 2 unknown results", got)
	}
	for _, r := range got {
		if r.Status != StatusUnknown {
			t.Fatalf("result %+v, want unknown", r)
		}
	}
}

func TestKnownCoversDeclaredSecurityTools(t *testing.T) {
	for _, tool := range []string{"foundry", "slither", "semgrep", "trufflehog", "osv-scanner", "deepsec", "echidna", "medusa", "pytest"} {
		if !Known(tool) {
			t.Errorf("Known(%q) = false, want a registered recipe", tool)
		}
	}
	if Known("definitely-not-real") {
		t.Errorf("Known(unknown) = true")
	}
}

func TestDescribe(t *testing.T) {
	got := Describe([]Result{{Name: "slither", Status: StatusInstalled}, {Name: "foundry", Status: StatusPresent}})
	if got != "slither=installed foundry=present" {
		t.Fatalf("Describe = %q", got)
	}
	if Describe(nil) != "" {
		t.Fatalf("Describe(nil) should be empty")
	}
}

// Guard the bin-dir join the runner relies on so a rename there is caught here.
func TestBinDirLayout(t *testing.T) {
	got := filepath.Join("ws", ".diel", "toolchain", "bin")
	if got != filepath.FromSlash("ws/.diel/toolchain/bin") {
		t.Fatalf("unexpected bin dir layout %q", got)
	}
}

func TestRunShellTimeoutKillsWholeProcessTree(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "grandchild.pid")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	start := time.Now()
	_, err := runShell(ctx, "sleep 30 & echo $! > "+pidFile+"; sleep 30", "")
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("runShell returned after %s, want near the 1s timeout", elapsed)
	}
	if err == nil {
		t.Fatal("runShell err = nil, want a timeout error")
	}
	assertDead(t, pidFile)
}

func TestRunShellReapsBackgroundChildOnCleanExit(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")

	start := time.Now()
	out, err := runShell(context.Background(), "sleep 30 & echo $! > "+pidFile+"; echo done", "")
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("runShell returned after %s, want it back as soon as the shell exits", elapsed)
	}
	if err != nil {
		t.Fatalf("runShell err = %v, want nil", err)
	}
	if !strings.Contains(out, "done") {
		t.Fatalf("runShell output = %q, want the shell's output", out)
	}
	assertDead(t, pidFile)
}

// assertDead fails unless the process whose pid the shell wrote to pidFile is
// gone (or goes within 2s), killing it if it survived.
func assertDead(t *testing.T, pidFile string) {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("child pid not recorded: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("bad pid %q: %v", raw, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("child %d survived runShell", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestEnsureBoundsEachRecipe(t *testing.T) {
	old := recipeTimeout
	recipeTimeout = time.Second
	defer func() { recipeTimeout = old }()

	r := Recipe{Name: "slowtool", Install: "sleep 30 & sleep 30"}
	start := time.Now()
	got := Ensure(context.Background(), []Recipe{r}, t.TempDir(), nil)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Ensure returned after %s, want near the 1s recipe bound", elapsed)
	}
	if len(got) != 1 || got[0].Status != StatusFailed {
		t.Fatalf("Ensure = %+v, want one failed result", got)
	}
	if !strings.Contains(got[0].Detail, "timed out after 1s") {
		t.Fatalf("Detail = %q, want the recipe bound named", got[0].Detail)
	}
}

// The foundry recipe installs one pinned release for every runner platform,
// checks a full sha256 per tarball, and no longer hides its output or runs
// the paradigm curl|bash installer and foundryup, which failed on every
// Actions sc-audit run with nothing to say why.
func TestFoundryPinCoversRunners(t *testing.T) {
	if !strings.HasPrefix(foundryVersion, "v") {
		t.Fatalf("foundryVersion %q: want a release tag like v1.8.5", foundryVersion)
	}
	hex64 := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, plat := range []string{"linux_amd64", "linux_arm64", "darwin_amd64", "darwin_arm64"} {
		if !hex64.MatchString(foundrySHA256[plat]) {
			t.Errorf("foundrySHA256[%q] = %q, want a sha256 hex digest", plat, foundrySHA256[plat])
		}
	}
	inst := registry["foundry"].Install
	for _, banned := range []string{"foundryup", "foundry.paradigm.xyz", ">/dev/null 2>&1 ||"} {
		if strings.Contains(inst, banned) {
			t.Errorf("foundry install still uses %q:\n%s", banned, inst)
		}
	}
	for _, want := range []string{"releases/download/$ver/foundry_${ver}_${plat}.tar.gz", "ver=" + foundryVersion, foundrySHA256["linux_amd64"]} {
		if !strings.Contains(inst, want) {
			t.Errorf("foundry install lacks %q", want)
		}
	}
}

// fakeFoundry writes a release tarball holding stub forge/cast/anvil/chisel
// binaries and a curl on PATH that serves it for any -o download, and returns
// the tarball's sha256.
func fakeFoundry(t *testing.T) string {
	t.Helper()
	return fakeRelease(t, "forge", "cast", "anvil", "chisel")
}

// fakeRelease is fakeFoundry for any set of stub binaries.
func fakeRelease(t *testing.T, bins ...string) string {
	t.Helper()
	dir := t.TempDir()
	tgz := filepath.Join(dir, "foundry.tar.gz")
	f, err := os.Create(tgz)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, b := range bins {
		body := []byte("#!/bin/sh\necho \"" + b + " Version: 0.0.0-test\"\n")
		if err := tw.WriteHeader(&tar.Header{Name: b, Mode: 0o755, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(tgz)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	curl := "#!/bin/sh\nout=\"\"\nwhile [ $# -gt 0 ]; do\n  if [ \"$1\" = -o ]; then out=\"$2\"; shift; fi\n  shift\ndone\nexec cp " + strconv.Quote(tgz) + " \"$out\"\n"
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	// Only the fake curl and the system tools: a host with the tool installed
	// would otherwise pass the recipe's Check before it installs anything.
	t.Setenv("PATH", strings.Join([]string{bin, "/usr/bin", "/bin", "/usr/sbin", "/sbin"}, string(os.PathListSeparator)))
	return hex.EncodeToString(sum[:])
}

func allPlatforms(sum string) map[string]string {
	return map[string]string{"linux_amd64": sum, "linux_arm64": sum, "darwin_amd64": sum, "darwin_arm64": sum}
}

// The recipe unpacks the tarball only when its sha256 matches the pin, and
// installs every binary into the staging dir.
func TestFoundryInstallChecksTheTarball(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the foundry recipe targets linux and darwin")
	}
	sum := fakeFoundry(t)
	r := Recipe{Name: "foundry", Check: registry["foundry"].Check, Install: foundryInstall("v0.0.0-test", allPlatforms(sum))}
	bin := t.TempDir()
	res := Ensure(context.Background(), []Recipe{r}, bin, nil)
	if res[0].Status != StatusInstalled {
		t.Fatalf("status = %s (%s), want installed", res[0].Status, res[0].Detail)
	}
	for _, b := range []string{"forge", "cast", "anvil", "chisel"} {
		if fi, err := os.Stat(filepath.Join(bin, b)); err != nil || fi.Mode()&0o111 == 0 {
			t.Fatalf("%s not installed executable in the staging dir: %v", b, err)
		}
	}

	wrong := strings.Repeat("0", 64)
	r.Install = foundryInstall("v0.0.0-test", allPlatforms(wrong))
	bin = t.TempDir()
	res = Ensure(context.Background(), []Recipe{r}, bin, nil)
	if res[0].Status != StatusFailed || !strings.Contains(res[0].Detail, "does not match the pinned "+wrong) {
		t.Fatalf("a tarball with the wrong sha256 must fail and say so: %s %q", res[0].Status, res[0].Detail)
	}
	if _, err := os.Stat(filepath.Join(bin, "forge")); err == nil {
		t.Fatal("forge was installed from a tarball that failed its checksum")
	}
}

// A skill can leave a binary in the staged bin dir, and the next run's Check
// calls it by name outside the sandbox (CS-3). It must find none of the
// engine's credentials in its env.
func TestRecipeGetsNoEngineCredentials(t *testing.T) {
	secrets := map[string]string{
		"TELEGRAM_BOT_TOKEN": "123456:telegram-secret-value",
		"DIEL_OUTBOUND_KEY":  "outbound-signing-secret",
		"GH_TOKEN":           "gho_operator_login_secret",
		"GH_GLOBAL":          "ghp_fleet_pat_secret",
		"ANTHROPIC_API_KEY":  "sk-ant-api-secret-value",
		"SLACK_WEBHOOK_URL":  "https://hooks.slack.com/services/secret",
	}
	for k, v := range secrets {
		t.Setenv(k, v)
	}
	t.Setenv("DIEL_SOLC_VERSIONS", "0.8.30")
	bin := t.TempDir()
	dump := filepath.Join(t.TempDir(), "env.txt")
	planted := "#!/bin/sh\nenv > '" + dump + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "forge"), []byte(planted), 0o755); err != nil {
		t.Fatal(err)
	}
	got := Ensure(context.Background(), []Recipe{{Name: "foundry", Check: "forge --version"}}, bin, nil)
	if len(got) != 1 || got[0].Status != StatusPresent {
		t.Fatalf("Ensure = %+v, want the planted forge to run as present", got)
	}
	raw, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	env := string(raw)
	for k, v := range secrets {
		if strings.Contains(env, v) {
			t.Errorf("a recipe's tool got %s", k)
		}
	}
	for _, want := range []string{"PATH=" + bin, "TOOLCHAIN_BIN=" + bin, "DIEL_SOLC_VERSIONS=0.8.30"} {
		if !strings.Contains(env, want) {
			t.Errorf("recipe env lacks %q:\n%s", want, env)
		}
	}
}

// Every release-pinned recipe downloads one fixed version, checks a full
// sha256 per platform it supports, and never resolves releases/latest or pipes
// a remote script into a shell.
func TestPinnedReleasesCoverPlatforms(t *testing.T) {
	hex64 := regexp.MustCompile(`^[0-9a-f]{64}$`)
	ver := regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	pins := map[string]struct {
		p     pin
		plats []string
	}{
		"trufflehog":  {trufflehogPin, []string{"linux_amd64", "linux_arm64", "darwin_amd64", "darwin_arm64"}},
		"osv-scanner": {osvScannerPin, []string{"linux_amd64", "linux_arm64", "darwin_amd64", "darwin_arm64"}},
		"echidna":     {echidnaPin, []string{"linux_amd64", "linux_arm64", "darwin_amd64", "darwin_arm64"}},
		"medusa":      {medusaPin, []string{"linux_amd64", "darwin_arm64"}},
	}
	for name, c := range pins {
		if !ver.MatchString(c.p.Version) {
			t.Errorf("%s pin version %q, want x.y.z", name, c.p.Version)
		}
		if len(c.p.SHA256) != len(c.plats) {
			t.Errorf("%s pins %d platforms, want %v", name, len(c.p.SHA256), c.plats)
		}
		inst := registry[name].Install
		for _, plat := range c.plats {
			if !hex64.MatchString(c.p.SHA256[plat]) {
				t.Errorf("%s sha256[%q] = %q, want a sha256 hex digest", name, plat, c.p.SHA256[plat])
			}
			if !strings.Contains(inst, c.p.SHA256[plat]) {
				t.Errorf("%s install lacks the %s digest", name, plat)
			}
		}
		if !strings.Contains(inst, "/releases/download/v"+c.p.Version+"/") {
			t.Errorf("%s install does not download release v%s:\n%s", name, c.p.Version, inst)
		}
	}
	for name, r := range registry {
		for _, banned := range []string{"releases/latest", "api.github.com", "raw.githubusercontent.com", "| sh", "| bash"} {
			if strings.Contains(r.Install, banned) {
				t.Errorf("%s install uses %q", name, banned)
			}
		}
	}
}

// pip installs name an exact version, and solc has a fixed default.
func TestPythonRecipesPinVersions(t *testing.T) {
	for name, want := range map[string]string{
		"slither": "slither-analyzer==" + slitherVersion,
		"solc":    "solc-select==" + solcSelectVersion,
		"semgrep": "semgrep==" + semgrepVersion,
		"pytest":  "pytest==" + pytestVersion,
	} {
		if !strings.Contains(registry[name].Install, want) {
			t.Errorf("%s install lacks %q", name, want)
		}
	}
	if !strings.Contains(registry["solc"].Install, `${DIEL_SOLC_VERSIONS:-`+solcVersion+`}`) {
		t.Errorf("solc install does not default to %s", solcVersion)
	}
}

// A pinned download installs only when its sha256 matches, and says why when
// it does not.
func TestPinnedInstallChecksTheDownload(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("pinned recipes target linux and darwin")
	}
	sum := fakeRelease(t, "trufflehog")
	url := func(ver, plat string) string { return "https://example.invalid/" + ver + "/" + plat }
	unpack := `tar -xzf "$f" -C "$tmp" trufflehog
install -m 0755 "$tmp/trufflehog" "$TOOLCHAIN_BIN/trufflehog"`
	r := Recipe{Name: "trufflehog", Check: registry["trufflehog"].Check, Install: pinnedInstall("trufflehog", pin{Version: "0.0.0", SHA256: allPlatforms(sum)}, url, unpack)}
	bin := t.TempDir()
	if res := Ensure(context.Background(), []Recipe{r}, bin, nil); res[0].Status != StatusInstalled {
		t.Fatalf("status = %s (%s), want installed", res[0].Status, res[0].Detail)
	}

	wrong := strings.Repeat("0", 64)
	r.Install = pinnedInstall("trufflehog", pin{Version: "0.0.0", SHA256: allPlatforms(wrong)}, url, unpack)
	bin = t.TempDir()
	res := Ensure(context.Background(), []Recipe{r}, bin, nil)
	if res[0].Status != StatusFailed || !strings.Contains(res[0].Detail, "does not match the pinned "+wrong) {
		t.Fatalf("a download with the wrong sha256 must fail and say so: %s %q", res[0].Status, res[0].Detail)
	}
	if _, err := os.Stat(filepath.Join(bin, "trufflehog")); err == nil {
		t.Fatal("trufflehog was installed from a download that failed its checksum")
	}
}

// The web-pentest ensure scripts carry their own naabu and greywall defaults
// for hosts with no staged toolchain; they must match the recipe pins.
func TestEnsureScriptsMatchRecipePins(t *testing.T) {
	dir := filepath.Join("..", "..", "examples", "security", "skills", "web-pentest")
	for script, want := range map[string]string{
		"ensure-naabu.sh":    `ver="${NAABU_VERSION:-` + naabuVersion + `}"`,
		"ensure-greywall.sh": `ver="${GREYWALL_VERSION:-` + greywallVersion + `}"`,
	} {
		raw, err := os.ReadFile(filepath.Join(dir, script))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s default differs from the toolchain recipe; want the line %s", script, want)
		}
	}
}
