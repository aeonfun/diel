package update

import (
	"regexp"
	"strconv"
	"strings"
)

var shaRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// IsSHA reports whether ref is a full commit id.
func IsSHA(ref string) bool { return shaRe.MatchString(ref) }

// IsTag reports whether ref reads as a release tag (v1.2.3, v1.2.3-rc.1).
func IsTag(ref string) bool {
	_, ok := parseSemver(ref)
	return ok
}

// Display is a ref as the operator reads it: a tag as is, a commit short.
func Display(ref string) string {
	switch {
	case ref == "":
		return "unknown"
	case IsSHA(ref):
		return "commit " + ref[:7]
	}
	return ref
}

type semver struct {
	nums [3]int
	pre  []string
}

func parseSemver(s string) (semver, bool) {
	s, ok := strings.CutPrefix(s, "v")
	if !ok {
		return semver{}, false
	}
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	var v semver
	core, pre, hasPre := strings.Cut(s, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return semver{}, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return semver{}, false
		}
		v.nums[i] = n
	}
	if hasPre {
		if pre == "" {
			return semver{}, false
		}
		v.pre = strings.Split(pre, ".")
	}
	return v, true
}

// Prerelease reports whether a tag is a prerelease (v1.2.3-rc.1).
func Prerelease(tag string) bool {
	v, ok := parseSemver(tag)
	return ok && len(v.pre) > 0
}

// Compare orders two tags the semver way: -1, 0 or 1. Tags that do not parse
// sort below every tag that does.
func Compare(a, b string) int {
	va, oka := parseSemver(a)
	vb, okb := parseSemver(b)
	switch {
	case !oka && !okb:
		return strings.Compare(a, b)
	case !oka:
		return -1
	case !okb:
		return 1
	}
	for i := range 3 {
		if va.nums[i] != vb.nums[i] {
			return cmpInt(va.nums[i], vb.nums[i])
		}
	}
	switch {
	case len(va.pre) == 0 && len(vb.pre) == 0:
		return 0
	case len(va.pre) == 0:
		return 1
	case len(vb.pre) == 0:
		return -1
	}
	for i := 0; i < len(va.pre) && i < len(vb.pre); i++ {
		x, y := va.pre[i], vb.pre[i]
		nx, ex := strconv.Atoi(x)
		ny, ey := strconv.Atoi(y)
		switch {
		case ex == nil && ey == nil:
			if nx != ny {
				return cmpInt(nx, ny)
			}
		case ex == nil:
			return -1
		case ey == nil:
			return 1
		default:
			if c := strings.Compare(x, y); c != 0 {
				return c
			}
		}
	}
	return cmpInt(len(va.pre), len(vb.pre))
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
