package update

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/resumable"
)

// LauncherBin is the engine the ./aeon launcher builds and runs.
func LauncherBin(ws string) string { return filepath.Join(ws, ".aeon", "bin", "aeon") }

// managedByPackageManager reports a binary Homebrew (or another package
// manager) owns: it is upgraded there, never replaced in place.
func managedByPackageManager(p string) bool {
	for _, m := range []string{"/Cellar/", "/Caskroom/", "/nix/store/", "/usr/bin/"} {
		if strings.Contains(p, m) {
			return true
		}
	}
	return false
}

// SelfTarget is this binary's path when it is a release install `update` may
// replace, else "".
func SelfTarget(isRelease bool) string {
	if !isRelease {
		return ""
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	if managedByPackageManager(exe) {
		return ""
	}
	return exe
}

// Obtain gets the engine at ref into dir: the release archive for this
// platform when ref is a released tag (its sha256 checked against the
// release's checksums.txt), else a build from source. src is the fetched
// source tree when it built one ("" otherwise); the caller removes it.
func Obtain(ctx context.Context, gh GitHub, repo, ref, dir string, out io.Writer) (bin, src string, err error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	bin = filepath.Join(dir, "aeon-"+branchSafe(Display(ref)))
	// dl is set when the release archive download itself failed; its bytes
	// stay in the part file only as long as nothing else replaces this engine.
	var dl *archiveDownloadError
	if IsTag(ref) {
		err := downloadRelease(ctx, gh, repo, ref, bin, out)
		if err == nil {
			return bin, "", nil
		}
		if ctx.Err() != nil {
			// Ctrl-C: stop here, never start a source build on a dead context.
			return "", "", withResumeHint(err)
		}
		if errors.As(err, &dl) {
			fmt.Fprintf(out, "could not download the release binary for %s/%s (%v); building from source\n", runtime.GOOS, runtime.GOARCH, err)
		} else {
			fmt.Fprintf(out, "no release binary for %s/%s (%v); building from source\n", runtime.GOOS, runtime.GOARCH, err)
		}
	}
	// A failed source build leaves the kept archive bytes as the way forward,
	// so its error names them; a working build makes them moot.
	failed := func(err error) error {
		if dl != nil {
			return withResumeHint(fmt.Errorf("%w; the release download also failed: %w", err, dl))
		}
		return err
	}
	fmt.Fprintf(out, "fetching %s@%s\n", repo, Display(ref))
	src, _, err = FetchSource(ctx, repo, ref)
	if err != nil {
		return "", "", failed(err)
	}
	fmt.Fprintln(out, "building the engine")
	if err := Build(ctx, src, ref, bin); err != nil {
		_ = os.RemoveAll(src)
		return "", "", failed(err)
	}
	return bin, src, nil
}

// archiveDownloadError is a release archive download that failed on the way
// (network, stall, cancel), as opposed to a release with no archive for this
// platform. part is where the bytes that did arrive are kept.
type archiveDownloadError struct {
	err  error
	part string
}

func (e *archiveDownloadError) Error() string { return e.err.Error() }
func (e *archiveDownloadError) Unwrap() error { return e.err }

// withResumeHint adds where the partial archive is kept when err comes from a
// failed archive download and the part file still holds bytes.
func withResumeHint(err error) error {
	var dl *archiveDownloadError
	if !errors.As(err, &dl) {
		return err
	}
	st, serr := os.Stat(dl.part)
	if serr != nil || st.Size() == 0 {
		return err
	}
	return fmt.Errorf("%w\n%d bytes are kept in %s; run the update again to resume", err, st.Size(), dl.part)
}

// downloadOptions bound the archive download; a var so tests can shrink them.
var downloadOptions resumable.Options

// How often a second update waits for the first one's download, and how long it
// waits with the .part file not growing before giving up.
var (
	downloadLockPoll  = 200 * time.Millisecond
	downloadLockStall = 3 * time.Minute
)

func downloadRelease(ctx context.Context, gh GitHub, repo, tag, dst string, out io.Writer) error {
	rel, err := gh.ReleaseByTag(ctx, repo, tag)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("aeon_%s_%s_%s.tar.gz", strings.TrimPrefix(tag, "v"), runtime.GOOS, runtime.GOARCH)
	var archive, sums *Asset
	for i := range rel.Assets {
		switch rel.Assets[i].Name {
		case name:
			archive = &rel.Assets[i]
		case "checksums.txt":
			sums = &rel.Assets[i]
		}
	}
	if archive == nil || sums == nil {
		return fmt.Errorf("release %s has no %s and checksums.txt", tag, name)
	}
	var sumBuf bytes.Buffer
	if err := gh.Download(ctx, *sums, &sumBuf); err != nil {
		return err
	}
	want := ""
	sc := bufio.NewScanner(&sumBuf)
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) == 2 && f[1] == name {
			want = f[0]
		}
	}
	if want == "" {
		return fmt.Errorf("checksum mismatch for %s; not installed", name)
	}

	// The archive can be tens of MB, so it goes to a .part file that survives a
	// cut connection: the next attempt, or the next `aeon update`, asks for
	// the rest with a Range request (#580). Two updates at once share one part
	// file, so the second waits for the first.
	part := dst + ".part"
	unlock, err := resumable.Lock(part+".lock", part, downloadLockPoll, downloadLockStall)
	if err != nil {
		return err
	}
	defer unlock()
	if err := gh.DownloadFile(ctx, *archive, part, downloadOptions, downloadProgress(out, name)); err != nil {
		return &archiveDownloadError{err: err, part: part}
	}
	got, err := resumable.SHA256(part)
	if err != nil {
		return err
	}
	if got != want {
		os.Remove(part)
		return fmt.Errorf("checksum mismatch for %s; not installed", name)
	}
	if err := extractBinary(part, name, dst); err != nil {
		return err
	}
	os.Remove(part)
	return nil
}

