package update

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/gitsafe"
	"github.com/aeonfun/aeon-next/internal/pack"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// A catalog pack not vendored in the workspace is fetched from the engine
// source, with the same token an engine update uses.
func init() { pack.FetchEngine = FetchSource }

// gitBase is where engine sources are fetched from (AEON_GIT_BASE, for
// tests and mirrors; default github.com).
func gitBase() string {
	if b := strings.TrimRight(strings.TrimSpace(os.Getenv("AEON_GIT_BASE")), "/"); b != "" {
		return b
	}
	return "https://github.com"
}

const fetchTimeout = 5 * time.Minute

// FetchSource checks out repo at ref (a tag, branch or commit; "" = the
// default branch) into a new temp dir, and returns it with the commit it
// holds. The caller removes the dir. The token rides in env-only git config,
// never the URL, so it is not written into the checkout's .git/config.
func FetchSource(ctx context.Context, repo, ref string) (dir, commit string, err error) {
	dir, err = os.MkdirTemp("", "aeon-src-")
	if err != nil {
		return "", "", err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
			dir = ""
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	remote := gitBase() + "/" + repo + ".git"
	if ref == "" {
		ref = "HEAD"
	}
	if _, err = gitIn(ctx, dir, false, "init", "-q"); err != nil {
		return
	}
	// "--" so a dash-leading ref from the lock or [actions] source_ref is a
	// refspec, not an option such as --upload-pack.
	if _, err = gitIn(ctx, dir, true, "fetch", "-q", "--depth", "1", "--", remote, ref); err != nil {
		return
	}
	if _, err = gitIn(ctx, dir, false, "checkout", "-q", "--detach", "FETCH_HEAD"); err != nil {
		return
	}
	commit, err = gitIn(ctx, dir, false, "rev-parse", "HEAD")
	return
}

// gitIn runs git in dir. auth adds the source token as an http header through
// env-only config, and every run is non-interactive.
func gitIn(ctx context.Context, dir string, auth bool, args ...string) (string, error) {
	cmd := gitsafe.Command(ctx, args...)
	cmd.Dir = dir
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")
	if tok := Token(); auth && tok != "" && strings.HasPrefix(gitBase(), "https://") {
		basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + tok))
		env = append(env,
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=http."+gitBase()+"/.extraheader",
			"GIT_CONFIG_VALUE_0=AUTHORIZATION: basic "+basic)
	}
	cmd.Env = gitsafe.Env(env)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

const buildTimeout = 10 * time.Minute

// Build compiles the engine in a source tree to out. A tag build is stamped
// with its version, so it reports the release it is.
func Build(ctx context.Context, src, ref, out string) error {
	if _, err := exec.LookPath("go"); err != nil {
		return fmt.Errorf("building the engine needs go (>=1.24) on PATH")
	}
	ctx, cancel := context.WithTimeout(ctx, buildTimeout)
	defer cancel()
	args := []string{"build", "-trimpath", "-o", out}
	if IsTag(ref) {
		args = append(args, "-ldflags", "-X github.com/aeonfun/aeon-next/internal/version.Semver="+strings.TrimPrefix(ref, "v")+" -X github.com/aeonfun/aeon-next/internal/version.Tagged=true")
	}
	args = append(args, "./cmd/aeon")
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = src
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go build: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// templatesIn is the template tree inside a fetched source checkout.
func templatesIn(src string) string {
	return filepath.Join(src, filepath.FromSlash(scaffold.TemplatesDir))
}
