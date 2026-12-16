package pack

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// h1-scope-check ships a python CSV parser (a model with cut/awk splits quoted
// commas and embedded newlines wrong). Its tests live under testdata so an
// install never copies them, and run here with the Go suite.
func TestH1ScopeCheckParserHelper(t *testing.T) {
	t.Parallel()
	py, err := exec.LookPath("python3")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("python3 not on PATH; CI must run the h1-scope-check helper tests")
		}
		t.Skip("python3 not on PATH")
	}
	cmd := exec.Command(py, "-B", "-m", "unittest", "discover", "-s", filepath.Join("testdata", "h1-scope-check"), "-p", "test_*.py")
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("h1-scope-check python tests failed: %v\n%s", err, out)
	}
}
