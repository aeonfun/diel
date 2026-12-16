package deepsecbound

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// pyJSON renders the summary exactly as the Python helper this replaces did
// with json.dumps(obj, sort_keys=True): sorted keys, ", " and ": " separators,
// ASCII-only output with \uXXXX escapes, and floats that always carry a
// fraction (3.0, not 3). Skills and logs already parse that shape; keeping it
// byte-for-byte means the contract did not move with the port. It handles only
// the value types the summary holds.
func pyJSON(obj map[string]any) string {
	var b strings.Builder
	pyObject(&b, obj)
	return b.String()
}

func pyObject(b *strings.Builder, obj map[string]any) {
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteString(", ")
		}
		pyString(b, k)
		b.WriteString(": ")
		pyValue(b, obj[k])
	}
	b.WriteByte('}')
}

func pyValue(b *strings.Builder, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case int:
		b.WriteString(strconv.Itoa(x))
	case float64:
		b.WriteString(pyFloat(x))
	case string:
		pyString(b, x)
	case map[string]any:
		pyObject(b, x)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			pyValue(b, e)
		}
		b.WriteByte(']')
	default:
		pyString(b, fmt.Sprint(x))
	}
}

// pyFloat matches Python's float repr for the finite values a summary holds.
func pyFloat(f float64) string {
	if math.IsNaN(f) {
		return "NaN"
	}
	if math.IsInf(f, 0) {
		if f > 0 {
			return "Infinity"
		}
		return "-Infinity"
	}
	if a := math.Abs(f); a != 0 && (a < 1e-4 || a >= 1e16) {
		// Python switches to an exponent outside [1e-4, 1e16) and writes at
		// least two exponent digits (1e-05, 1e+16), as Go does.
		return strconv.FormatFloat(f, 'e', -1, 64)
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// pyString is json.dumps' ensure_ascii string encoding. Invalid UTF-8 shows up
// as U+FFFD, as it did after Python's decode("utf-8", "replace").
func pyString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r >= 0x20 && r <= 0x7e:
				b.WriteRune(r)
			case r > 0xffff:
				r -= 0x10000
				fmt.Fprintf(b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
			default:
				fmt.Fprintf(b, `\u%04x`, r)
			}
		}
	}
	b.WriteByte('"')
}
