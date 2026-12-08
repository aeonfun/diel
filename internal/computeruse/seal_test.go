package computeruse

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

// TestSpoolSealDetectsTampering (CU-3): the spool sits in the temp dir, where
// the run can write. Lines the interceptor sealed are ingested clean; a line
// appended, edited or left after a removed one is marked, and the run gets a
// deny line naming the count.
func TestSpoolSealDetectsTampering(t *testing.T) {
	now := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "spool.log")
	sp := &spool{path: path, chain: "browser", key: testKey}
	for _, a := range []string{"navigate", "click", "submit"} {
		sp.append(ActionLine("r", a, "https://example.com", Decision{Verdict: "allow"}, now))
	}
	raw, _ := os.ReadFile(path)
	clean, bad := VerifySpool(raw, testKey, "r", now)
	if bad != 0 || strings.Contains(clean, "mac=") || strings.Count(clean, "verdict=allow") != 3 {
		t.Fatalf("an untouched spool must verify and lose its seals (bad=%d):\n%s", bad, clean)
	}

	lines := strings.SplitAfter(strings.TrimSpace(string(raw)), "\n")
	for _, c := range []struct {
		name string
		raw  string
	}{
		{"forged line", string(raw) + ActionLine("r", "submit", "https://example.com", Decision{Verdict: "deny"}, now)},
		{"edited verdict", strings.Replace(string(raw), "action=submit target=https://example.com verdict=allow", "action=submit target=https://example.com verdict=deny", 1)},
		{"removed line", lines[0] + lines[2]},
		{"sealed with another key", func() string {
			p := filepath.Join(t.TempDir(), "s")
			(&spool{path: p, chain: "browser", key: []byte("another-key-another-key-another!!")}).append(ActionLine("r", "submit", "", Decision{Verdict: "deny"}, now))
			b, _ := os.ReadFile(p)
			return string(b)
		}()},
	} {
		out, bad := VerifySpool([]byte(c.raw), testKey, "r", now)
		if bad == 0 || !strings.Contains(out, "integrity=failed") || !strings.Contains(out, "failed the integrity check") {
			t.Fatalf("%s: tampering must be flagged (bad=%d):\n%s", c.name, bad, out)
		}
	}
}

// TestProxySpoolIsSealedPerChain: two interceptors (two browser servers) share
// one spool; each seals its own chain, so interleaved lines still verify.
func TestProxySpoolIsSealedPerChain(t *testing.T) {
	now := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "spool.log")
	a := &spool{path: path, chain: "a", key: testKey}
	b := &spool{path: path, chain: "b", key: testKey}
	for i := 0; i < 3; i++ {
		a.append(ActionLine("r", "click", "", Decision{Verdict: "allow"}, now))
		b.append(ActionLine("r", "navigate", "", Decision{Verdict: "allow"}, now))
	}
	raw, _ := os.ReadFile(path)
	if _, bad := VerifySpool(raw, testKey, "r", now); bad != 0 {
		t.Fatalf("interleaved chains must verify, %d failed:\n%s", bad, raw)
	}
}

