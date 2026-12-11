package omp

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// TestWorkflowsInstallThePinnedOMP keeps every CI workflow that downloads omp,
// including the scaffolded instance template, on PinnedVersion and its linux-x64
// checksum. The template once cached under a v18.1.21 key while installing
// v18.1.22, so a warm cache from the old pin would fail the checksum on every
// run. The cache key must name the same version and sum as the install step.
func TestWorkflowsInstallThePinnedOMP(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("..", "..", ".github", "workflows", "*.yml"))
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, filepath.Join("..", "scaffold", "templates", "workflows-diel.yml"))

	sum := pinnedSums["linux-x64"]
	version := regexp.MustCompile(`OMP_VERSION:\s*(\S+)`)
	sha := regexp.MustCompile(`OMP_SHA256:\s*(\S+)`)
	cacheKey := regexp.MustCompile(`key:\s*omp-\$\{\{\s*runner\.os\s*\}\}-(v[0-9.]+)-([0-9a-f]+)`)

	checked := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		body := string(raw)
		for _, m := range version.FindAllStringSubmatch(body, -1) {
			checked++
			if m[1] != PinnedVersion {
				t.Errorf("%s: OMP_VERSION %s, want %s", f, m[1], PinnedVersion)
			}
		}
		for _, m := range sha.FindAllStringSubmatch(body, -1) {
			if m[1] != sum {
				t.Errorf("%s: OMP_SHA256 %s, want %s", f, m[1], sum)
			}
		}
		for _, m := range cacheKey.FindAllStringSubmatch(body, -1) {
			if m[1] != PinnedVersion || m[2] != sum {
				t.Errorf("%s: omp cache key %s-%s, want %s-%s", f, m[1], m[2], PinnedVersion, sum)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no workflow installs omp; the pattern or paths are stale")
	}
}
