// Package version reports the build's semantic version plus the VCS stamp Go
// embeds at build time (git revision + dirty flag + commit time). The TUI shows
// it in the header and `diel version` prints it, so an operator can tell at a
// glance whether they are running a fresh build or a stale binary.
package version

import "runtime/debug"

// Semver is the release number. A tagged release build sets it from the tag
// (-ldflags "-X github.com/aeonfun/diel/internal/version.Semver=..."); a
// source build keeps this default. The VCS stamp below is what distinguishes two
// builds of the same release.
var Semver = "1.0.0"

// Repo is the GitHub repo the engine is released from, the default engine
// source for updates and catalog packs.
const Repo = "aeonfun/diel"

// Kind is "release" for a binary goreleaser built from a tag (set by ldflags),
// and "" for a source build. Only a release binary replaces itself on
// `diel update`: a source build is rebuilt from source instead.
var Kind = ""

// Tagged is "true" for a source build of a release tag (`diel update`
// stamps it with Semver), so it reports the release rather than a dev build.
var Tagged = ""

// Dev reports whether this is an untagged source build, whose Semver is only
// the last release number it was branched from.
func Dev() bool { return Kind != "release" && Tagged != "true" }

// Tag is the release tag this build carries ("v1.0.0").
func Tag() string { return "v" + Semver }

// IsRelease reports whether this binary came from a tagged release build.
func IsRelease() bool { return Kind == "release" }

// Commit is the full git commit the build was made from, or "" when the build
// carries no VCS stamp or the tree had uncommitted changes (that build matches
// no commit anyone can fetch).
func Commit() string {
	rev, mod, _ := stamp()
	if mod {
		return ""
	}
	return rev
}

// stamp reads the vcs.* build settings Go records for a `go build` inside a git
// tree (buildvcs=auto). They are empty for `go run` of an out-of-tree copy or a
// build with -buildvcs=false, in which case callers fall back to "dev".
func stamp() (rev string, modified bool, when string) {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "", false, ""
	}
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			modified = s.Value == "true"
		case "vcs.time":
			when = s.Value
		}
	}
	return rev, modified, when
}

// Revision is the short git SHA (7 chars) with a "-dirty" suffix when the tree had
// uncommitted changes at build time, or "dev" when no VCS stamp is embedded.
func Revision() string {
	rev, mod, _ := stamp()
	if rev == "" {
		return "dev"
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if mod {
		return rev + "-dirty"
	}
	return rev
}

// Short is "1.0.0 (a1b2c3d)" for a release, the release plus the short revision,
// and "X.Y.Z-dev+a1b2c3d" for an untagged source build ("X.Y.Z-dev" with no VCS
// stamp), for the header and the
// version command.
func Short() string {
	return short(Dev(), Revision())
}

func short(dev bool, rev string) string {
	if dev && rev == "dev" {
		return Semver + "-dev"
	}
	if dev {
		return Semver + "-dev+" + rev
	}
	return Semver + " (" + rev + ")"
}

// BuildTime is the commit time embedded in the build, or "" when unstamped.
func BuildTime() string {
	_, _, when := stamp()
	return when
}