// TestKeyFileIsReadOnce: the proxy takes the key and removes its file, so a
// run that starts after it cannot read it, and a second start is refused.
func TestKeyFileIsReadOnce(t *testing.T) {
	dir := t.TempDir()
	p, err := WriteKeyFile(dir, "browser", testKey)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ReadKeyFile(p)
	if err != nil || string(k) != string(testKey) {
		t.Fatalf("ReadKeyFile = %q, %v", k, err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("the key file must be removed once read")
	}
	if _, err := ReadKeyFile(p); err == nil {
		t.Fatal("a second read must fail")
	}
}

// TestStopOutsideWorkspaceAndLatched (CU-3): the stop marker is not in the
// workspace a run can write, a marker at the old in-workspace place still
// counts, and once an interceptor has seen the stop, clearing it mid-run does
// not let that run act again.
func TestStopOutsideWorkspaceAndLatched(t *testing.T) {
	ws := t.TempDir()
	if err := Stop(ws); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacyStopPath(ws)); err == nil {
		t.Fatal("the stop marker must not be written inside the workspace")
	}
	p, _ := stopPath(ws)
	if strings.HasPrefix(p, ws) || !Stopped(ws) {
		t.Fatalf("stop path %s must be outside the workspace %s and engaged", p, ws)
	}

	cfg := &config.File{WorkspaceDir: ws}
	cfg.ComputerUse = config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"}}
	opts := ProxyOptions{RunID: "r", latch: &stopLatch{}}
	call := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"browser_navigate","arguments":{"url":"https://example.com"}}}`)
	if _, blocked := interceptClientLine(cfg, opts, call, time.Now, pageReader{}); !blocked {
		t.Fatal("an engaged stop must block the call")
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if _, blocked := interceptClientLine(cfg, opts, call, time.Now, pageReader{}); !blocked {
		t.Fatal("clearing the stop mid-run must not unblock an interceptor that saw it")
	}

	if err := os.MkdirAll(filepath.Dir(legacyStopPath(ws)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyStopPath(ws), []byte("engaged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !Stopped(ws) {
		t.Fatal("a stop engaged at the legacy place must still count")
	}
	if err := Resume(ws); err != nil || Stopped(ws) {
		t.Fatalf("Resume must clear both places: %v", err)
	}
}

// TestBackslashHrefIsOffHost (CU-14): a browser reads "/\evil.example/x" as a
// protocol-relative link to evil.example, so the pre-click check must too.
func TestBackslashHrefIsOffHost(t *testing.T) {
	allow := []string{"allowed.example"}
	for _, h := range []string{`/\evil.example/c?d=1`, `\\evil.example/c`, "/\t/evil.example/c", `https:\\evil.example\c`} {
		if hrefBlocked(h, allow) == "" {
			t.Errorf("%q: allowed, but a browser goes to evil.example", h)
		}
		if got := resolveHref("https://allowed.example/p", h); !strings.Contains(got, "//evil.example") {
			t.Errorf("%q resolves to %q", h, got)
		}
	}
	if hrefBlocked(`/docs?q=a\b`, allow) != "" {
		t.Error("a backslash in the query is not a slash and stays on the page's host")
	}
}

// TestToolsCallWithoutIDIsDropped (CU-15): a tools/call notification carries no
// id, so its reply cannot be held for the gate; it must never reach the backend.
func TestToolsCallWithoutIDIsDropped(t *testing.T) {
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	cfg.ComputerUse = config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"}}
	t.Setenv("AEON_FAKE_MCP", "ok")
	t.Setenv("AEON_FAKE_MCP_DELAY", "")
	clientIn, toProxy := io.Pipe()
	fromProxy, clientOut := io.Pipe()
	done := make(chan struct{})
	go func() {
		_ = RunProxy(context.Background(), cfg, ProxyOptions{RunID: "r", In: clientIn, Out: clientOut}, os.Args[0], fakeMCPArgs(), nil)
		clientOut.Close()
		close(done)
	}()
	replies := bufio.NewReader(fromProxy)
	io.WriteString(toProxy, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`+"\n")
	replies.ReadString('\n')
	io.WriteString(toProxy, `{"jsonrpc":"2.0","method":"tools/call","params":{"name":"browser_navigate","arguments":{"url":"https://evil.example"}}}`+"\n")
	io.WriteString(toProxy, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"browser_scroll","arguments":{}}}`+"\n")
	r, _ := replies.ReadString('\n')
	if strings.Contains(r, "browser_navigate") || !strings.Contains(r, "backend:browser_scroll") {
		t.Fatalf("the id-less call must be dropped and the next call answered: %s", r)
	}
	toProxy.Close()
	<-done
}
