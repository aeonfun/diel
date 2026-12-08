package scaffold

import (
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

// The scaffolded cascade must not be narrower than the default Validate applies
// when the list is empty. A template that silently drops a reason disables that
// fallback for every instance created from it, and "auth" is the one that
// matters: a credential present on Actions and absent locally (or the reverse)
// is the normal case for an instance that runs in both, and without it a
// missing key is a hard run failure rather than a fallback to a provider that
// is configured and working.
func TestScaffoldCascadeMatchesValidateDefault(t *testing.T) {
	dir := t.TempDir()
	if err := Init(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	got := slices.Clone(cfg.Cascade.On)
	sort.Strings(got)

	want := []string{"auth", "quota_exceeded", "rate_limited", "timeout", "unavailable"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("scaffolded cascade.on = %v, want %v (it must not be narrower than the\nValidate default, or the template silently disables a fallback)", got, want)
	}
}