// downloadProgress prints a line at most every two seconds while an archive
// arrives, so a slow link shows it is still moving.
func downloadProgress(out io.Writer, name string) func(done, total int64) {
	if out == nil {
		return nil
	}
	var last time.Time
	return func(done, total int64) {
		if time.Since(last) < 2*time.Second && done != total {
			return
		}
		last = time.Now()
		if total > 0 {
			fmt.Fprintf(out, "downloading %s: %d of %d MB\n", name, done>>20, total>>20)
		} else {
			fmt.Fprintf(out, "downloading %s: %d MB\n", name, done>>20)
		}
	}
}

// extractBinary writes the aeon binary from the .tar.gz at archive to dst.
func extractBinary(archive, name, dst string) error {
	af, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer af.Close()
	zr, err := gzip.NewReader(af)
	if err != nil {
		return err
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return fmt.Errorf("%s has no aeon binary", name)
		}
		if err != nil {
			return err
		}
		if filepath.Base(h.Name) != "aeon" || h.Typeflag != tar.TypeReg {
			continue
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, io.LimitReader(tr, 512<<20))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	}
}

// Probe asks a binary whether it speaks this update protocol, so an update
// never hands off to an engine too old to finish it.
func Probe(bin string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "update", "apply", "--protocol").Output()
	if err != nil || strings.TrimSpace(string(out)) != Protocol {
		return fmt.Errorf("%s cannot finish an update (it predates `aeon update`)", filepath.Base(bin))
	}
	return nil
}

// Protocol is the update handoff version `update apply --protocol` prints.
const Protocol = "1"

// swapState records the last engine swap, for rollback.
type swapState struct {
	From    string    `json:"from"`
	To      string    `json:"to"`
	Targets []string  `json:"targets"`
	At      time.Time `json:"at"`
	// Sums are the sha256 of each engine the update installed, so a later
	// rebuild (which replaces .prev too) is never rolled back to a stale copy.
	Sums map[string]string `json:"sums,omitempty"`
}

