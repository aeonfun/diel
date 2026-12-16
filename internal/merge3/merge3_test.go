package merge3

import (
	"context"
	"strings"
	"testing"
)

func TestDecide(t *testing.T) {
	base := []byte("a\nb\nc\nd\ne\n")
	h := Hash(base)
	cases := []struct {
		name         string
		ours, theirs []byte
		baseHash     string
		want         Action
	}{
		{"both absent", nil, nil, h, Same},
		{"new upstream file", nil, []byte("x"), "", Add},
		{"operator deleted, upstream unchanged", nil, base, h, Same},
		{"operator deleted, upstream changed", nil, []byte("x"), h, KeptDeleted},
		{"upstream dropped untouched file", base, nil, h, Remove},
		{"upstream dropped edited file", []byte("mine"), nil, h, KeptChanged},
		{"operator's own file", []byte("mine"), nil, "", Same},
		{"already current", []byte("x"), []byte("x"), h, Same},
		{"untouched, upstream changed", base, []byte("new"), h, Update},
		{"edited, upstream unchanged", []byte("mine"), base, h, Keep},
		{"both changed, apart", []byte("A\nb\nc\nd\ne\n"), []byte("a\nb\nc\nd\nE\n"), h, Merged},
		{"both changed, same line", []byte("A1\nb\nc\nd\ne\n"), []byte("A2\nb\nc\nd\ne\n"), h, Conflict},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := Decide(context.Background(), Input{
				Ours: c.ours, Theirs: c.theirs, BaseHash: c.baseHash,
				Base: func() ([]byte, bool) { return base, true },
			})
			if err != nil {
				t.Fatal(err)
			}
			if r.Action != c.want {
				t.Fatalf("action = %s, want %s", r.Action, c.want)
			}
			switch r.Action {
			case Merged:
				if string(r.Content) != "A\nb\nc\nd\nE\n" {
					t.Fatalf("merged = %q", r.Content)
				}
			case Conflict:
				if !HasMarkers(r.Content) || !strings.Contains(string(r.Content), "A1") || !strings.Contains(string(r.Content), "A2") {
					t.Fatalf("conflict content = %q", r.Content)
				}
			}
		})
	}
}

// With the base unavailable (or not what the lock recorded), both sides'
// changes are a conflict rather than a guess.
func TestDecideWithoutBaseConflicts(t *testing.T) {
	r, err := Decide(context.Background(), Input{
		Ours: []byte("a\nmine\n"), Theirs: []byte("a\ntheirs\n"), BaseHash: Hash([]byte("a\nb\n")),
		Base: func() ([]byte, bool) { return []byte("something else"), true },
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Action != Conflict {
		t.Fatalf("action = %s, want conflict", r.Action)
	}
}

func TestHasMarkers(t *testing.T) {
	if HasMarkers([]byte("x <<<<<<< y\n")) {
		t.Fatal("a marker mid-line is not a conflict")
	}
	if !HasMarkers([]byte("a\n<<<<<<< yours\nb\n=======\nc\n>>>>>>> new\n")) {
		t.Fatal("missed a conflict")
	}
	if !HasMarkers([]byte("<<<<<<< yours\r\nb\r\n||||||| base\r\nB\r\n=======\r\nc\r\n>>>>>>> new\r\n")) {
		t.Fatal("missed a diff3 conflict with CRLF lines")
	}
	for _, s := range []string{
		"Git marks a clash with a line like\n<<<<<<< HEAD\nand ends it later.\n",
		"<<<<<<< a\n>>>>>>> b\n",
		"<<<<<<< a\n========\n>>>>>>> b\n",
		"<<<<<<<< a\n=======\n>>>>>>> b\n",
		">>>>>>> b\n=======\n<<<<<<< a\n",
	} {
		if HasMarkers([]byte(s)) {
			t.Errorf("lookalike counted as a conflict: %q", s)
		}
	}
}
