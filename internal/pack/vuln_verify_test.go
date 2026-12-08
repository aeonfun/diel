package pack

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

// vuln-verify keeps the checks a model would otherwise do by eye (does the
// cited code exist, did the PoC leave the project's code untouched, does a
// confirmed verdict carry every proof) in a Python helper. Its tests live
// under testdata so an install never copies them.
func TestVulnVerifyHelper(t *testing.T) {
	t.Parallel()
	py, err := exec.LookPath("python3")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("python3 not on PATH; CI must run the vuln-verify helper tests")
		}
		t.Skip("python3 not on PATH")
	}
	cmd := exec.Command(py, "-B", "-m", "unittest", "discover", "-s", filepath.Join("testdata", "vuln-verify"), "-p", "test_*.py")
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("vuln-verify python tests failed: %v\n%s", err, out)
	}
}

// The skill stages a private draft at most. A write capability or outbound
// secret here would let a run contact a project on its own.
func TestVulnVerifyStaysReadOnly(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("..", "..", "examples", "security", "skills", "vuln-verify")
	raw, err := os.ReadFile(filepath.Join(dir, "skill.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"repository_write", "sends_notifications", "computer_use", "GH_GLOBAL"} {
		if strings.Contains(string(raw), banned) {
			t.Errorf("vuln-verify must stay draft-only, found %s in skill.toml", banned)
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

// vv.py's claim file must survive a refused run (refusal_keep) and its skip
// file a run that stopped on a parked lead (violation_keep): without the
// first a lead never parks, without the second that stop is a failure that
// pages instead of a skill skip.
func TestVulnVerifyKeepsClaimAndSkipState(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("..", "..", "examples", "security", "skills", "vuln-verify")
	raw, err := os.ReadFile(filepath.Join(dir, "skill.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		RefusalKeep   []string `toml:"refusal_keep"`
		ViolationKeep []string `toml:"violation_keep"`
	}
	if err := toml.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	helper, err := os.ReadFile(filepath.Join(dir, "vv.py"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		keep []string
		path string
	}{
		{m.RefusalKeep, "memory/skills/vuln-verify/attempts.json"},
		{m.ViolationKeep, "memory/skills/vuln-verify/skipped.json"},
	} {
		parts := strings.Split(c.path, "/")
		if !slices.Contains(c.keep, c.path) || !strings.Contains(string(helper), `os.path.join("`+strings.Join(parts, `", "`)+`")`) {
			t.Errorf("skill.toml keeps %q, vv.py must write %s", c.keep, c.path)
		}
	}
}
