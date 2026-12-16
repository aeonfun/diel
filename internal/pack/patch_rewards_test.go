package pack

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// patch-rewards keeps every date and count the Patch Rewards rules turn on
// (one month merged, 12 months old, 3 a month, the multiplier deadline) in a
// Python helper, so a model never does that arithmetic. Its tests live under
// testdata so an install never copies them, and run here with the Go suite.
func TestPatchRewardsHelper(t *testing.T) {
	t.Parallel()
	py, err := exec.LookPath("python3")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("python3 not on PATH; CI must run the patch-rewards helper tests")
		}
		t.Skip("python3 not on PATH")
	}
	cmd := exec.Command(py, "-B", "-m", "unittest", "discover", "-s", filepath.Join("testdata", "patch-rewards"), "-p", "test_*.py")
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("patch-rewards python tests failed: %v\n%s", err, out)
	}
}

// The skill stages drafts only: the operator opens every PR and posts every
// claim. A write capability or outbound secret here would let a run contact a
// project or Google on its own.
func TestPatchRewardsStaysReadOnly(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("..", "..", "examples", "security", "skills", "patch-rewards")
	raw, err := os.ReadFile(filepath.Join(dir, "skill.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"repository_write", "sends_notifications", "computer_use", "GH_GLOBAL"} {
		if strings.Contains(string(raw), banned) {
			t.Errorf("patch-rewards must stay draft-only, found %s in skill.toml", banned)
		}
	}
	err = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name := d.Name(); strings.HasPrefix(name, "test_") || name == "__pycache__" {
			t.Errorf("skill dir ships a test or bytecode file into instances: %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
