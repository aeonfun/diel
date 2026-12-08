package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestPrepareCheckoutNoOriginUsesWorkspace(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	ws := t.TempDir()
	gitInit(t, ws)
	got, err := PrepareCheckout(ws)
	if err != nil {
		t.Fatal(err)
	}
	if got != ws {
		t.Fatalf("got %s want %s", got, ws)
	}
}

func TestPrepareCheckoutClonesOrigin(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	origin := t.TempDir()
	gitInit(t, origin)
	if err := os.WriteFile(filepath.Join(origin, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, origin, "add", ".")
	runGit(t, origin, "commit", "-m", "seed")

	ws := t.TempDir()
	gitInit(t, ws)
	runGit(t, ws, "config", "user.email", "op@users.noreply.github.com")
	runGit(t, ws, "config", "user.name", "operator")
	runGit(t, ws, "remote", "add", "origin", origin)

	got, err := PrepareCheckout(ws)
	if err != nil {
		t.Fatal(err)
	}
	want := CheckoutDir(ws)
	if got != want {
		t.Fatalf("got %s want %s", got, want)
	}
	if _, err := os.Stat(filepath.Join(got, "aeon.toml")); err != nil {
		t.Fatal(err)
	}
	if gitOut(got, "config", "user.email") != "op@users.noreply.github.com" {
		t.Fatalf("identity %s", gitOut(got, "config", "user.email"))
	}
	again, err := PrepareCheckout(ws)
	if err != nil || again != got {
		t.Fatalf("idempotent %s %v", again, err)
	}
}

func TestPrepareCheckoutRejectsEmptyCheckout(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	origin := t.TempDir()
	runGit(t, origin, "init", "--bare")

	ws := t.TempDir()
	gitInit(t, ws)
	runGit(t, ws, "remote", "add", "origin", origin)

	got, err := PrepareCheckout(ws)
	if err == nil {
		t.Fatalf("expected error for empty checkout, got %q", got)
	}
	if got != "" {
		t.Fatalf("want empty dir on error, got %q", got)
	}
	if got == ws {
		t.Fatalf("checkout must not fall through to parent workspace %s", ws)
	}
}

func gitInit(t *testing.T, dir string) {
	t.Helper()
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "config", "user.email", "aeon@users.noreply.github.com")
	runGit(t, dir, "config", "user.name", "aeon")
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s", args, out)
	}
}
