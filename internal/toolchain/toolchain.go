// Package toolchain stages the external CLI tools a skill declares in its
// skill.toml `toolchain = [...]` list, so a tool-heavy security skill (sc-audit,
// or a scanner skill of your own) can run its slither / foundry / echidna / medusa / semgrep /
// trufflehog / osv-scanner / deepsec stack on a stock GitHub Actions runner without the
// deployment hand-editing its workflow.
//
// Staging is best-effort, matching the canonical Aeon stage-*.sh scripts: a tool
// that fails to install logs a warning and the skill degrades (its SKILL.md
// treats each tool's absence as a skipped arm) rather than failing the run.
// Installs land in a caller-provided bin dir that the runner prepends to the omp
// child's PATH; a `Check` command that already succeeds short-circuits the
// install, so a warm runner or a local host with the tool already present does
// not reinstall it.
package toolchain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/diel/internal/procgroup"
)

// Status is the outcome of staging one tool.
type Status string

const (
	StatusPresent   Status = "present"   // Check already passed; nothing installed
	StatusInstalled Status = "installed" // install ran and Check now passes
	StatusFailed    Status = "failed"    // install errored, or ran but Check still fails
	StatusMissing   Status = "missing"   // no install recipe and Check does not pass
	StatusUnknown   Status = "unknown"   // no recipe registered for this name
)

// Result reports what happened for one requested tool.
type Result struct {
	Name   string
	Status Status
	Detail string
}

// Recipe stages one named tool. Check is a shell command that exits 0 when the
// tool is already usable; Install is a shell command that puts it on PATH. Both
// run under bash with $TOOLCHAIN_BIN set to the staging dir and that dir first
// on PATH, so an install can drop a binary or symlink straight into it.
type Recipe struct {
	Name    string
	Check   string
	Install string
}

// Resolve maps requested names (including a few aliases) to recipes, returning
// the recipes to stage and any names with no recipe registered.
func Resolve(names []string) (recipes []Recipe, unknown []string) {
	seen := map[string]bool{}
	for _, raw := range names {
		n := canonical(strings.TrimSpace(raw))
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		r, ok := registry[n]
		if !ok {
			unknown = append(unknown, raw)
			continue
		}
		recipes = append(recipes, r)
	}
	return recipes, unknown
}

// Known reports whether a staging recipe exists for the given tool name.
func Known(name string) bool {
	_, ok := registry[canonical(strings.TrimSpace(name))]
	return ok
}

// Present reports whether the named tool's Check already passes on the current
// PATH (used by doctor to tell "will be staged at run time" from "unknown").
func Present(name string) bool {
	r, ok := registry[canonical(strings.TrimSpace(name))]
	if !ok || r.Check == "" {
		return false
	}
	_, err := runShell(context.Background(), r.Check, "")
	return err == nil
}

