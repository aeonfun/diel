package pack

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The radar's queue and collector are Python helpers that ship inside the skill.
// Their tests live under testdata so an install never copies them into an
// instance, and run here so CI exercises them with the Go suite.
func TestBountyRadarHelpers(t *testing.T) {
	t.Parallel()
	py, err := exec.LookPath("python3")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("python3 not on PATH; CI must run the bounty-radar helper tests")
		}
		t.Skip("python3 not on PATH")
	}
	// -B: importing the helpers must not leave __pycache__ in the shipped skill folder.
	cmd := exec.Command(py, "-B", "-m", "unittest", "discover", "-s", filepath.Join("testdata", "bounty-radar"), "-p", "test_*.py")
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bounty-radar python tests failed: %v\n%s", err, out)
	}
}

func TestBountyRadarShipsNoTestsAndNeedsNoBrowser(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("..", "..", "examples", "security", "skills", "bounty-radar")
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name := d.Name(); strings.HasSuffix(name, "_test.py") || strings.HasPrefix(name, "test_") || name == "__pycache__" {
			t.Errorf("skill dir ships a test or bytecode file into instances: %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "skill.toml"))
	if err != nil {
		t.Fatal(err)
	}
	manifest := string(raw)
	// The runner skips a computer_use skill outright unless computer use is fully
	// set up, so a browser here would stop every non-browser source with it.
	for _, banned := range []string{"computer_use", "browser-use", "approval"} {
		if strings.Contains(manifest, banned) {
			t.Errorf("bounty-radar must run on a plain instance, found %s", banned)
		}
	}
}
