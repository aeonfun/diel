//go:build !windows

// Package install runs install.sh against a fake GitHub Release served over TLS,
// so the script's download, checksum and install paths are exercised for real
// without touching the network.
package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const tag = "v9.9.9"

type release struct {
	asset     string
	archive   []byte
	checksums string
}

func fakeRelease(t *testing.T) release {
	t.Helper()
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skipf("no release asset for %s", runtime.GOARCH)
	}
	bin := []byte(`#!/bin/sh
[ -n "${DIEL_FAKE_LOG:-}" ] && echo "$*" >> "$DIEL_FAKE_LOG"
if [ "$1" = omp ] && [ -n "${FAKE_OMP_FAIL:-}" ]; then echo "omp: download failed" >&2; exit 1; fi
echo 'diel 9.9.9 (fake)'
`)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "diel", Mode: 0o755, Size: int64(len(bin))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(bin); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	asset := fmt.Sprintf("diel_9.9.9_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	sum := sha256.Sum256(buf.Bytes())
	return release{
		asset:     asset,
		archive:   buf.Bytes(),
		checksums: hex.EncodeToString(sum[:]) + "  " + asset + "\n",
	}
}

type result struct {
	out  string
	err  error
	bin  string
	home string
}

// opts shapes one install.sh run. existing is written to the install path
// first; pathDir is searched before the system PATH; home is reused when set
// (a second install on the same machine); shell is $SHELL (unset when empty);
// interp runs the script (sh by default); env is added last.
type opts struct {
	arg, existing, pathDir, home, shell, interp string
	env                                         []string
}

func runInstall(t *testing.T, rel release, arg, existing, pathDir string) result {
	t.Helper()
	return runInstallWith(t, rel, opts{arg: arg, existing: existing, pathDir: pathDir})
}

// runInstallWith serves rel under /<tag>/ and runs install.sh.
func runInstallWith(t *testing.T, rel release, o opts) result {
	t.Helper()
	mux := http.NewServeMux()
	if rel.archive != nil {
		mux.HandleFunc("/"+tag+"/"+rel.asset, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(rel.archive) })
	}
	mux.HandleFunc("/"+tag+"/checksums.txt", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(rel.checksums)) })
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)

	home := o.home
	if home == "" {
		home = t.TempDir()
	}
	caFile := filepath.Join(home, "ca.pem")
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(caFile, ca, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".curlrc"), []byte("cacert = \""+caFile+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(home, "bin")
	bin := filepath.Join(binDir, "diel")
	if o.existing != "" {
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bin, []byte(o.existing), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	path := "/usr/bin:/bin:/usr/sbin:/sbin"
	if o.pathDir != "" {
		path = o.pathDir + ":" + path
	}
	interp := o.interp
	if interp == "" {
		interp = "sh"
	}
	cmd := exec.Command(interp, script, o.arg)
	cmd.Env = []string{
		"HOME=" + home,
		"PATH=" + path,
		"CURL_HOME=" + home,
		"CURL_CA_BUNDLE=" + caFile,
		"GH_CONFIG_DIR=" + filepath.Join(home, "gh"),
		"DIEL_DOWNLOAD_BASE=" + srv.URL,
		"DIEL_API_BASE=" + srv.URL,
		"DIEL_INSTALL_DIR=" + binDir,
	}
	if o.shell != "" {
		cmd.Env = append(cmd.Env, "SHELL="+o.shell)
	}
	cmd.Env = append(cmd.Env, o.env...)
	out, err := cmd.CombinedOutput()
	return result{out: string(out), err: err, bin: bin, home: home}
}

func TestInstallsVerifiedRelease(t *testing.T) {
	rel := fakeRelease(t)
	for _, arg := range []string{tag, strings.TrimPrefix(tag, "v")} {
		r := runInstall(t, rel, arg, "", "")
		if r.err != nil {
			t.Fatalf("install %s failed: %v\n%s", arg, r.err, r.out)
		}
		fi, err := os.Stat(r.bin)
		if err != nil {
			t.Fatalf("install %s left no binary: %v\n%s", arg, err, r.out)
		}
		if fi.Mode().Perm()&0o111 == 0 {
			t.Errorf("installed binary is not executable: %v", fi.Mode())
		}
		ran, err := exec.Command(r.bin).Output()
		if err != nil || !strings.Contains(string(ran), "diel 9.9.9") {
			t.Errorf("installed binary does not run: %v %q", err, ran)
		}
		if !strings.Contains(r.out, "export PATH=") {
			t.Errorf("no PATH line for the current terminal:\n%s", r.out)
		}
	}
}

// Every failure leaves the machine as it was: an existing binary is untouched
// and no partial file is left in the install directory.
func TestInstallRefusesBadRelease(t *testing.T) {
	good := fakeRelease(t)
	tampered := good
	tampered.archive = append(append([]byte{}, good.archive...), 0)
	noEntry := good
	noEntry.checksums = strings.Repeat("0", 64) + "  diel_9.9.9_plan9_mips.tar.gz\n"
	missing := good
	missing.archive = nil

	for _, tc := range []struct {
		name string
		rel  release
		want string
	}{
		{"tampered archive", tampered, "checksum mismatch"},
		{"no checksum entry", noEntry, "no entry for"},
		{"asset missing", missing, "could not download"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const old = "#!/bin/sh\necho old\n"
			r := runInstall(t, tc.rel, tag, old, "")
			if r.err == nil {
				t.Fatalf("install succeeded on a bad release:\n%s", r.out)
			}
			if !strings.Contains(r.out, tc.want) {
				t.Errorf("output does not say %q:\n%s", tc.want, r.out)
			}
			got, err := os.ReadFile(r.bin)
			if err != nil || string(got) != old {
				t.Errorf("existing binary changed: %q, %v", got, err)
			}
			leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(r.bin), ".diel.new.*"))
			if len(leftovers) > 0 {
				t.Errorf("partial install left behind: %v", leftovers)
			}
		})
	}
}

