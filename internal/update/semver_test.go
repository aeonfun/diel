package update

import (
	"testing"

	"github.com/aeonfun/aeon-next/internal/version"
)

func TestCompare(t *testing.T) {
	ordered := []string{"v0.0.1", "v0.1.0-alpha", "v0.1.0-rc.1", "v0.1.0-rc.2", "v0.1.0-rc.10", "v0.1.0", "v0.1.1", "v0.2.0", "v1.0.0"}
	for i := range ordered {
		for j := range ordered {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := Compare(ordered[i], ordered[j]); got != want {
				t.Errorf("Compare(%s, %s) = %d, want %d", ordered[i], ordered[j], got, want)
			}
		}
	}
	if IsTag("main") || IsTag("v1.2") || !IsTag("v1.2.3") || !Prerelease("v1.2.3-rc.1") || Prerelease("v1.2.3") {
		t.Fatal("tag parsing")
	}
	if Display("0123456789abcdef0123456789abcdef01234567") != "commit 0123456" {
		t.Fatal("display of a commit")
	}
}

// TestSourceVersionIsAStableTag: a source build reports version.Tag(), which the
// update check compares against release tags, so it must parse as a stable one.
func TestSourceVersionIsAStableTag(t *testing.T) {
	if tag := version.Tag(); !IsTag(tag) || Prerelease(tag) || Compare(tag, "v0.7.1") <= 0 {
		t.Fatalf("version.Tag() = %q, want a stable tag newer than v0.7.1", tag)
	}
}
