package statesync

import (
	"reflect"
	"strings"
	"testing"
)

// A key field only identifies rows when no two rows of an array share it.
// Findings are keyed by repo in some files, and a repo can have several.
func TestMergeJSONKeepsRowsThatShareAKeyField(t *testing.T) {
	base := `[{"repo":"a/b","finding":"f1"},{"repo":"a/b","finding":"f2"}]`
	up := `[{"repo":"a/b","finding":"f1"},{"repo":"a/b","finding":"f2"},{"repo":"a/b","finding":"f3"}]`
	local := `[{"repo":"a/b","finding":"f1"},{"repo":"a/b","finding":"f2"},{"repo":"a/b","finding":"f4"}]`
	out, err := MergeJSON([]byte(base), []byte(up), []byte(local))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"f1", "f2", "f3", "f4"} {
		if n := strings.Count(string(out), `"`+f+`"`); n != 1 {
			t.Errorf("finding %s appears %d times, want once:\n%s", f, n, out)
		}
	}
}

// Rows whose key field is unique still merge by it: the same record edited on
// both sides is one record, not two.
func TestMergeJSONStillMatchesRowsByAUniqueKey(t *testing.T) {
	base := `[{"repo":"a/b","status":"open"},{"repo":"c/d","status":"open"}]`
	up := `[{"repo":"a/b","status":"closed"},{"repo":"c/d","status":"open"}]`
	local := `[{"repo":"a/b","status":"open","note":"mine"},{"repo":"c/d","status":"open"}]`
	out, err := MergeJSON([]byte(base), []byte(up), []byte(local))
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Count(s, `"a/b"`) != 1 || !strings.Contains(s, `"closed"`) || !strings.Contains(s, `"mine"`) {
		t.Fatalf("a row edited on both sides must merge into one:\n%s", s)
	}
}

// Each side adding one finding for the same repo leaves repo unique per side,
// but the two rows are different findings: both stay. Ledger rows match on
// their fingerprint; rows without one fall back to full equality.
func TestMergeJSONKeepsOneNewRowPerSideForTheSameRepo(t *testing.T) {
	cases := map[string][3]string{
		"fingerprint": {
			`[]`,
			`[{"repo":"a/b","fingerprint":"a/b|f1","finding":"f1"}]`,
			`[{"repo":"a/b","fingerprint":"a/b|f4","finding":"f4"}]`,
		},
		"repo only": {
			`[]`,
			`[{"repo":"a/b","finding":"f1"}]`,
			`[{"repo":"a/b","finding":"f4"}]`,
		},
		"no base": {
			"",
			`[{"repo":"a/b","finding":"f1"}]`,
			`[{"repo":"a/b","finding":"f4"}]`,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got := mergeCase(t, c[0], c[1], c[2])
			rows, _ := got.([]any)
			if len(rows) != 2 {
				t.Fatalf("want both findings as two rows, got %v", got)
			}
			for i, f := range []string{"f1", "f4"} {
				if r, _ := rows[i].(map[string]any); r["finding"] != f {
					t.Errorf("row %d = %v, want finding %s", i, rows[i], f)
				}
			}
		})
	}
}

// A row both sides added the same way is still one row.
func TestMergeJSONMatchesARowBothSidesAddedAlike(t *testing.T) {
	got := mergeCase(t, `[]`, `[{"repo":"a/b","at":"1"}]`, `[{"repo":"a/b","at":"1"},{"repo":"c/d","at":"2"}]`)
	want := decode(t, `[{"repo":"a/b","at":"1"},{"repo":"c/d","at":"2"}]`)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