// With no latest release to find, the hint points at a Diel release, never
// a tag from before the rename (those have no diel assets).
func TestInstallLatestNotFoundHint(t *testing.T) {
	r := runInstall(t, fakeRelease(t), "latest", "", "")
	if r.err == nil {
		t.Fatalf("install succeeded with no release:\n%s", r.out)
	}
	if !strings.Contains(r.out, "pass the tag of a Diel release") || strings.Contains(r.out, "v0.") {
		t.Errorf("hint:\n%s", r.out)
	}
}

// A private repo 404s the public download URL; a logged-in gh fetches the same
// assets instead, and they are verified exactly as a public download would be.
func TestInstallFallsBackToGH(t *testing.T) {
	rel := fakeRelease(t)
	assets := t.TempDir()
	if err := os.WriteFile(filepath.Join(assets, rel.asset), rel.archive, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "checksums.txt"), []byte(rel.checksums), 0o644); err != nil {
		t.Fatal(err)
	}
	stub := t.TempDir()
	gh := `#!/bin/sh
echo "$*" >> "` + filepath.Join(stub, "calls") + `"
case "$1 $2" in
"auth status") exit 0 ;;
"release download")
  while [ $# -gt 0 ]; do [ "$1" = --dir ] && dir=$2; shift; done
  cp "` + assets + `"/* "$dir"/ ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(stub, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	private := rel
	private.archive = nil
	private.checksums = ""
	r := runInstall(t, private, tag, "", stub)
	if r.err != nil {
		t.Fatalf("gh fallback failed: %v\n%s", r.err, r.out)
	}
	if ran, err := exec.Command(r.bin).Output(); err != nil || !strings.Contains(string(ran), "diel 9.9.9") {
		t.Fatalf("installed binary does not run: %v %q", err, ran)
	}
	calls, _ := os.ReadFile(filepath.Join(stub, "calls"))
	if !strings.Contains(string(calls), "release download "+tag+" --repo aeonfun/diel") {
		t.Errorf("gh was not asked for the release: %q", calls)
	}

	tampered := rel
	tampered.archive = append(append([]byte{}, rel.archive...), 0)
	if err := os.WriteFile(filepath.Join(assets, rel.asset), tampered.archive, 0o644); err != nil {
		t.Fatal(err)
	}
	r = runInstall(t, private, tag, "", stub)
	if r.err == nil || !strings.Contains(r.out, "checksum mismatch") {
		t.Fatalf("a tampered gh download was installed:\n%s", r.out)
	}
}

// A fresh Mac has no ~/.local/bin on PATH, so a new terminal would answer
// "command not found". When the user agrees (a terminal prompt, or
// DIEL_MODIFY_PATH=1) the installer adds the directory to the profile the
// user's shell reads, once, and prints the line for the current terminal.
// With no terminal and no opt-in it only prints the line.
func TestInstallAddsDirToPath(t *testing.T) {
	rel := fakeRelease(t)
	bashRC := ".bashrc"
	if runtime.GOOS == "darwin" {
		bashRC = ".bash_profile"
	}
	// bash fills in an unset SHELL from the login shell; dash leaves it unset,
	// which is the case `set -u` must survive.
	dash, _ := exec.LookPath("dash")
	for _, tc := range []struct {
		name, shell, interp, rc string
	}{
		{"zsh", "/bin/zsh", "", ".zshrc"},
		{"bash", "/bin/bash", "", bashRC},
		{"unset SHELL", "", dash, ".profile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.shell == "" && tc.interp == "" {
				t.Skip("dash not installed")
			}
			home := t.TempDir()
			for i := 0; i < 2; i++ {
				r := runInstallWith(t, rel, opts{arg: tag, home: home, shell: tc.shell, interp: tc.interp, env: []string{"DIEL_MODIFY_PATH=1"}})
				if r.err != nil {
					t.Fatalf("install %d failed: %v\n%s", i+1, r.err, r.out)
				}
			}
			b, err := os.ReadFile(filepath.Join(home, tc.rc))
			if err != nil {
				t.Fatalf("no %s written: %v", tc.rc, err)
			}
			line := `export PATH="` + filepath.Join(home, "bin") + `:$PATH"`
			if n := strings.Count(string(b), line); n != 1 {
				t.Fatalf("%s has the PATH line %d times after two installs, want once:\n%s", tc.rc, n, b)
			}
		})
	}

	t.Run("a new zsh finds diel", func(t *testing.T) {
		zsh, err := exec.LookPath("zsh")
		if err != nil {
			t.Skip("zsh not installed")
		}
		home := t.TempDir()
		if r := runInstallWith(t, rel, opts{arg: tag, home: home, shell: "/bin/zsh", env: []string{"DIEL_MODIFY_PATH=1"}}); r.err != nil {
			t.Fatalf("install failed: %v\n%s", r.err, r.out)
		}
		cmd := exec.Command(zsh, "-i", "-c", "command -v diel")
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) != filepath.Join(home, "bin", "diel") {
			t.Fatalf("a new interactive zsh does not find diel: %v %q", err, out)
		}
	})

	t.Run("left alone", func(t *testing.T) {
		for _, o := range []opts{
			{arg: tag, shell: "/bin/zsh", env: []string{"DIEL_NO_MODIFY_PATH=1"}},
			{arg: tag, shell: "/bin/zsh", env: []string{"DIEL_NO_MODIFY_PATH=1", "DIEL_MODIFY_PATH=1"}},
			{arg: tag, shell: "/bin/zsh", env: []string{"DIEL_MODIFY_PATH=0"}},
			{arg: tag, shell: "/bin/zsh", env: []string{"DIEL_MODIFY_PATH=false"}},
			{arg: tag, shell: "/bin/zsh"},
			{arg: tag, shell: "/bin/bash"},
			{arg: tag, shell: "/usr/bin/fish"},
		} {
			r := runInstallWith(t, rel, o)
			if r.err != nil {
				t.Fatalf("install failed: %v\n%s", r.err, r.out)
			}
			for _, rc := range []string{".zshrc", ".bashrc", ".bash_profile", ".profile", ".config/fish/config.fish"} {
				if _, err := os.Stat(filepath.Join(r.home, rc)); err == nil {
					t.Errorf("SHELL=%s %v: %s was written", o.shell, o.env, rc)
				}
			}
			if !strings.Contains(r.out, "is not on PATH") {
				t.Errorf("SHELL=%s %v: no hint printed:\n%s", o.shell, o.env, r.out)
			}
			// The next step must work in this shell, which cannot find a bare diel.
			if want := "next: " + r.bin + " init my-agent"; !strings.Contains(r.out, want) {
				t.Errorf("SHELL=%s %v: next step does not use the full path %q:\n%s", o.shell, o.env, want, r.out)
			}
		}
	})
}

// Ubuntu's /bin/sh is dash, not bash: the script must run under it.
func TestInstallRunsUnderDash(t *testing.T) {
	dash, err := exec.LookPath("dash")
	if err != nil {
		t.Skip("dash not installed")
	}
	r := runInstallWith(t, fakeRelease(t), opts{arg: tag, shell: "/bin/bash", interp: dash})
	if r.err != nil {
		t.Fatalf("install under dash failed: %v\n%s", r.err, r.out)
	}
	if _, err := os.Stat(r.bin); err != nil {
		t.Fatalf("no binary installed under dash: %v", err)
	}
}

// The installer fetches the pinned omp so the first run works without the user
// learning a second tool. A failed fetch still leaves diel installed and
// says how to retry; DIEL_NO_OMP=1 skips it.
func TestInstallFetchesOMP(t *testing.T) {
	rel := fakeRelease(t)
	for _, tc := range []struct {
		name      string
		env       []string
		wantSetup bool
		wantOut   string
	}{
		{"fetched", nil, true, "fetching omp"},
		{"fetch fails", []string{"FAKE_OMP_FAIL=1"}, true, "could not fetch omp; diel is installed, retry with: diel omp setup"},
		{"skipped", []string{"DIEL_NO_OMP=1"}, false, ""},
		{"0 is off", []string{"DIEL_NO_OMP=0"}, true, "fetching omp"},
		{"no is off", []string{"DIEL_NO_OMP=no"}, true, "diel/omp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "calls")
			r := runInstallWith(t, rel, opts{arg: tag, shell: "/bin/zsh", env: append([]string{"DIEL_FAKE_LOG=" + log}, tc.env...)})
			if r.err != nil {
				t.Fatalf("install failed: %v\n%s", r.err, r.out)
			}
			if _, err := os.Stat(r.bin); err != nil {
				t.Fatalf("diel not installed: %v", err)
			}
			calls, _ := os.ReadFile(log)
			if got := strings.Contains(string(calls), "omp setup"); got != tc.wantSetup {
				t.Errorf("omp setup called = %v, want %v (calls %q)", got, tc.wantSetup, calls)
			}
			if !strings.Contains(r.out, tc.wantOut) {
				t.Errorf("output does not say %q:\n%s", tc.wantOut, r.out)
			}
			if !strings.Contains(r.out, "init my-agent") {
				t.Errorf("no next step printed:\n%s", r.out)
			}
		})
	}
}

// pass is the optional secret store: the installer adds pass and gnupg with
// Homebrew (no sudo) only when asked (a terminal prompt, or
// DIEL_WITH_PASS=1), otherwise says how; it says which package to install
// when there is no Homebrew, and DIEL_NO_PASS=1 skips it.
func TestInstallPass(t *testing.T) {
	for _, tool := range []string{"pass", "gpg"} {
		for _, d := range []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
			if _, err := os.Stat(filepath.Join(d, tool)); err == nil {
				t.Skipf("%s is installed system-wide in %s", tool, d)
			}
		}
	}
	rel := fakeRelease(t)
	for _, tc := range []struct {
		name     string
		brew     bool
		env      []string
		wantBrew bool
		wantOut  string
	}{
		{"homebrew, not asked", true, nil, false, "install it later with: brew install pass gnupg"},
		{"homebrew, opted in", true, []string{"DIEL_WITH_PASS=1"}, true, "installing pass and gnupg"},
		{"no homebrew", false, nil, false, "install it with your package manager"},
		{"skipped", true, []string{"DIEL_NO_PASS=1", "DIEL_WITH_PASS=1"}, false, ""},
		{"0 is off", true, []string{"DIEL_WITH_PASS=0"}, false, "install it later with: brew install pass gnupg"},
		{"NO_PASS=false is off", true, []string{"DIEL_NO_PASS=false", "DIEL_WITH_PASS=1"}, true, "installing pass and gnupg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "brew-calls")
			if tc.brew {
				if err := os.WriteFile(filepath.Join(dir, "brew"), []byte("#!/bin/sh\necho \"$*\" >> "+log+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			r := runInstallWith(t, rel, opts{arg: tag, shell: "/bin/zsh", pathDir: dir, env: append([]string{"DIEL_NO_OMP=1"}, tc.env...)})
			if r.err != nil {
				t.Fatalf("install failed: %v\n%s", r.err, r.out)
			}
			calls, _ := os.ReadFile(log)
			if got := strings.Contains(string(calls), "install pass gnupg"); got != tc.wantBrew {
				t.Errorf("brew install pass called = %v, want %v (calls %q)", got, tc.wantBrew, calls)
			}
			if !strings.Contains(r.out, tc.wantOut) {
				t.Errorf("output does not say %q:\n%s", tc.wantOut, r.out)
			}
		})
	}
}

// Windows does not build, so the installer must not send Windows users to
// `go build` (UX-10): it says to use WSL.
func TestInstallRefusesWindows(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "uname"), []byte("#!/bin/sh\n[ \"$1\" = -s ] && echo MINGW64_NT-10.0 || echo x86_64\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := runInstallWith(t, fakeRelease(t), opts{arg: tag, shell: "/bin/zsh", pathDir: dir})
	if r.err == nil || !strings.Contains(r.out, "Windows is not supported") || !strings.Contains(r.out, "WSL") || strings.Contains(r.out, "go build") {
		t.Fatalf("err %v\n%s", r.err, r.out)
	}
}
