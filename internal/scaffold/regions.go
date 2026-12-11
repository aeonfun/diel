package scaffold

import (
	"bytes"
	"strings"
)

// Managed regions are the parts of a workflow between a "# diel:<name> begin"
// and a "# diel:<name> end" line: the engine pin, the outbound mode, the
// schedule and the skill-secrets block. Aeon writes them from diel.toml
// (`diel secrets workflow`, `diel source set`, an update), so they differ from
// the shipped template in every workspace and are not the operator's edits.

const (
	regionPrefix = "# diel:"
	regionBegin  = " begin"
	regionEnd    = " end"
)

// Regions returns the body lines of each managed region in raw, by name. ok
// is false when a marker is unpaired, nested or repeated: such a file is left
// to a plain merge.
func Regions(raw []byte) (map[string][]string, bool) {
	out := map[string][]string{}
	open := ""
	var body []string
	for _, l := range strings.Split(string(raw), "\n") {
		t := strings.TrimSpace(l)
		if !strings.HasPrefix(t, regionPrefix) {
			if open != "" {
				body = append(body, l)
			}
			continue
		}
		rest := strings.TrimPrefix(t, regionPrefix)
		switch {
		case strings.HasSuffix(rest, regionBegin):
			name := strings.TrimSuffix(rest, regionBegin)
			if open != "" {
				return nil, false
			}
			if _, dup := out[name]; dup {
				return nil, false
			}
			open, body = name, []string{}
		case strings.HasSuffix(rest, regionEnd):
			if open == "" || strings.TrimSuffix(rest, regionEnd) != open {
				return nil, false
			}
			out[open] = body
			open = ""
		default:
			if open != "" {
				body = append(body, l)
			}
		}
	}
	if open != "" {
		return nil, false
	}
	return out, true
}

// WithRegions returns raw with the body of each managed region that regions
// names replaced by that body. A region raw has and regions lacks keeps its
// body. raw comes back unchanged when its markers are not well formed.
func WithRegions(raw []byte, regions map[string][]string) []byte {
	if _, ok := Regions(raw); !ok || len(regions) == 0 {
		return raw
	}
	var out []string
	skip := false
	for _, l := range strings.Split(string(raw), "\n") {
		t := strings.TrimSpace(l)
		if skip {
			if strings.HasPrefix(t, regionPrefix) && strings.HasSuffix(t, regionEnd) {
				skip = false
				out = append(out, l)
			}
			continue
		}
		out = append(out, l)
		if strings.HasPrefix(t, regionPrefix) && strings.HasSuffix(t, regionBegin) {
			if body, ok := regions[strings.TrimSuffix(strings.TrimPrefix(t, regionPrefix), regionBegin)]; ok {
				out = append(out, body...)
				skip = true
			}
		}
	}
	return []byte(strings.Join(out, "\n"))
}

// HasRegions reports whether raw has at least one managed region marker.
func HasRegions(raw []byte) bool {
	return bytes.Contains(raw, []byte(regionPrefix))
}

// SameOutsideRegions reports whether a and b are the same file once the
// managed regions are set aside: a with b's region bodies equals b.
func SameOutsideRegions(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	rb, ok := Regions(b)
	if !ok || !HasRegions(a) {
		return false
	}
	return bytes.Equal(WithRegions(a, rb), b)
}
