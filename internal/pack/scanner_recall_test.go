package pack

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// scanner-recall picks its advisory with a shipped filter (sr.py) instead of
// a script the model rewrote every run, which crashed on normal API shapes in
// 2 of 4 runs (Langfuse review 2026-10-16, item 6). Its tests live under
// testdata so an install never copies them.
func TestScannerRecallHelper(t *testing.T) {
	t.Parallel()
	py, err := exec.LookPath("python3")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("python3 not on PATH; CI must run the scanner-recall helper tests")
		}
		t.Skip("python3 not on PATH")
	}
	cmd := exec.Command(py, "-B", "-m", "unittest", "discover", "-s", filepath.Join("testdata", "scanner-recall"), "-p", "test_*.py")
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("scanner-recall python tests failed: %v\n%s", err, out)
	}
	dir := filepath.Join("..", "..", "examples", "security", "skills", "scanner-recall")
	body, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil || !strings.Contains(string(body), "skills/scanner-recall/sr.py candidates") {
		t.Fatalf("scanner-recall/SKILL.md no longer calls sr.py candidates (%v)", err)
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

// scanner-recall blinds the nested scanner to the measured advisory so recall
// is not measured against its own answer key. The blind must travel in the
// nested run's config.md, like ref: a nested `diel run` builds its model env
// from an allowlist (omp.BuildEnv) and DIEL_* is reserved, so an env var set
// on the command line never reaches the scanner model, the manifest never
// records blind_to, and the mandatory gate voids every measurement.
func TestScannerRecallBlindTravelsInConfig(t *testing.T) {
	t.Parallel()
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "..", "examples", "security", "skills", name, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	sr := read("scanner-recall")
	if !strings.Contains(sr, `printf 'blind_ghsa = %s\n' "<GHSA-id>" >> "$SUBWS/memory/skills/$scanner/config.md"`) {
		t.Error("scanner-recall/SKILL.md no longer writes blind_ghsa into the nested scanner's config.md")
	}
	if strings.Contains(sr, "DIEL_SCAN_BLIND") {
		t.Error("scanner-recall/SKILL.md passes the blind as a DIEL_* env var, which never reaches the nested model")
	}
}
