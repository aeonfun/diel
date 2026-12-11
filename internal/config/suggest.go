package config

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// Suggest returns the option closest to got when it is near enough to be a
// likely typo (a small edit distance, or one contains the other), else "".
func Suggest(got string, options []string) string {
	g := strings.ToLower(strings.TrimSpace(got))
	if g == "" {
		return ""
	}
	best, bestD := "", -1
	for _, o := range options {
		if o == "" {
			continue
		}
		d := editDistance(g, strings.ToLower(o))
		if bestD < 0 || d < bestD {
			best, bestD = o, d
		}
	}
	if best != "" && bestD <= max(1, len(g)/3) {
		return best
	}
	for _, o := range options {
		if o != "" && len(g) >= 3 && (strings.Contains(o, g) || strings.Contains(g, o)) {
			return o
		}
	}
	return ""
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// enumError is the error for key set to a value outside allowed: the bad value,
// every value it accepts and, for a likely typo, the one that was meant.
func enumError(key, got string, allowed map[string]bool) error {
	opts := make([]string, 0, len(allowed))
	for k := range allowed {
		if k != "" {
			opts = append(opts, k)
		}
	}
	sort.Strings(opts)
	msg := fmt.Sprintf("%s %q is not valid; use one of: %s", key, got, strings.Join(opts, ", "))
	if s := Suggest(got, opts); s != "" {
		msg += fmt.Sprintf(" (did you mean %q?)", s)
	}
	return fmt.Errorf("%s", msg)
}

var typeNames = map[string]string{
	"int": "a number", "int64": "a number", "int32": "a number", "float64": "a number", "uint": "a number",
	"bool": "true or false", "string": "a quoted string",
}

// decodeError makes a TOML decode error readable: the file and line, the
// diel.toml key (not the Go field), what the key wants and the line itself.
func decodeError(path string, err error) error {
	var de *toml.DecodeError
	if !errors.As(err, &de) {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	row, col := de.Position()
	orig := strings.TrimPrefix(de.Error(), "toml: ")
	msg := orig
	if m := typeMismatch.FindStringSubmatch(msg); m != nil {
		want := typeNames[m[2]]
		switch {
		case want != "":
		case strings.HasPrefix(m[2], "[]"):
			want = "a list, e.g. [\"a\", \"b\"]"
		default:
			want = "a " + m[2]
		}
		msg = fmt.Sprintf("must be %s, not a TOML %s", want, m[1])
	} else if strings.Contains(msg, "basic strings cannot have new lines") {
		msg += " (is a closing quote missing?)"
	}
	where := fmt.Sprintf("line %d", row)
	if k := de.Key(); len(k) > 0 {
		where += ", " + strings.Join(k, ".")
	} else {
		where += fmt.Sprintf(" col %d", col)
	}
	return &readableDecodeError{msg: fmt.Sprintf("%s %s: %s\n%s", path, where, msg, strings.TrimRight(strings.Replace(de.String(), orig, msg, 1), "\n")), err: err}
}

var typeMismatch = regexp.MustCompile(`cannot decode TOML (\w+) into struct field \S+ of type (\S+)`)

type readableDecodeError struct {
	msg string
	err error
}

func (e *readableDecodeError) Error() string { return e.msg }
func (e *readableDecodeError) Unwrap() error { return e.err }
