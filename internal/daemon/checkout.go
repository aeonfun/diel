package daemon

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/aeonfun/aeon-next/internal/gitsafe"
)

func CheckoutDir(workspace string) string {
	return filepath.Join(workspace, ".aeon", "checkout")
}

// PrepareCheckout clones origin into .aeon/checkout so the LaunchAgent
// does not run inside the operator's dirty working tree. No origin means
// the workspace itself is the checkout.
func PrepareCheckout(workspace string) (string, error) {
	origin := originURL(workspace)
	if origin == "" {
		return workspace, nil
	}
	dst := CheckoutDir(workspace)
	if checkoutReady(dst) {
		copyGitIdentity(workspace, dst)
		return dst, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	cmd := exec.Command("git", gitsafe.With("clone", "--", origin, dst)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("daemon checkout: %s", msg)
	}
	if !checkoutReady(dst) {
		return "", fmt.Errorf("daemon checkout: clone of %s left no checked-out tree (missing HEAD commit or aeon.toml) at %s", origin, dst)
	}
	copyGitIdentity(workspace, dst)
	return dst, nil
}

// checkoutReady reports whether dst is a usable instance checkout: it has a
// checked-out commit (rev-parse HEAD, as gitpub.HeadSHA uses) and the
// aeon.toml workspace marker that config.Find keys on. A bare or empty remote
// clones exit-0 leaving only .git, which would otherwise let config.Find walk
// up to the operator's parent workspace and break isolation.
func checkoutReady(dst string) bool {
	if !gitOK(dst, "rev-parse", "HEAD") {
		return false
	}
	_, err := os.Stat(filepath.Join(dst, "aeon.toml"))
	return err == nil
}

func originURL(workspace string) string {
	return gitOut(workspace, "remote", "get-url", "origin")
}

func copyGitIdentity(src, dst string) {
	if src == dst {
		return
	}
	if name := gitOut(src, "config", "user.name"); name != "" {
		_ = gitOK(dst, "config", "user.name", name)
	}
	if email := gitOut(src, "config", "user.email"); email != "" {
		_ = gitOK(dst, "config", "user.email", email)
	}
}

func gitOut(dir string, args ...string) string {
	cmd := exec.Command("git", gitsafe.With(args...)...)
	cmd.Dir = dir
	b, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func gitOK(dir string, args ...string) bool {
	cmd := exec.Command("git", gitsafe.With(args...)...)
	cmd.Dir = dir
	return cmd.Run() == nil
}
