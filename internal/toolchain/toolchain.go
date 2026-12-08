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

	"github.com/aeonfun/aeon-next/internal/procgroup"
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
	"AEON_SOLC_VERSIONS": true, "NAABU_VERSION": true, "GREYWALL_VERSION": true,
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
"$vdir/bin/pip" install --quiet slither-analyzer
for b in slither crytic-compile solc-select; do
  [ -x "$vdir/bin/$b" ] && ln -sf "$vdir/bin/$b" "$TOOLCHAIN_BIN/$b"
done
[ -x "$TOOLCHAIN_BIN/slither" ]`,
	},
	// solc via solc-select. slither, echidna and medusa call the solc on PATH;
	// forge keeps its own compilers in ~/.svm, which none of them read, so a host
	// with only foundry has no solc for them, and an offline (local: / fixture:)
	// audit must not fetch one mid-run. Installs every version in
	// AEON_SOLC_VERSIONS (space separated, default "latest") and selects the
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
  "$vdir/bin/pip" install --quiet solc-select
  for b in solc solc-select; do
    [ -x "$vdir/bin/$b" ] && ln -sf "$vdir/bin/$b" "$TOOLCHAIN_BIN/$b"
  done
  ss="$TOOLCHAIN_BIN/solc-select"
elif [ ! -x "$TOOLCHAIN_BIN/solc" ] && [ -x "$(dirname "$ss")/solc" ]; then
  ln -sf "$(dirname "$ss")/solc" "$TOOLCHAIN_BIN/solc"
fi
versions="${AEON_SOLC_VERSIONS:-latest}"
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
"$vdir/bin/pip" install --quiet semgrep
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
"$vdir/bin/pip" install --quiet pytest
printf '#!/bin/sh\nexec "%s/bin/python3" "$@"\n' "$vdir" > "$TOOLCHAIN_BIN/python3"
chmod 0755 "$TOOLCHAIN_BIN/python3"
ln -sf "$vdir/bin/pytest" "$TOOLCHAIN_BIN/pytest"
"$TOOLCHAIN_BIN/python3" -c 'import pytest'`,
	},
	"trufflehog": {
		Name:  "trufflehog",
		Check: "command -v trufflehog >/dev/null 2>&1",
		Install: `set -e
curl -sSfL https://raw.githubusercontent.com/trufflesecurity/trufflehog/main/scripts/install.sh \
  | sh -s -- -b "$TOOLCHAIN_BIN"`,
	},
	"osv-scanner": {
		Name:  "osv-scanner",
		Check: "osv-scanner --version >/dev/null 2>&1",
		Install: `set -e
case "$(uname -s)" in Linux) os=linux ;; Darwin) os=darwin ;; *) echo "unsupported OS $(uname -s)"; exit 1 ;; esac
case "$(uname -m)" in x86_64|amd64) arch=amd64 ;; arm64|aarch64) arch=arm64 ;; *) echo "unsupported arch $(uname -m)"; exit 1 ;; esac
curl -sSfL -o "$TOOLCHAIN_BIN/osv-scanner" \
  "https://github.com/google/osv-scanner/releases/latest/download/osv-scanner_${os}_${arch}"
chmod +x "$TOOLCHAIN_BIN/osv-scanner"`,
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
ver="${NAABU_VERSION:-2.6.1}"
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
ver="${GREYWALL_VERSION:-0.3.7}"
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
	// echidna and medusa ship as release archives. The unauthenticated GitHub API
	// (60/hr, shared across a runner) can rate-limit release discovery; a miss is
	// a best-effort skip, exactly as canon records echidna=skipped/medusa=skipped.
	// The asset is picked for this host's OS and arch, and Check runs the binary
	// rather than only finding it: a linux build dropped on a macOS host is on
	// PATH but cannot exec, and must not count as present.
	"echidna": {
		Name:  "echidna",
		Check: "echidna --version >/dev/null 2>&1",
		Install: `set -e
case "$(uname -s)" in Linux) os=linux ;; Darwin) os=macos ;; *) echo "unsupported OS $(uname -s)"; exit 1 ;; esac
case "$(uname -m)" in x86_64|amd64) arch=x86_64 ;; arm64|aarch64) arch=aarch64 ;; *) echo "unsupported arch $(uname -m)"; exit 1 ;; esac
url="$(curl -fsSL https://api.github.com/repos/crytic/echidna/releases/latest \
  | grep -oE "https://[^\"]*${arch}-${os}[^\"]*\.tar\.gz" | grep -v sigstore | head -n1)"
[ -n "$url" ]
curl -fsSL "$url" | tar -xz -C "$TOOLCHAIN_BIN"
chmod +x "$TOOLCHAIN_BIN/echidna"`,
	},
	"medusa": {
		Name:  "medusa",
		Check: "medusa --version >/dev/null 2>&1",
		Install: `set -e
case "$(uname -s)/$(uname -m)" in
  Linux/x86_64|Linux/amd64) asset=linux-x64 ;;
  Darwin/arm64|Darwin/aarch64) asset=mac-arm64 ;;
  *) echo "no medusa release for $(uname -s)/$(uname -m)"; exit 1 ;;
esac
url="$(curl -fsSL https://api.github.com/repos/crytic/medusa/releases/latest \
  | grep -oE "https://[^\"]*medusa-${asset}\.(tar\.gz|zip)" | head -n1)"
[ -n "$url" ]
tmp="$(mktemp -d)"
f="$tmp/medusa.archive"
curl -fsSL "$url" -o "$f"
case "$url" in
  *.zip) unzip -o -j "$f" -d "$tmp" ;;
  *)     tar -xz -C "$tmp" -f "$f" ;;
esac
m="$(find "$tmp" -name medusa -type f | head -n1)"
[ -n "$m" ]
install -m 0755 "$m" "$TOOLCHAIN_BIN/medusa"`,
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
