package omp

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/aeonfun/aeon-next/internal/resumable"
)

// Aeon Next drives one omp binary and its behaviour is version-specific: v18.1.11
// silently drops a headlessly-configured MCP server, v18.1.21 connects it on the
// first non-interactive run (#189/#194). Resolving omp from PATH alone therefore
// picks up whatever happens to be installed, and the run records the version it
// used only after the fact. Pin the version Aeon Next is built against, verify
// what we run against the upstream checksum for that tag, and keep it in a cache
// this tool owns.
const PinnedVersion = "v18.8.3"

// pinnedSums are the upstream SHA256SUMS.txt entries for PinnedVersion. They are
// embedded rather than fetched so a replaced release asset is caught: a checksum
// downloaded from the same tag proves transport integrity only.
var pinnedSums = map[string]string{
	"darwin-arm64": "4421538b6a988527eedf08ec32aa83e27ec31227a3f91028d8f59c103e537b60",
	"darwin-x64":   "2aa5e35fb2c5b1ac1a236efcb245a60e533bd20b95adc14879c166c0cff12cdf",
	"linux-arm64":  "170852b7815ef74e1212f87e69fa7f2730f31716479177df436d3eaa832d8ca5",
	"linux-x64":    "8cb6d6a0035a3c5d9c40a58852ca361569eafc2cecbbeef4521e0fefc8ccbc37",
}

// PathEnv names an explicit omp binary and skips resolution entirely. It is the
// escape hatch for an air-gapped host, a locally built omp, or a deliberate
// version test - the cases where fetching from GitHub is wrong or impossible.
const PathEnv = "AEON_OMP_PATH"

// platformKey is the upstream asset suffix for this host. Go's amd64 is x64 in
// omp's naming.
func platformKey() string {
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	return runtime.GOOS + "-" + arch
}

// downloadBase is where release assets are fetched from. A var so tests can
// point the fetch at a local server instead of GitHub.
var downloadBase = "https://github.com/can1357/oh-my-pi/releases/download/"

func assetURL(version string) string {
	return downloadBase + version + "/omp-" + platformKey()
}

// CacheDir is where a fetched omp is kept, one directory per version so a pin
// bump does not overwrite a binary a previous release still resolves to.
func CacheDir(version string) (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "aeon", "omp", version), nil
}

var versionRe = regexp.MustCompile(`(\d+\.\d+\.\d+)`)

// BinaryVersion reports the version of an omp binary as a bare semver, or an
// error when the binary does not answer --version. omp prints "omp/18.8.3".
func BinaryVersion(path string) (string, error) {
	cmd := exec.Command(path, "--version")
	cmd.Env = HelperEnv()
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s --version: %w", filepath.Base(path), err)
	}
	m := versionRe.FindString(string(out))
	if m == "" {
		return "", fmt.Errorf("%s --version: no version in %q", filepath.Base(path), strings.TrimSpace(string(out)))
	}
	return m, nil
}

func pinnedSemver() string { return strings.TrimPrefix(PinnedVersion, "v") }

// Resolution reports which omp a run would use and why, without fetching. It is
// what doctor renders: the failure this exists to prevent is silent version
// skew, so the resolved version is always stated, never just "found".
type Resolution struct {
	Path    string
	Version string
	Source  string // "env" | "cache" | "path"
	Pinned  string
	Matches bool
	Err     error
	// Skipped names a cached omp that did not answer --version, so the
	// resolution went on to PATH. It is reported so a broken cache is seen.
	Skipped string
}

// Inspect resolves omp the way a run does, so what it reports is the binary
// that really runs. Order is the explicit override, then this tool's own cache
// for the pinned version, then PATH. A set override is final: when it does not
// answer --version, Err says so and nothing else is tried. A cached omp that
// does not answer is skipped (named in Skipped) and PATH is used, exactly as a
// run would. A PATH omp is reported with its real version whether or not it
// matches, so an operator sees the skew instead of guessing at it.
func Inspect(binary string) Resolution {
	res := Resolution{Pinned: pinnedSemver()}
	if p := strings.TrimSpace(os.Getenv(PathEnv)); p != "" {
		res.Path, res.Source = p, "env"
		res.Version, res.Err = BinaryVersion(p)
		res.Matches = res.Version == res.Pinned
		return res
	}
	if dir, err := CacheDir(PinnedVersion); err == nil {
		p := filepath.Join(dir, "omp")
		if st, serr := os.Stat(p); serr == nil && !st.IsDir() {
			v, verr := BinaryVersion(p)
			if verr == nil {
				res.Path, res.Source, res.Version = p, "cache", v
				res.Matches = v == res.Pinned
				return res
			}
			res.Skipped = fmt.Sprintf("cached %s does not run (%v)", p, verr)
		}
	}
	bin := binary
	if bin == "" {
		bin = "omp"
	}
	p, err := exec.LookPath(bin)
	if err != nil {
		res.Err = fmt.Errorf("omp not found on PATH")
		return res
	}
	res.Path, res.Source = p, "path"
	res.Version, res.Err = BinaryVersion(p)
	res.Matches = res.Version == res.Pinned
	return res
}

