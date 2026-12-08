package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestToolDispatch(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := runTool(nil, &out, &errOut); code != 0 {
		t.Fatalf("bare `aeon tool` lists the helpers: exit %d, want 0", code)
	}
	for name := range toolCmds {
		if !strings.Contains(out.String(), "aeon tool "+name+" ") {
			t.Errorf("tool usage does not list %s: %q", name, out.String())
		}
		var help bytes.Buffer
		if code := runTool([]string{name, "--help"}, &help, &errOut); code != 0 || !strings.Contains(help.String(), "usage: aeon tool "+name+" ") {
			t.Errorf("tool %s --help: exit %d, %q", name, code, help.String())
		}
	}
	out.Reset()
	errOut.Reset()
	if code := runTool([]string{"no-such-tool"}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "unknown tool no-such-tool") {
		t.Fatalf("unknown tool: exit %d stderr %q", code, errOut.String())
	}
	if out.Len() != 0 {
		t.Fatalf("usage errors wrote to stdout: %q", out.String())
	}
}