// Names lists every registered recipe name, sorted.
func Names() []string {
	out := make([]string, 0, len(registry))
	for n := range registry {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// EnsureNamed resolves names to recipes and stages them, logging any unknown
// names. logf may be nil.
func EnsureNamed(ctx context.Context, names []string, binDir string, logf func(string, ...any)) []Result {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	recipes, unknown := Resolve(names)
	var out []Result
	for _, u := range unknown {
		logf("toolchain: WARN no staging recipe for %q; skill must install it itself", u)
		out = append(out, Result{Name: u, Status: StatusUnknown, Detail: "no recipe"})
	}
	out = append(out, Ensure(ctx, recipes, binDir, logf)...)
	return out
}

// recipeTimeout bounds each recipe script (check or install). The run context has no deadline, so
// without it a hung download or package install would hold the run lock forever.
// A variable so tests can shorten it.
var recipeTimeout = 10 * time.Minute

// Ensure stages each recipe into binDir, best-effort, returning one Result per
// recipe. It never returns an error: a failed install is reported as a Result so
// the run proceeds with the skill degraded. logf may be nil.
func Ensure(ctx context.Context, recipes []Recipe, binDir string, logf func(string, ...any)) []Result {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if len(recipes) == 0 {
		return nil
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		logf("toolchain: WARN cannot create %s: %v", binDir, err)
	}
	out := make([]Result, 0, len(recipes))
	for _, r := range recipes {
		if r.Check != "" {
			if _, err := runShell(ctx, r.Check, binDir); err == nil {
				logf("toolchain: %s already present", r.Name)
				out = append(out, Result{Name: r.Name, Status: StatusPresent})
				continue
			}
		}
		if r.Install == "" {
			out = append(out, Result{Name: r.Name, Status: StatusMissing, Detail: "no install recipe"})
			continue
		}
		logf("toolchain: staging %s", r.Name)
		stdout, err := runShell(ctx, r.Install, binDir)
		if err != nil {
			detail := "install error: " + err.Error()
			if tail := lastLines(stdout, 3); tail != "" {
				detail += " | " + tail
			}
			logf("toolchain: WARN %s install failed: %s", r.Name, detail)
			out = append(out, Result{Name: r.Name, Status: StatusFailed, Detail: detail})
			continue
		}
		if r.Check != "" {
			if _, cerr := runShell(ctx, r.Check, binDir); cerr != nil {
				detail := "installed but not resolvable on PATH"
				if tail := lastLines(stdout, 3); tail != "" {
					detail += " | " + tail
				}
				logf("toolchain: WARN %s: %s", r.Name, detail)
				out = append(out, Result{Name: r.Name, Status: StatusFailed, Detail: detail})
				continue
			}
		}
		logf("toolchain: %s installed", r.Name)
		out = append(out, Result{Name: r.Name, Status: StatusInstalled})
	}
	return out
}

// runShell runs a bash snippet with $TOOLCHAIN_BIN set to binDir and binDir first
// on PATH, returning its combined stdout+stderr. A Check still communicates
// through its exit code, but capturing the output lets a failed Install report
// *why* it failed instead of a bare "exit status 1". When binDir is empty (a bare
// Present probe) only PATH is left untouched.
func runShell(ctx context.Context, script, binDir string) (string, error) {
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, recipeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", script)
	env := recipeEnv(os.Environ())
	if binDir != "" {
		env = append(env, "TOOLCHAIN_BIN="+binDir)
		env = append(env, "PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	cmd.Env = env
	procgroup.Bound(cmd)
	out, err := procgroup.CombinedOutput(cmd)
	// The kill surfaces as "signal: killed"; name the recipe bound instead, unless
	// the caller's own context ended first.
	if err != nil && ctx.Err() == context.DeadlineExceeded && parent.Err() == nil {
		err = fmt.Errorf("timed out after %s", recipeTimeout)
	}
	return string(out), err
}

// recipeEnvKeys and recipeEnvPrefixes are all of the engine's env a recipe
// sees: what a shell, curl, python3 and npm need, the recipes' own version
// pins, and package-index settings. A recipe runs outside the sandbox and
// calls its tools by name, and the bin dir it puts first on PATH is one a
// skill has run next to, so it never gets the engine's credentials (channel
// keys, provider keys, the outbound key, the operator's gh token).
var recipeEnvKeys = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true,
	"TMPDIR": true, "TMP": true, "TEMP": true, "TERM": true, "TZ": true,
	"LANG": true, "LC_ALL": true, "LC_CTYPE": true, "LC_MESSAGES": true,
	"XDG_CACHE_HOME": true, "XDG_CONFIG_HOME": true, "XDG_DATA_HOME": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
	"HTTP_PROXY": true, "HTTPS_PROXY": true, "NO_PROXY": true,
	"http_proxy": true, "https_proxy": true, "no_proxy": true,
	"CI": true, "GITHUB_ACTIONS": true, "RUNNER_OS": true, "RUNNER_ARCH": true, "RUNNER_TEMP": true,
	"DIEL_SOLC_VERSIONS": true, "NAABU_VERSION": true, "GREYWALL_VERSION": true,
}

var recipeEnvPrefixes = []string{"PIP_INDEX", "PIP_EXTRA_INDEX", "PIP_TRUSTED_HOST", "npm_config_registry", "NPM_CONFIG_REGISTRY"}

func recipeEnv(parent []string) []string {
	var out []string
	for _, kv := range parent {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		keep := recipeEnvKeys[k]
		for _, p := range recipeEnvPrefixes {
			keep = keep || strings.HasPrefix(k, p)
		}
		if keep {
			out = append(out, kv)
		}
	}
	return out
}

// lastLines returns the final n non-blank lines of s, joined with " | " and
// length-capped, for a compact failure Detail that survives a one-line log.
func lastLines(s string, n int) string {
	var kept []string
	for _, ln := range strings.Split(s, "\n") {
		if ln = strings.TrimSpace(ln); ln != "" {
			kept = append(kept, ln)
		}
	}
	if len(kept) > n {
		kept = kept[len(kept)-n:]
	}
	joined := strings.Join(kept, " | ")
	if len(joined) > 400 {
		joined = joined[len(joined)-400:]
	}
	return joined
}

// canonical folds tool aliases onto their recipe name.
func canonical(name string) string {
	switch name {
	case "forge", "cast", "anvil", "chisel", "foundryup":
		return "foundry"
	case "slither-analyzer":
		return "slither"
	case "solc-select":
		return "solc"
	default:
		return name
	}
}

// registry holds the built-in staging recipes. Install vectors mirror the
// canonical Aeon stage-*.sh scripts and target linux/amd64 GitHub-hosted
// runners. The skills that use them declare runtime = "any", so they can also
// run on a local host, where an install that cannot resolve just reports
// failed and the skill degrades.
var registry = map[string]Recipe{
	// forge / cast / anvil / chisel from a pinned Foundry release tarball,
	// checked against its sha256 before anything is unpacked. The paradigm
	// curl|bash installer plus foundryup failed on every Actions sc-audit run
	// with its output thrown away, so nothing said why. The pin moves with
	// foundryVersion and foundrySHA256 (TestFoundryPinCoversRunners); curl and
	// tar output stay in the captured log, so a failure names its cause.
	"foundry": {
		Name:    "foundry",
		Check:   "forge --version >/dev/null 2>&1",
		Install: foundryInstall(foundryVersion, foundrySHA256),
	},
	// slither (+ crytic-compile, solc-select) via a self-contained venv. A bare
	// `pip install --user` fails on a PEP 668 externally-managed runner
	// ("error: externally-managed-environment"), and pipx is not guaranteed
	// present; a venv dodges both and needs nothing pre-installed but python3.
	"slither": {
		Name:  "slither",
		Check: "command -v slither >/dev/null 2>&1",
		Install: `set -e
vdir="$TOOLCHAIN_BIN/../pyenv/slither"
python3 -m venv "$vdir"
"$vdir/bin/pip" install --quiet --upgrade pip
"$vdir/bin/pip" install --quiet slither-analyzer==` + slitherVersion + `
for b in slither crytic-compile solc-select; do
  [ -x "$vdir/bin/$b" ] && ln -sf "$vdir/bin/$b" "$TOOLCHAIN_BIN/$b"
done
[ -x "$TOOLCHAIN_BIN/slither" ]`,
	},
	// solc via solc-select. slither, echidna and medusa call the solc on PATH;
	// forge keeps its own compilers in ~/.svm, which none of them read, so a host
	// with only foundry has no solc for them, and an offline (local: / fixture:)
	// audit must not fetch one mid-run. Installs every version in
	// DIEL_SOLC_VERSIONS (space separated, default solcVersion) and selects the
	// first. Reuses slither's venv copy of solc-select when it is already there.
	"solc": {
		Name:  "solc",
		Check: "solc --version >/dev/null 2>&1",
		Install: `set -e
ss="$(command -v solc-select || true)"
if [ -z "$ss" ]; then
  vdir="$TOOLCHAIN_BIN/../pyenv/solc-select"
  python3 -m venv "$vdir"
  "$vdir/bin/pip" install --quiet --upgrade pip
  "$vdir/bin/pip" install --quiet solc-select==` + solcSelectVersion + `
  for b in solc solc-select; do
    [ -x "$vdir/bin/$b" ] && ln -sf "$vdir/bin/$b" "$TOOLCHAIN_BIN/$b"
  done
  ss="$TOOLCHAIN_BIN/solc-select"
elif [ ! -x "$TOOLCHAIN_BIN/solc" ] && [ -x "$(dirname "$ss")/solc" ]; then
  ln -sf "$(dirname "$ss")/solc" "$TOOLCHAIN_BIN/solc"
fi
versions="${DIEL_SOLC_VERSIONS:-` + solcVersion + `}"
for v in $versions; do "$ss" install "$v" >/dev/null; done
"$ss" use "${versions%% *}" >/dev/null
solc --version >/dev/null`,
	},
	// semgrep via the same venv approach (same PEP 668 / no-pipx failure mode as
	// slither); repository scanner skills use it.
	"semgrep": {
		Name:  "semgrep",
		Check: "command -v semgrep >/dev/null 2>&1",
		Install: `set -e
vdir="$TOOLCHAIN_BIN/../pyenv/semgrep"
python3 -m venv "$vdir"
"$vdir/bin/pip" install --quiet --upgrade pip
"$vdir/bin/pip" install --quiet semgrep==` + semgrepVersion + `
[ -x "$vdir/bin/semgrep" ] && ln -sf "$vdir/bin/semgrep" "$TOOLCHAIN_BIN/semgrep"
[ -x "$TOOLCHAIN_BIN/semgrep" ]`,
	},
	// pytest for Python proof tests (a vuln-verify `python3 -B -m pytest` PoC).
	// The proof runs with outbound off, so pytest cannot be fetched mid-run, and
	// a stock runner python3 has none. A venv with the system site packages gets
	// pytest; a python3 wrapper in $TOOLCHAIN_BIN, first on the omp child's PATH,
	// makes `python3 -m pytest` and `import pytest` see it. Any earlier wrapper is
	// removed first, so the venv is always built from the host's own python3.
	"pytest": {
		Name:  "pytest",
		Check: "python3 -c 'import pytest' >/dev/null 2>&1",
		Install: `set -e
rm -f "$TOOLCHAIN_BIN/python3" "$TOOLCHAIN_BIN/pytest"
base="$(command -v python3)"
vdir="$(cd "$TOOLCHAIN_BIN/.." && pwd)/pyenv/pytest"
"$base" -m venv --system-site-packages "$vdir"
"$vdir/bin/pip" install --quiet --upgrade pip
"$vdir/bin/pip" install --quiet pytest==` + pytestVersion + `
printf '#!/bin/sh\nexec "%s/bin/python3" "$@"\n' "$vdir" > "$TOOLCHAIN_BIN/python3"
chmod 0755 "$TOOLCHAIN_BIN/python3"
ln -sf "$vdir/bin/pytest" "$TOOLCHAIN_BIN/pytest"
"$TOOLCHAIN_BIN/python3" -c 'import pytest'`,
	},
	// trufflehog and osv-scanner from pinned release assets, each checked
	// against its sha256 before it is unpacked or installed (see pinnedInstall).
	"trufflehog": {
		Name:    "trufflehog",
		Check:   "command -v trufflehog >/dev/null 2>&1",
		Install: trufflehogInstall,
	},
	"osv-scanner": {
		Name:    "osv-scanner",
		Check:   "osv-scanner --version >/dev/null 2>&1",
		Install: osvScannerInstall,
	},
	// naabu port scanner (passive -passive recon, web-pentest active CONNECT).
	// web-pentest runs its active phase behind a deny-by-default egress allowlist
	// that does not include github, so the scanner must be staged here, before
	// confinement, not curl'd mid-run. Default CONNECT scan is unprivileged (no
	// root, no libpcap); the pinned release zip carries one static binary.
	"naabu": {
		Name:  "naabu",
		Check: "naabu -version >/dev/null 2>&1",
		Install: `set -e
ver="${NAABU_VERSION:-` + naabuVersion + `}"
case "$(uname -s)" in Linux) os=linux ;; Darwin) os=macOS ;; *) echo "unsupported OS $(uname -s)"; exit 1 ;; esac
case "$(uname -m)" in x86_64|amd64) arch=amd64 ;; arm64|aarch64) arch=arm64 ;; *) echo "unsupported arch $(uname -m)"; exit 1 ;; esac
tmp="$(mktemp -d)"
curl -sSfL -o "$tmp/naabu.zip" \
  "https://github.com/projectdiscovery/naabu/releases/download/v${ver}/naabu_${ver}_${os}_${arch}.zip"
unzip -o -q -j "$tmp/naabu.zip" -d "$tmp"
install -m 0755 "$tmp/naabu" "$TOOLCHAIN_BIN/naabu"
rm -rf "$tmp"
naabu -version >/dev/null 2>&1`,
	},
	// ProjectDiscovery recon CLIs for recon skills: subfinder
	// (passive subdomain enum), dnsx (resolve), httpx (liveness/triage), katana
	// (read-only crawl). Each ships one static binary in a pinned release zip
	// with identical naming (<tool>_<ver>_<os>_<arch>.zip, os linux|macOS), so
	// the recipe body is the same modulo the tool name and version. Staged
	// before the run like naabu so a locked-down egress cannot block the install.
	"subfinder": projectDiscoveryRecipe("subfinder", "2.17.0"),
	"dnsx":      projectDiscoveryRecipe("dnsx", "1.3.1"),
	"httpx":     projectDiscoveryRecipe("httpx", "1.12.0"),
	"katana":    projectDiscoveryRecipe("katana", "1.8.0"),
	// greywall: deny-by-default fs+net+syscall sandbox (GreyhavenHQ, Apache-2.0),
	// used by web-pentest to run untrusted target-supplied code under kernel
	// confinement without Docker. The release tarball carries only the greywall
	// binary; this recipe stages ONLY that binary and never runs `greywall setup`
	// (setup registers a launchd/background service and wants sudo for a CA). Its
	// greyproxy transport and the Linux deps (bubblewrap + socat) are an explicit
	// operator/CI provisioning step; without them the binary stages but
	// confinement will not engage, which web-pentest detects with `greywall
	// check` before relying on it and otherwise keeps its other tiers.
	"greywall": {
		Name:  "greywall",
		Check: "greywall -v >/dev/null 2>&1",
		Install: `set -e
ver="${GREYWALL_VERSION:-` + greywallVersion + `}"
case "$(uname -s)" in Linux) os=Linux ;; Darwin) os=Darwin ;; *) echo "unsupported OS $(uname -s)"; exit 1 ;; esac
case "$(uname -m)" in x86_64|amd64) arch=x86_64 ;; arm64|aarch64) arch=arm64 ;; *) echo "unsupported arch $(uname -m)"; exit 1 ;; esac
tmp="$(mktemp -d)"
curl -sSfL -o "$tmp/greywall.tar.gz" \
  "https://github.com/GreyhavenHQ/greywall/releases/download/v${ver}/greywall_${ver}_${os}_${arch}.tar.gz"
tar -xzf "$tmp/greywall.tar.gz" -C "$tmp"
install -m 0755 "$tmp/greywall" "$TOOLCHAIN_BIN/greywall"
ln -sf greywall "$TOOLCHAIN_BIN/greywatch"
rm -rf "$tmp"
greywall -v >/dev/null 2>&1`,
	},
	// deepsec from npm into its own prefix, pinned to the v2 CLI a scanner
	// skill drives. Without it on PATH the model's `command -v deepsec`
	// preflight fails and the arm is skipped, even where npx could fetch it.
	"deepsec": {
		Name:  "deepsec",
		Check: "command -v deepsec >/dev/null 2>&1",
		Install: `set -e
command -v npm >/dev/null 2>&1 || { echo "npm not found"; exit 1; }
pdir="$TOOLCHAIN_BIN/../npm/deepsec"
mkdir -p "$pdir"
npm install --silent --no-audit --no-fund --prefix "$pdir" deepsec@2
ln -sf "$pdir/node_modules/.bin/deepsec" "$TOOLCHAIN_BIN/deepsec"
[ -x "$TOOLCHAIN_BIN/deepsec" ]`,
	},
	// echidna and medusa from pinned release tarballs, checked like trufflehog.
	// Check runs the binary rather than only finding it: a linux build dropped
	// on a macOS host is on PATH but cannot exec, and must not count as present.
	// medusa ships no linux/arm64 or darwin/amd64 build, so those hosts report
	// failed and the skill skips it.
	"echidna": {
		Name:    "echidna",
		Check:   "echidna --version >/dev/null 2>&1",
		Install: echidnaInstall,
	},
	"medusa": {
		Name:    "medusa",
		Check:   "medusa --version >/dev/null 2>&1",
		Install: medusaInstall,
	},
}

// foundryVersion is the Foundry release the foundry recipe installs, and
// foundrySHA256 the sha256 of its tarball per platform (the digests GitHub
// lists for the release assets foundry_<version>_<platform>.tar.gz).
const foundryVersion = "v1.8.5"

var foundrySHA256 = map[string]string{
	"linux_amd64":  "6c66ffcc55fa4249197721baa3098bc208014ea1d8aa04b2ed50ac6bccffb226",
	"linux_arm64":  "5bdce3dade8b6f0a65d4fccf6908426aee4905a988b08dce79d0a72fe7498310",
	"darwin_amd64": "b919f69bb4231ad68beaaba9dc8f7d36d9d552cef1a76a8bf69c2bdfd974339a",
	"darwin_arm64": "56049728e25e44a61c7f2e49438023b0890cb45850ffcb7c882f90cd998baf83",
}

// foundryInstall is the foundry recipe's install script for release ver with
// the per-platform tarball digests sums. It picks the platform from uname,
// downloads the release tarball with retries, refuses it unless its sha256
// matches, and installs the four binaries into $TOOLCHAIN_BIN.
func foundryInstall(ver string, sums map[string]string) string {
	return `set -euo pipefail
ver=` + ver + `
case "$(uname -s)/$(uname -m)" in
  Linux/x86_64|Linux/amd64) plat=linux_amd64; sum=` + sums["linux_amd64"] + ` ;;
  Linux/aarch64|Linux/arm64) plat=linux_arm64; sum=` + sums["linux_arm64"] + ` ;;
  Darwin/x86_64) plat=darwin_amd64; sum=` + sums["darwin_amd64"] + ` ;;
  Darwin/arm64) plat=darwin_arm64; sum=` + sums["darwin_arm64"] + ` ;;
  *) echo "no Foundry $ver build for $(uname -s)/$(uname -m)"; exit 1 ;;
esac
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
tgz="$tmp/foundry.tar.gz"
url="https://github.com/foundry-rs/foundry/releases/download/$ver/foundry_${ver}_${plat}.tar.gz"
curl -fsSL --retry 3 --retry-delay 2 --connect-timeout 20 -o "$tgz" "$url" || { echo "foundry: download failed: $url"; exit 1; }
if command -v sha256sum >/dev/null 2>&1; then got="$(sha256sum "$tgz" | cut -d' ' -f1)"; else got="$(shasum -a 256 "$tgz" | cut -d' ' -f1)"; fi
[ "$got" = "$sum" ] || { echo "foundry: $url sha256 $got does not match the pinned $sum"; exit 1; }
tar -xzf "$tgz" -C "$tmp"
for b in forge cast anvil chisel; do
  [ -f "$tmp/$b" ] && install -m 0755 "$tmp/$b" "$TOOLCHAIN_BIN/$b"
done
"$TOOLCHAIN_BIN/forge" --version`
}

// Version pins for the recipes above, each kept only here. A release pin
// moves with its sha256 digests, copied from the upstream release's checksums
// file (trufflehog, osv-scanner) or the digests GitHub lists for the release
// assets (echidna and medusa publish no checksums file); see
// TestPinnedReleasesCoverPlatforms. The PyPI pins carry no digest. pytest
// stays on 8.4, the last line that installs on a stock macOS python3 (3.9);
// solc stays on 0.8 because nearly all audited code pins pragma ^0.8, and
// DIEL_SOLC_VERSIONS overrides it. naabuVersion and greywallVersion are also
// the defaults in the web-pentest ensure-naabu.sh and ensure-greywall.sh
// scripts (TestEnsureScriptsMatchRecipePins); NAABU_VERSION and
// GREYWALL_VERSION override both.
const (
	slitherVersion    = "0.11.6"
	solcSelectVersion = "1.2.0"
	solcVersion       = "0.8.39"
	semgrepVersion    = "1.189.0"
	pytestVersion     = "8.4.2"
	naabuVersion      = "2.6.1"
	greywallVersion   = "0.3.7"
)

var (
	trufflehogPin = pin{Version: "3.100.1", SHA256: map[string]string{
		"linux_amd64":  "b2460688116f29ce33f1afe16d14fef3fa3db928e74ba55a6c9fed392c60ad69",
		"linux_arm64":  "017b4f2124199c164579caff85c07839be1c79f6e5908b0f1dd3bccc775c6452",
		"darwin_amd64": "928cb350c72861077e1e05cca1570513418c54ad22a4fd61141f9fc97634c62f",
		"darwin_arm64": "baf7600403c029adcaabbc7efd262c5e26b7c654fb88d7334eb56682aaa2f000",
	}}
	osvScannerPin = pin{Version: "2.7.1", SHA256: map[string]string{
		"linux_amd64":  "fb7dab19a8bd9bbe5c3189f09d4b7ee1820c9553a23bac202648a56efd2f6ee8",
		"linux_arm64":  "983d22fbad9724514e3fcc6acc83b5fa64c5ffa6b0d9f510028f22c1b223ff81",
		"darwin_amd64": "b8420d5485ba792626315f1bf9a5a2046e971d38eea75bf9090c38852dbc3b1b",
		"darwin_arm64": "b22c02877a811c8f78956e8643efa554932b7378f590d13f8e97d4e9448a29f3",
	}}
	echidnaPin = pin{Version: "2.4.0", SHA256: map[string]string{
		"linux_amd64":  "a77a90501dd6269e12807156e9d409b160ce0c87fbb36fe323a896a4fb7a2d1d",
		"linux_arm64":  "9fd8536a7f6510b3177dd3f93d3b78c8c25883d4a1f4fda0ee6939c6ed59df65",
		"darwin_amd64": "fbf5d993102315ec16b82c2d70713621f70f7388681bf55fc894b9917824ca19",
		"darwin_arm64": "e4b8270fa5775aef5ac25f68a412d42a44ea4515e3b754a0083aa77fb839f458",
	}}
	medusaPin = pin{Version: "1.5.1", SHA256: map[string]string{
		"linux_amd64":  "ddfe1517ae9028ef9fc331b00f5a6a9d5406f3fcd11a715d60c6b6fb3e4546d3",
		"darwin_arm64": "a8b38bbd07a60f51e1b96304db58dba441b5053d7a61d1749458f3f7eaf5d3ce",
	}}
)

var (
	trufflehogInstall = pinnedInstall("trufflehog", trufflehogPin,
		func(ver, plat string) string {
			return "https://github.com/trufflesecurity/trufflehog/releases/download/v" + ver + "/trufflehog_" + ver + "_" + plat + ".tar.gz"
		},
		`tar -xzf "$f" -C "$tmp" trufflehog
install -m 0755 "$tmp/trufflehog" "$TOOLCHAIN_BIN/trufflehog"
"$TOOLCHAIN_BIN/trufflehog" --version`)
	osvScannerInstall = pinnedInstall("osv-scanner", osvScannerPin,
		func(ver, plat string) string {
			return "https://github.com/google/osv-scanner/releases/download/v" + ver + "/osv-scanner_" + plat
		},
		`install -m 0755 "$f" "$TOOLCHAIN_BIN/osv-scanner"
"$TOOLCHAIN_BIN/osv-scanner" --version`)
	echidnaInstall = pinnedInstall("echidna", echidnaPin,
		func(ver, plat string) string {
			asset := map[string]string{"linux_amd64": "x86_64-linux", "linux_arm64": "aarch64-linux", "darwin_amd64": "x86_64-macos", "darwin_arm64": "aarch64-macos"}[plat]
			return "https://github.com/crytic/echidna/releases/download/v" + ver + "/echidna-" + ver + "-" + asset + ".tar.gz"
		},
		`tar -xzf "$f" -C "$tmp" echidna
install -m 0755 "$tmp/echidna" "$TOOLCHAIN_BIN/echidna"
"$TOOLCHAIN_BIN/echidna" --version`)
	medusaInstall = pinnedInstall("medusa", medusaPin,
		func(ver, plat string) string {
			asset := map[string]string{"linux_amd64": "linux-x64", "darwin_arm64": "mac-arm64"}[plat]
			return "https://github.com/crytic/medusa/releases/download/v" + ver + "/medusa-" + asset + ".tar.gz"
		},
		`tar -xzf "$f" -C "$tmp" medusa
install -m 0755 "$tmp/medusa" "$TOOLCHAIN_BIN/medusa"
"$TOOLCHAIN_BIN/medusa" --version`)
)

// pin is a release a recipe installs: its version (no leading v) and the
// sha256 of its asset per platform (linux_amd64, linux_arm64, darwin_amd64,
// darwin_arm64; a platform with no upstream build is left out).
type pin struct {
	Version string
	SHA256  map[string]string
}

var pinPlatforms = []struct{ plat, uname string }{
	{"linux_amd64", "Linux/x86_64|Linux/amd64"},
	{"linux_arm64", "Linux/aarch64|Linux/arm64"},
	{"darwin_amd64", "Darwin/x86_64"},
	{"darwin_arm64", "Darwin/arm64"},
}

// pinnedInstall is the install script for release p of name, the foundry
// recipe's download in general form. It picks the platform from uname,
// downloads assetURL(version, platform) with retries, refuses it unless its
// sha256 matches the pin, then runs unpack with the download at $f and a
// scratch dir at $tmp.
func pinnedInstall(name string, p pin, assetURL func(ver, plat string) string, unpack string) string {
	var cases strings.Builder
	for _, pp := range pinPlatforms {
		if sum, ok := p.SHA256[pp.plat]; ok {
			fmt.Fprintf(&cases, "  %s) url=%s; sum=%s ;;\n", pp.uname, assetURL(p.Version, pp.plat), sum)
		}
	}
	return `set -euo pipefail
case "$(uname -s)/$(uname -m)" in
` + cases.String() + `  *) echo "no ` + name + ` ` + p.Version + ` build for $(uname -s)/$(uname -m)"; exit 1 ;;
esac
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
f="$tmp/` + name + `.download"
curl -fsSL --retry 3 --retry-delay 2 --connect-timeout 20 -o "$f" "$url" || { echo "` + name + `: download failed: $url"; exit 1; }
if command -v sha256sum >/dev/null 2>&1; then got="$(sha256sum "$f" | cut -d' ' -f1)"; else got="$(shasum -a 256 "$f" | cut -d' ' -f1)"; fi
[ "$got" = "$sum" ] || { echo "` + name + `: $url sha256 $got does not match the pinned $sum"; exit 1; }
` + unpack
}

// projectDiscoveryRecipe builds the staging recipe for a ProjectDiscovery CLI
// (subfinder, dnsx, httpx, katana). All ship one static binary in a pinned
// release zip with identical naming, so only the tool name and version differ.
func projectDiscoveryRecipe(name, ver string) Recipe {
	return Recipe{
		Name: name,
		// `httpx` collides with the unrelated Python httpx CLI (also exits 0 on
		// -version), so Present() must confirm a genuine PD binary: every PD tool
		// prints "projectdiscovery" or "Current Version" on -version, the Python
		// one prints neither.
		Check: name + ` -version 2>&1 | grep -qiE 'projectdiscovery|current version'`,
		Install: `set -e
ver=` + ver + `
case "$(uname -s)" in Linux) os=linux ;; Darwin) os=macOS ;; *) echo "unsupported OS $(uname -s)"; exit 1 ;; esac
case "$(uname -m)" in x86_64|amd64) arch=amd64 ;; arm64|aarch64) arch=arm64 ;; *) echo "unsupported arch $(uname -m)"; exit 1 ;; esac
tmp="$(mktemp -d)"
curl -sSfL -o "$tmp/` + name + `.zip" \
  "https://github.com/projectdiscovery/` + name + `/releases/download/v${ver}/` + name + `_${ver}_${os}_${arch}.zip"
unzip -o -q -j "$tmp/` + name + `.zip" -d "$tmp"
install -m 0755 "$tmp/` + name + `" "$TOOLCHAIN_BIN/` + name + `"
rm -rf "$tmp"
` + name + ` -version >/dev/null 2>&1`,
	}
}

// Key is a short content hash of the recipes that stage the named tools, or ""
// when none has a recipe. The Actions workflow caches the staged toolchain
// under it, so a changed recipe or tool list stages afresh.
func Key(names []string) string {
	recipes, _ := Resolve(names)
	if len(recipes) == 0 {
		return ""
	}
	sort.Slice(recipes, func(i, j int) bool { return recipes[i].Name < recipes[j].Name })
	h := sha256.New()
	for _, r := range recipes {
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00", r.Name, r.Check, r.Install)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Describe renders a one-line summary of results for a run log.
func Describe(results []Result) string {
	if len(results) == 0 {
		return ""
	}
	parts := make([]string, 0, len(results))
	for _, r := range results {
		parts = append(parts, fmt.Sprintf("%s=%s", r.Name, r.Status))
	}
	return strings.Join(parts, " ")
}
