package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestAeonSaysItIsDiel(t *testing.T) {
	var out bytes.Buffer
	if code := run(&out); code == 0 {
		t.Fatal("exit 0")
	}
	if got := out.String(); !strings.Contains(got, "Aeon Next is now Diel") || !strings.Contains(got, "diel update migrate") {
		t.Fatalf("message %q", got)
	}
}
