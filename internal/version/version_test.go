package version

import "testing"

func TestShortMarksSourceBuilds(t *testing.T) {
	if got := short(true, "a1b2c3d"); got != Semver+"-dev+a1b2c3d" {
		t.Fatalf("source build: %q", got)
	}
	if got := short(true, "dev"); got != Semver+"-dev" {
		t.Fatalf("unstamped source build: %q", got)
	}
	if got := short(false, "a1b2c3d"); got != Semver+" (a1b2c3d)" {
		t.Fatalf("release build: %q", got)
	}
}

func TestDev(t *testing.T) {
	kind, tagged := Kind, Tagged
	t.Cleanup(func() { Kind, Tagged = kind, tagged })
	for _, c := range []struct {
		kind, tagged string
		want         bool
	}{{"", "", true}, {"release", "", false}, {"", "true", false}} {
		Kind, Tagged = c.kind, c.tagged
		if Dev() != c.want {
			t.Fatalf("Kind=%q Tagged=%q: Dev()=%v", c.kind, c.tagged, Dev())
		}
	}
}