func fileSum(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func stateFile(ws string) string { return filepath.Join(ws, ".aeon", "update-state.json") }

// SwapEngines puts newBin in place of the local engines: the launcher's build
// (when there is one) and self (a release-installed binary, "" for none). The
// old copy of each is kept as <path>.prev; each new copy must run and read the
// workspace, or every swap is undone.
func SwapEngines(ws, newBin, from, to, commit, self string, out io.Writer) ([]string, error) {
	var targets []string
	if _, err := os.Stat(LauncherBin(ws)); err == nil {
		targets = append(targets, LauncherBin(ws))
	}
	if self != "" && self != newBin {
		targets = append(targets, self)
	}
	var done []string
	for _, t := range targets {
		if err := installBinary(newBin, t, ws); err != nil {
			for _, d := range done {
				_ = restoreBinary(d)
			}
			return nil, fmt.Errorf("new engine at %s failed its check, kept the old one: %w", t, err)
		}
		done = append(done, t)
		fmt.Fprintf(out, "engine %s -> %s (old copy kept as %s.prev)\n", t, Display(to), filepath.Base(t))
	}
	if len(done) > 0 && done[0] == LauncherBin(ws) {
		writeLauncherStamp(ws, to, commit)
	}
	if len(done) == 0 {
		return nil, nil
	}
	sums := map[string]string{}
	for _, d := range done {
		sums[d] = fileSum(d)
	}
	raw, _ := json.MarshalIndent(swapState{From: from, To: to, Targets: done, At: time.Now().UTC(), Sums: sums}, "", "  ")
	return done, ledger.WriteFileAtomic(stateFile(ws), raw, 0o644)
}

// writeLauncherStamp tells the launcher which pinned ref its build is, so it
// does not rebuild what the update just put in place.
func writeLauncherStamp(ws, ref, commit string) {
	dir := filepath.Join(ws, ".aeon")
	_ = os.WriteFile(filepath.Join(dir, "engine.ref"), []byte(ref+"\n"), 0o644)
	if commit != "" {
		_ = os.WriteFile(filepath.Join(dir, "engine.sha"), []byte(commit+"\n"), 0o644)
	}
}

// installBinary copies src over dst keeping dst.prev, then runs the new copy:
// `version`, and `update verify` in the workspace (it must load aeon.toml).
// A copy that fails either is swapped back out.
func installBinary(src, dst, ws string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	tmp := dst + ".new"
	if err := os.WriteFile(tmp, data, 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(dst); err == nil {
		if err := os.Rename(dst, dst+".prev"); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = restoreBinary(dst)
		return err
	}
	if err := checkBinary(dst, ws); err != nil {
		_ = restoreBinary(dst)
		return err
	}
	return nil
}

func checkBinary(bin, ws string) error {
	for _, args := range [][]string{{"version"}, {"update", "verify"}} {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = ws
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			return fmt.Errorf("%s %s: %v: %s", filepath.Base(bin), strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// restoreBinary puts dst.prev back as dst.
func restoreBinary(dst string) error {
	if _, err := os.Stat(dst + ".prev"); err != nil {
		return fmt.Errorf("no previous engine kept at %s.prev", dst)
	}
	return os.Rename(dst+".prev", dst)
}

// RollbackEngines puts back the engines the last update replaced.
func RollbackEngines(ws string) ([]string, string, error) {
	raw, err := os.ReadFile(stateFile(ws))
	if err != nil {
		return nil, "", nil
	}
	var st swapState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, "", err
	}
	var done []string
	for _, t := range st.Targets {
		if want := st.Sums[t]; want != "" && fileSum(t) != want {
			// Replaced since the update (a launcher rebuild, a reinstall):
			// its .prev is not the engine this update replaced.
			continue
		}
		if err := restoreBinary(t); err != nil {
			return done, st.From, err
		}
		done = append(done, t)
		if t == LauncherBin(ws) {
			writeLauncherStamp(ws, st.From, "")
		}
	}
	_ = os.Remove(stateFile(ws))
	return done, st.From, nil
}
