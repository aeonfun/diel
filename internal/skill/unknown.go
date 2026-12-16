package skill

import (
	"bytes"
	"errors"
	"reflect"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// UnknownKey is a skill.toml key no Manifest field reads. Hint is the closest
// real key when the spelling is a near miss, else empty.
type UnknownKey struct {
	Key  string
	Hint string
}

// UnknownKeys lists the skill.toml keys the Manifest does not read. Load is
// lenient and drops them silently, so a typo (say, `tool` for `tools`) just
// loses the setting; doctor reports these so the author sees it without
// making every run fail.
func UnknownKeys(raw []byte) ([]UnknownKey, error) {
	var m Manifest
	dec := toml.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	err := dec.Decode(&m)
	if err == nil {
		return nil, nil
	}
	var sm *toml.StrictMissingError
	if !errors.As(err, &sm) {
		return nil, err
	}
	known := manifestKeys()
	var out []UnknownKey
	for _, de := range sm.Errors {
		key := strings.Join(de.Key(), ".")
		out = append(out, UnknownKey{Key: key, Hint: nearKey(de.Key()[0], known)})
	}
	return out, nil
}

func manifestKeys() []string {
	t := reflect.TypeOf(Manifest{})
	keys := make([]string, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		if tag, _, _ := strings.Cut(t.Field(i).Tag.Get("toml"), ","); tag != "" && tag != "-" {
			keys = append(keys, tag)
		}
	}
	sort.Strings(keys)
	return keys
}

// nearKey returns the known key within a small edit distance of key, which
// covers plural/singular slips (tool, secret) and dropped or swapped letters
// (capabilites). The bound scales with length so short keys such as `on` do
// not match everything.
func nearKey(key string, known []string) string {
	limit := max(1, len(key)/5)
	best, bestDist := "", limit+1
	for _, k := range known {
		if d := editDistance(strings.ToLower(key), k); d < bestDist {
			best, bestDist = k, d
		}
	}
	return best
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}