// Preferred returns the omp a run should use, without fetching and without
// failing on a version mismatch. The override wins, then this tool's cache for
// the pinned version, then PATH. Returning "" means resolve from PATH the way
// the caller always did, so a host with no cache and no override behaves
// exactly as before this pin existed. A broken override also returns "": the
// run itself then fails in resolveBinary instead of using another omp.
//
// It deliberately does not refuse a mismatched PATH omp. Reporting the skew is
// doctor's job; turning it into a hard run failure changes the behaviour of
// every existing install and belongs behind its own decision.
func Preferred(binary string) string {
	r := Inspect(binary)
	switch r.Source {
	case "env", "cache":
		if r.Err == nil {
			return r.Path
		}
	}
	return ""
}

// ResolveBinary is resolveBinary for callers outside this package that run omp
// themselves (auth's usage, models and login calls), so every omp Aeon Next
// starts is the same binary a skill run uses.
func ResolveBinary(binary string) (string, error) { return resolveBinary(binary) }

// resolveBinary is the single execution-time resolver for both one-shot and
// streaming runs. The deliberate override and Aeon Next's pinned cache win;
// binary is the PATH fallback name when neither is available.
//
// A set AEON_OMP_PATH that does not run is an error, never a fallback: an
// operator sets it to pin or stub omp, and running whatever omp is on PATH
// instead would be a different, unpinned version with no sign of it.
func resolveBinary(binary string) (string, error) {
	bin := binary
	if bin == "" {
		bin = "omp"
	}
	r := Inspect(binary)
	if r.Source == "env" {
		if r.Err != nil {
			return "", envError(r)
		}
		return r.Path, nil
	}
	if r.Source == "cache" {
		return r.Path, nil
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return "", fmt.Errorf("omp not found (%s); run `aeon omp setup` to fetch the pinned %s, or install it from https://github.com/can1357/oh-my-pi/releases", bin, PinnedVersion)
	}
	if r.Source == "path" && r.Path == path && !r.Matches {
		warnUnpinned(r)
	}
	return path, nil
}

// unpinnedWarned keeps the unpinned-omp warning to one line per process.
var unpinnedWarned sync.Once

// warnUnpinned says on stderr (a daemon's daemon.log) that a run uses an omp
// from PATH at another version than the pin: doctor names the skew, but a
// daemon tick ran it silently, and a flag the pinned omp knows can fail there.
func warnUnpinned(r Resolution) {
	unpinnedWarned.Do(func() {
		v := r.Version
		if v == "" {
			v = "unknown version"
		}
		fmt.Fprintf(os.Stderr, "warning: running omp %s from PATH (%s), not the pinned %s; run `aeon omp setup` to fetch the pinned build\n", v, r.Path, PinnedVersion)
	})
}

// Ensure returns the path to an omp at the pinned version, fetching it into the
// cache when neither the override nor PATH already provides it. An omp already
// on PATH satisfies it only when the version matches: running a different one is
// the skew this exists to remove, not a convenience to preserve.
func Ensure(binary string, fetch bool) (string, error) {
	return EnsureWith(binary, fetch, nil)
}

// EnsureWith is Ensure with download progress. progress, when not nil, is
// called as bytes arrive with the bytes held so far (a resumed download starts
// above zero) and the asset size, or -1 when the server does not say.
func EnsureWith(binary string, fetch bool, progress func(done, total int64)) (string, error) {
	r := Inspect(binary)
	if r.Source == "env" {
		if r.Err != nil {
			return "", envError(r)
		}
		return r.Path, nil
	}
	if r.Err == nil && r.Matches {
		return r.Path, nil
	}
	if !fetch {
		if r.Err != nil {
			return "", r.Err
		}
		return "", fmt.Errorf("omp %s resolved but Aeon Next is pinned to %s; set %s or allow a fetch", r.Version, r.Pinned, PathEnv)
	}
	return fetchPinned(progress)
}

