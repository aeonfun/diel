package statesync

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// mergeCase runs MergeJSON and decodes the result for comparison.
func mergeCase(t *testing.T, base, up, local string) any {
	t.Helper()
	var b []byte
	if base != "" {
		b = []byte(base)
	}
	out, err := MergeJSON(b, []byte(up), []byte(local))
	if err != nil {
		t.Fatalf("MergeJSON: %v", err)
	}
	var v any
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatalf("merged output is not JSON: %v\n%s", err, out)
	}
	return v
}

func decode(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// A findings ledger both sides appended to keeps every record once, matched
// on id, and a record both sides edited merges field by field.
func TestMergeJSONArraysKeyedByID(t *testing.T) {
	base := `[{"id":"a","status":"open"}]`
	up := `[{"id":"a","status":"fixed"},{"id":"b","status":"open"}]`
	local := `[{"id":"a","status":"open","note":"seen"},{"id":"c","status":"open"}]`
	got := mergeCase(t, base, up, local)
	want := decode(t, `[{"id":"a","status":"fixed","note":"seen"},{"id":"b","status":"open"},{"id":"c","status":"open"}]`)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// Records without an id match on repo; an element one side dropped and the
// other left alone stays dropped.
func TestMergeJSONArraysKeyedByRepoHonourRemoval(t *testing.T) {
	base := `{"seen":[{"repo":"x/one","at":"1"},{"repo":"x/two","at":"1"}]}`
	up := `{"seen":[{"repo":"x/two","at":"1"},{"repo":"x/three","at":"2"}]}`
	local := `{"seen":[{"repo":"x/one","at":"1"},{"repo":"x/two","at":"1"},{"repo":"x/four","at":"3"}]}`
	got := mergeCase(t, base, up, local)
	want := decode(t, `{"seen":[{"repo":"x/two","at":"1"},{"repo":"x/three","at":"2"},{"repo":"x/four","at":"3"}]}`)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// Plain string arrays union by value; nested objects merge key by key, keeping
// upstream's key order then local's new keys.
func TestMergeJSONNestedObjectsAndStrings(t *testing.T) {
	base := `{"a":{"x":1},"tags":["p"]}`
	up := `{"a":{"x":1,"y":2},"tags":["p","q"],"u":true}`
	local := `{"a":{"x":1,"z":3},"tags":["p","r"],"l":"v"}`
	out, err := MergeJSON([]byte(base), []byte(up), []byte(local))
	if err != nil {
		t.Fatal(err)
	}
	var got any
	_ = json.Unmarshal(out, &got)
	want := decode(t, `{"a":{"x":1,"y":2,"z":3},"tags":["p","q","r"],"u":true,"l":"v"}`)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if s := string(out); strings.Index(s, `"u"`) > strings.Index(s, `"l"`) {
		t.Fatalf("key order not upstream first:\n%s", s)
	}
}

// Where both sides changed the same scalar, upstream wins; where only local
// changed it, local's value is kept.
func TestMergeJSONScalarClash(t *testing.T) {
	got := mergeCase(t, `{"n":1,"m":1}`, `{"n":2,"m":1}`, `{"n":3,"m":5}`)
	want := decode(t, `{"n":2,"m":5}`)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// No base (both sides created the file): a clash still goes to upstream.
	got = mergeCase(t, "", `{"n":2}`, `{"n":3,"k":1}`)
	if want := decode(t, `{"n":2,"k":1}`); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestMergeJSONRejectsNonJSON(t *testing.T) {
	if _, err := MergeJSON(nil, []byte(`{"a":1}`), []byte("<<<<<<< ours")); err == nil {
		t.Fatal("want an error for a side that is not JSON")
	}
}
