package auth

import (
	"bytes"
	"testing"
)

// An interactive omp that crashes prints its bundled source, a caret and an
// "at ..." stack; the filter drops all of it, keeps the error line as the
// message, and passes every other line (and an unfinished prompt) through.
func TestCrashFilter(t *testing.T) {
	var out bytes.Buffer
	f := &crashFilter{w: &out}
	_, _ = f.Write([]byte("Pick a provider: "))
	if out.String() != "Pick a provider: " {
		t.Fatalf("prompt held back: %q", out.String())
	}
	dump := "\n\x1b[1m643535 |\x1b[0m   o = e.provider;\n                     ^\n\x1b[31merror\x1b[0m: Login cancelled: stdin closed\n      at VDu (/$bunfs/root/omp:1:2)\n      at async run (/$bunfs/root/omp:3:4)\n\nbye\n"
	for _, c := range []byte(dump) {
		_, _ = f.Write([]byte{c})
	}
	f.Flush()
	if got := out.String(); got != "Pick a provider: \n\nbye\n" {
		t.Fatalf("filtered output = %q", got)
	}
	if f.msg != "Login cancelled: stdin closed" {
		t.Fatalf("msg = %q", f.msg)
	}
}
