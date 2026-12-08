package statesync

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
)

// MergeJSON merges the two sides of a conflicted JSON state file (a skill's
// seen list, a findings ledger) over their common base, which may be nil when
// both sides created the file. Objects merge key by key, recursively. Arrays
// are a union: elements match by a stable key field (id, run_id, key, slug,
// fingerprint, repo, url) when every element is an object carrying the same
// one and it is unique (no two rows of one side share it, and a value both
// sides added names the same row), else by full equality, and an element on
// both sides is merged like an object. A key
// or element one side removed and the other left as it was in the base stays
// removed. Where both sides changed the same scalar, upstream wins. Key order
// follows upstream, then the keys only local has. It fails when a side is not
// JSON, so the caller can fall back to keeping upstream whole.
func MergeJSON(base, upstream, local []byte) ([]byte, error) {
	u, err := decodeJSON(upstream)
	if err != nil {
		return nil, fmt.Errorf("upstream: %w", err)
	}
	l, err := decodeJSON(local)
	if err != nil {
		return nil, fmt.Errorf("local: %w", err)
	}
	var b any
	hasBase := false
	if base != nil {
		if b, err = decodeJSON(base); err == nil {
			hasBase = true
		}
	}
	m := merge3(b, u, l, hasBase)
	if canon(m) == canon(u) {
		// Upstream's bytes as they are, so a merge that changes nothing is no
		// diff (and a local commit it empties is dropped from the rebase).
		return upstream, nil
	}
	var out bytes.Buffer
	writeJSON(&out, m, "")
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// object is a JSON object that keeps its key order.
type object struct {
	keys []string
	vals map[string]any
}

func (o *object) set(k string, v any) {
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
}

func merge3(b, u, l any, hasBase bool) any {
	cu, cl := canon(u), canon(l)
	if cu == cl {
		return u
	}
	if hasBase {
		cb := canon(b)
		if cl == cb {
			return u
		}
		if cu == cb {
			return l
		}
	}
	switch uv := u.(type) {
	case *object:
		if lv, ok := l.(*object); ok {
			bv, _ := b.(*object)
			return mergeObjects(bv, uv, lv)
		}
	case []any:
		if lv, ok := l.([]any); ok {
			bv, _ := b.([]any)
			return mergeArrays(bv, uv, lv)
		}
	}
	return u
}

func mergeObjects(b, u, l *object) *object {
	out := &object{vals: map[string]any{}}
	baseVal := func(k string) (any, bool) {
		if b == nil {
			return nil, false
		}
		v, ok := b.vals[k]
		return v, ok
	}
	for _, k := range u.keys {
		uv := u.vals[k]
		bv, inBase := baseVal(k)
		if lv, ok := l.vals[k]; ok {
			out.set(k, merge3(bv, uv, lv, inBase))
			continue
		}
		if inBase && canon(bv) == canon(uv) {
			continue // local removed it and upstream left it alone
		}
		out.set(k, uv)
	}
	for _, k := range l.keys {
		if _, ok := u.vals[k]; ok {
			continue
		}
		lv := l.vals[k]
		if bv, inBase := baseVal(k); inBase && canon(bv) == canon(lv) {
			continue // upstream removed it and local left it alone
		}
		out.set(k, lv)
	}
	return out
}

// keyFields are the element fields an array of records is matched on, in order
// of preference. A findings ledger row carries a fingerprint per finding next
// to a repo several findings share, so fingerprint comes before repo.
var keyFields = []string{"id", "run_id", "key", "slug", "fingerprint", "repo", "url"}

// arrayKey is the first key field that identifies the rows of u and l, or ""
// when there is none: every row carries it, no two rows of one side share it,
// and a value both sides added since the base names the same row on both. A
// field some rows share does not identify them (several findings can have the
// same repo), and matching on it would keep one row of each group and drop
// the rest; so would matching two different rows each side added under one
// value.
func arrayKey(b, u, l []any) string {
	if len(u)+len(l) == 0 {
		return ""
	}
	for _, f := range keyFields {
		if keysRows(f, u) && keysRows(f, l) && addedAlike(f, b, u, l) {
			return f
		}
	}
	return ""
}

// keysRows reports whether every element of a is an object carrying f as a
// string or number, no two of them the same.
func keysRows(f string, a []any) bool {
	seen := map[string]bool{}
	for _, e := range a {
		o, isObj := e.(*object)
		if !isObj {
			return false
		}
		switch o.vals[f].(type) {
		case string, json.Number:
		default:
			return false
		}
		k := canon(o.vals[f])
		if seen[k] {
			return false
		}
		seen[k] = true
	}
	return true
}

// addedAlike reports whether every value of f that u and l both carry and b
// does not belongs to the same row on both sides.
func addedAlike(f string, b, u, l []any) bool {
	rows := func(a []any) map[string]string {
		m := map[string]string{}
		for _, e := range a {
			if o, isObj := e.(*object); isObj {
				m[canon(o.vals[f])] = canon(e)
			}
		}
		return m
	}
	bm, um := rows(b), rows(u)
	for k, lr := range rows(l) {
		_, inBase := bm[k]
		if ur, inUp := um[k]; inUp && !inBase && ur != lr {
			return false
		}
	}
	return true
}

func mergeArrays(b, u, l []any) []any {
	key := arrayKey(b, u, l)
	id := func(e any) string {
		if key != "" {
			return canon(e.(*object).vals[key])
		}
		return canon(e)
	}
	index := func(a []any) map[string]any {
		m := map[string]any{}
		for _, e := range a {
			if k := id(e); !has(m, k) {
				m[k] = e
			}
		}
		return m
	}
	// A base element without the key field cannot be matched; it only drops
	// out of the base index.
	var bm map[string]any
	if key == "" || keysRows(key, b) {
		bm = index(b)
	}
	um, lm := index(u), index(l)
	var out []any
	seen := map[string]bool{}
	for _, e := range u {
		k := id(e)
		if seen[k] {
			continue
		}
		seen[k] = true
		bv, inBase := bm[k]
		if lv, ok := lm[k]; ok {
			out = append(out, merge3(bv, e, lv, inBase))
			continue
		}
		if inBase && canon(bv) == canon(e) {
			continue // local removed it and upstream left it alone
		}
		out = append(out, e)
	}
	for _, e := range l {
		k := id(e)
		if seen[k] || has(um, k) {
			continue
		}
		seen[k] = true
		if bv, inBase := bm[k]; inBase && canon(bv) == canon(e) {
			continue // upstream removed it and local left it alone
		}
		out = append(out, e)
	}
	if out == nil {
		out = []any{}
	}
	return out
}

func has(m map[string]any, k string) bool {
	_, ok := m[k]
	return ok
}

// canon is a value's compact encoding, used to compare two values.
func canon(v any) string {
	var b bytes.Buffer
	writeCompact(&b, v)
	return b.String()
}

func decodeJSON(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing data after the JSON value")
	}
	return v, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			o := &object{vals: map[string]any{}}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, ok := kt.(string)
				if !ok {
					return nil, fmt.Errorf("object key %v is not a string", kt)
				}
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				o.set(k, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return o, nil
		case '[':
			a := []any{}
			for dec.More() {
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				a = append(a, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return a, nil
		}
		return nil, fmt.Errorf("unexpected %v", t)
	default:
		return tok, nil
	}
}

func writeScalar(w *bytes.Buffer, v any) {
	switch t := v.(type) {
	case nil:
		w.WriteString("null")
	case bool:
		if t {
			w.WriteString("true")
		} else {
			w.WriteString("false")
		}
	case json.Number:
		w.WriteString(t.String())
	case string:
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(t)
		w.Write(bytes.TrimRight(b.Bytes(), "\n"))
	}
}

func writeCompact(w *bytes.Buffer, v any) {
	switch t := v.(type) {
	case *object:
		// Sorted so two objects with the same members compare equal whatever
		// their key order.
		keys := append([]string(nil), t.keys...)
		sort.Strings(keys)
		w.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				w.WriteByte(',')
			}
			writeScalar(w, k)
			w.WriteByte(':')
			writeCompact(w, t.vals[k])
		}
		w.WriteByte('}')
	case []any:
		w.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				w.WriteByte(',')
			}
			writeCompact(w, e)
		}
		w.WriteByte(']')
	default:
		writeScalar(w, v)
	}
}

// writeJSON writes v indented by two spaces, the layout the engine's own
// MarshalIndent writes.
func writeJSON(w *bytes.Buffer, v any, indent string) {
	inner := indent + "  "
	switch t := v.(type) {
	case *object:
		if len(t.keys) == 0 {
			w.WriteString("{}")
			return
		}
		w.WriteString("{\n")
		for i, k := range t.keys {
			w.WriteString(inner)
			writeScalar(w, k)
			w.WriteString(": ")
			writeJSON(w, t.vals[k], inner)
			if i < len(t.keys)-1 {
				w.WriteByte(',')
			}
			w.WriteByte('\n')
		}
		w.WriteString(indent + "}")
	case []any:
		if len(t) == 0 {
			w.WriteString("[]")
			return
		}
		w.WriteString("[\n")
		for i, e := range t {
			w.WriteString(inner)
			writeJSON(w, e, inner)
			if i < len(t)-1 {
				w.WriteByte(',')
			}
			w.WriteByte('\n')
		}
		w.WriteString(indent + "]")
	default:
		writeScalar(w, v)
	}
}