// envError is the one message for a set but unusable override.
func envError(r Resolution) error {
	return fmt.Errorf("%s=%s is not a usable omp: %w; fix it or unset it", PathEnv, r.Path, r.Err)
}

// The asset is about 200 MB, so the fetch must survive a slow or flaky link
// (#548). Nothing bounds the whole transfer: a slow download that keeps moving
// is fine. What is bounded is waiting for response headers and any stretch with
// no bytes at all. Vars so tests can shrink them.
var (
	fetchHeaderTimeout = 60 * time.Second
	fetchIdleTimeout   = 60 * time.Second
	fetchAttempts      = 5
	fetchBackoff       = 2 * time.Second
)

// fetchPinned downloads the pinned asset, verifies it against the embedded
// upstream checksum, and installs it into the cache atomically.
//
// The download goes to omp.part in the cache dir and is kept across failures,
// so a cut connection or a later `aeon omp setup` resumes with a Range
// request instead of starting over. Each attempt re-requests the github.com
// address because the signed address it redirects to expires. The checksum is
// taken over the whole file at the end; a mismatch deletes the part so a
// corrupt file is never resumed.
func fetchPinned(progress func(done, total int64)) (string, error) {
	key := platformKey()
	want, ok := pinnedSums[key]
	if !ok {
		return "", fmt.Errorf("no pinned omp for %s; set %s to a local binary", key, PathEnv)
	}
	dir, err := CacheDir(PinnedVersion)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	final := filepath.Join(dir, "omp")
	part := filepath.Join(dir, "omp.part")
	url := assetURL(PinnedVersion)

	// Two setups at once (the CLI and the TUI, or two terminals) would write
	// the same omp.part. The second waits for the first, then uses what it
	// installed instead of downloading again.
	release, err := resumable.Lock(filepath.Join(dir, "omp.part.lock"), part, fetchLockPoll, fetchLockStall)
	if err != nil {
		return "", fmt.Errorf("fetch omp %s: %w\n%s", PinnedVersion, err, manualInstallHint(url, want, ""))
	}
	defer release()
	if got, err := resumable.SHA256(final); err == nil && got == want {
		return final, nil
	}

	lastErr := resumable.Download(context.Background(), resumable.Options{
		HeaderTimeout: fetchHeaderTimeout,
		IdleTimeout:   fetchIdleTimeout,
		Attempts:      fetchAttempts,
		Backoff:       fetchBackoff,
	}, func() (*http.Request, error) { return http.NewRequest(http.MethodGet, url, nil) }, part, progress)
	if lastErr != nil {
		return "", fmt.Errorf("fetch omp %s: %w\n%s", PinnedVersion, lastErr, manualInstallHint(url, want, part))
	}

	got, err := resumable.SHA256(part)
	if err != nil {
		return "", err
	}
	if got != want {
		os.Remove(part)
		return "", fmt.Errorf("omp %s checksum mismatch for %s: got %s, want %s; the download was deleted\n%s", PinnedVersion, key, got, want, manualInstallHint(url, want, ""))
	}
	if err := os.Chmod(part, 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(part, final); err != nil {
		return "", err
	}
	return final, nil
}

// How often a waiting setup retries the download lock, and how long it waits
// with the holder's omp.part not changing before giving up. The holder bounds
// its own stalls (header and idle timeouts, a few attempts), so a lock held
// with no progress for this long is not going to finish.
var (
	fetchLockPoll  = 200 * time.Millisecond
	fetchLockStall = 3 * time.Minute
)

// manualInstallHint is the way out when the fetch cannot finish: rerun to
// resume, or download the asset some other way and point Aeon Next at it.
func manualInstallHint(url, sum, part string) string {
	var b strings.Builder
	if part != "" {
		if st, err := os.Stat(part); err == nil && st.Size() > 0 {
			fmt.Fprintf(&b, "%d bytes are kept in %s; run `aeon omp setup` again to resume.\n", st.Size(), part)
		}
	}
	fmt.Fprintf(&b, "Or download %s yourself, check its sha256 is %s, make it executable and set %s to its path.", url, sum, PathEnv)
	return b.String()
}
