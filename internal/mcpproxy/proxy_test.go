package mcpproxy

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/mcptest"
)

// proxyClient drives RunProxy the way omp does, over pipes, and times each reply.
type proxyClient struct {
	t     *testing.T
	in    *io.PipeWriter
	lines chan string
	errc  chan error
	start time.Time
}

func startProxy(t *testing.T, catalog *Catalog, mode, delay string) *proxyClient {
	t.Helper()
	return startProxyWith(t, Options{Catalog: catalog}, mode, delay)
}

func startProxyWith(t *testing.T, opts Options, mode, delay string) *proxyClient {
	t.Helper()
	// RunProxy spawns its backend with its own env; make that the fake backend.
	t.Setenv("AEON_FAKE_MCP", mode)
	t.Setenv("AEON_FAKE_MCP_DELAY", delay)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &proxyClient{t: t, in: inW, lines: make(chan string, 32), errc: make(chan error, 1), start: time.Now()}
	go func() {
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			c.lines <- sc.Text()
		}
		close(c.lines)
	}()
	go func() {
		opts.In, opts.Out = inR, outW
		err := RunProxy(context.Background(), opts, os.Args[0], fakeMCPArgs())
		_ = outW.Close()
		c.errc <- err
	}()
	return c
}

func (c *proxyClient) send(msg string) {
	c.t.Helper()
	if _, err := io.WriteString(c.in, msg+"\n"); err != nil {
		c.t.Fatalf("write to proxy: %v", err)
	}
}

// next returns the next message from the proxy and how long it took to arrive.
func (c *proxyClient) next(within time.Duration) (string, time.Duration) {
	c.t.Helper()
	select {
	case l, ok := <-c.lines:
		if !ok {
			c.t.Fatal("the proxy closed its output")
		}
		return l, time.Since(c.start)
	case <-time.After(within):
		c.t.Fatalf("no message from the proxy within %s", within)
	}
	return "", 0
}

func (c *proxyClient) close() {
	c.t.Helper()
	_ = c.in.Close()
	select {
	case err := <-c.errc:
		if err != nil {
			c.t.Fatalf("RunProxy: %v", err)
		}
	case <-time.After(20 * time.Second):
		c.t.Fatal("the proxy did not exit after its client closed")
	}
}

// replyTo reports whether line is the response to request id.
func replyTo(line string, id int) bool {
	var m struct{ ID json.RawMessage }
	return json.Unmarshal([]byte(line), &m) == nil && strings.TrimSpace(string(m.ID)) == strconv.Itoa(id)
}

const (
	initReq  = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`
	initNote = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
)

// TestRunProxyAnswersDiscoveryFromCatalog pins the whole point of the plain
// proxy: with a catalog, omp's initialize and tools/list are answered well
// inside its ~250ms window even though the backend takes 2s to start, and a call
// then reaches the real backend once it is up.
func TestRunProxyAnswersDiscoveryFromCatalog(t *testing.T) {
	catalog, err := Probe(context.Background(), "", os.Args[0], fakeMCPArgs(), fakeMCPEnv("ok", ""), 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := startProxy(t, catalog, "ok", "2s")

	c.send(initReq)
	line, at := c.next(5 * time.Second)
	if !replyTo(line, 1) || !strings.Contains(line, "serverInfo") {
		t.Fatalf("initialize not answered from the catalog: %s", line)
	}
	c.send(initNote)
	c.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	line, at = c.next(5 * time.Second)
	if !replyTo(line, 2) || !strings.Contains(line, "browser_navigate") {
		t.Fatalf("tools/list not answered from the catalog: %s", line)
	}
	if at > time.Second {
		t.Fatalf("discovery took %s; omp gives a headless run about 250ms", at)
	}

	c.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"browser_navigate","arguments":{}}}`)
	line, at = c.next(20 * time.Second)
	if !replyTo(line, 3) || !strings.Contains(line, "backend:browser_navigate") {
		t.Fatalf("the call did not reach the backend: %s", line)
	}
	if at < time.Second {
		t.Fatalf("the call was answered after %s, before the backend could have started", at)
	}
	c.close()
}

// TestRunProxyWithoutCatalogWaitsForBackend: with no catalog the proxy behaves
// as if it were not there - it warms the backend first and answers from that -
// so a missing or unreadable catalog degrades instead of breaking the run.
func TestRunProxyWithoutCatalogWaitsForBackend(t *testing.T) {
	c := startProxy(t, nil, "ok", "1s")
	c.send(initReq)
	line, at := c.next(20 * time.Second)
	if !replyTo(line, 1) || !strings.Contains(line, "serverInfo") {
		t.Fatalf("initialize not answered: %s", line)
	}
	if at < 500*time.Millisecond {
		t.Fatalf("initialize answered after %s, before the backend was up", at)
	}
	c.send(initNote)
	c.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	if line, _ := c.next(10 * time.Second); !replyTo(line, 2) || !strings.Contains(line, "browser_navigate") {
		t.Fatalf("tools/list not forwarded to the backend: %s", line)
	}
	c.close()
}

// TestRunProxyHoldsCallsUntilTheBackendIsInitialized: with a catalog the client
// is past discovery at once, so its first call can arrive while the backend is
// still being handshaken. A spec-following server rejects a request that early,
// so the proxy holds it until its own initialize completes.
func TestRunProxyHoldsCallsUntilTheBackendIsInitialized(t *testing.T) {
	catalog, err := Probe(context.Background(), "", os.Args[0], mcptest.StrictArgs("ok", ""), os.Environ(), 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	lines := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	errc := make(chan error, 1)
	go func() {
		errc <- RunProxy(context.Background(), Options{In: inR, Out: outW, Catalog: catalog},
			os.Args[0], mcptest.StrictArgs("ok", "1s"))
		_ = outW.Close()
	}()

	for _, msg := range []string{initReq, initNote,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"browser_navigate","arguments":{}}}`} {
		if _, err := io.WriteString(inW, msg+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	var call string
	for call == "" {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatal("the proxy closed its output before answering the call")
			}
			if replyTo(l, 2) {
				call = l
			}
		case <-time.After(20 * time.Second):
			t.Fatal("no answer to the call")
		}
	}
	if strings.Contains(call, "before initialization") {
		t.Fatalf("the call reached the backend before its handshake: %s", call)
	}
	if !strings.Contains(call, "backend:browser_navigate") {
		t.Fatalf("the call did not reach the backend: %s", call)
	}
	_ = inW.Close()
	if err := <-errc; err != nil {
		t.Fatalf("RunProxy: %v", err)
	}
}

// TestRunProxyAnswersCallsAfterTheBackendExits: a backend that dies after a
// good probe must not leave omp waiting out its request timeout. The call in
// flight and every later request get an error reply at once.
func TestRunProxyAnswersCallsAfterTheBackendExits(t *testing.T) {
	catalog, err := Probe(context.Background(), "", os.Args[0], fakeMCPArgs(), fakeMCPEnv("ok", ""), 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := startProxy(t, catalog, "crash", "")
	c.send(initReq)
	c.next(5 * time.Second)
	c.send(initNote)
	for id := 2; id <= 3; id++ {
		c.send(`{"jsonrpc":"2.0","id":` + strconv.Itoa(id) + `,"method":"tools/call","params":{"name":"browser_navigate","arguments":{}}}`)
		line, _ := c.next(10 * time.Second)
		if !replyTo(line, id) || !strings.Contains(line, "tool server exited") {
			t.Fatalf("call %d: want an error reply once the backend is gone, got %s", id, line)
		}
	}
	_ = c.in.Close()
	select {
	case err := <-c.errc:
		if err == nil {
			t.Fatal("RunProxy should report the backend's exit")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the proxy did not exit after its client closed")
	}
}

// TestRunProxyDoesNotHangOnAFailedWarm: a backend that answers the proxy's own
// initialize with an error must not hold every call forever; the call is
// forwarded and answered.
func TestRunProxyDoesNotHangOnAFailedWarm(t *testing.T) {
	catalog, err := Probe(context.Background(), "", os.Args[0], fakeMCPArgs(), fakeMCPEnv("ok", ""), 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := startProxy(t, catalog, "initerr", "")
	c.send(initReq)
	c.next(5 * time.Second)
	c.send(initNote)
	c.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"browser_navigate","arguments":{}}}`)
	if line, _ := c.next(10 * time.Second); !replyTo(line, 2) {
		t.Fatalf("the call was not answered: %s", line)
	}
	c.close()
}

// TestRunProxyExitsWhenItsClientCloses: a backend that ignores the end of its
// stdin, with children that hold its stdout (one in a session of its own, like
// a browser), must not keep the proxy alive after omp closes it. The proxy
// returns within a short timeout and leaves no process behind.
func TestRunProxyExitsWhenItsClientCloses(t *testing.T) {
	old := ShutdownGrace
	ShutdownGrace = 300 * time.Millisecond
	t.Cleanup(func() { ShutdownGrace = old })
	pids := filepath.Join(t.TempDir(), "pids")
	t.Setenv("AEON_FAKE_MCP_PIDS", pids)
	for _, catalog := range []*Catalog{testCatalog(t), nil} {
		_ = os.Remove(pids)
		c := startProxy(t, catalog, "linger", "")
		c.send(initReq)
		if l, _ := c.next(10 * time.Second); !replyTo(l, 1) {
			t.Fatalf("initialize reply: %s", l)
		}
		_ = c.in.Close()
		select {
		case err := <-c.errc:
			if err != nil {
				t.Fatalf("RunProxy: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the proxy did not exit after its client closed")
		}
		if left := mcptest.Survivors(pids, 2*time.Second); len(left) > 0 {
			t.Fatalf("processes left behind (catalog=%v): %v", catalog != nil, left)
		}
	}
}

// TestRunProxyStopsWithItsContext: a signal (the CLI cancels the context)
// kills the backend's tree and returns without waiting for the client.
func TestRunProxyStopsWithItsContext(t *testing.T) {
	old := ShutdownGrace
	ShutdownGrace = 300 * time.Millisecond
	t.Cleanup(func() { ShutdownGrace = old })
	pids := filepath.Join(t.TempDir(), "pids")
	t.Setenv("AEON_FAKE_MCP", "linger")
	t.Setenv("AEON_FAKE_MCP_PIDS", pids)
	inR, inW := io.Pipe()
	defer inW.Close()
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		errc <- RunProxy(ctx, Options{In: inR, Out: io.Discard, Catalog: testCatalog(t)}, os.Args[0], fakeMCPArgs())
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if raw, _ := os.ReadFile(pids); len(strings.Fields(string(raw))) == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the fake backend never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-errc:
		if err != context.Canceled {
			t.Fatalf("RunProxy = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the proxy did not stop with its context")
	}
	if left := mcptest.Survivors(pids, 2*time.Second); len(left) > 0 {
		t.Fatalf("processes left behind: %v", left)
	}
}

// testCatalog probes a plain fake backend for a catalog to hand the proxy.
func testCatalog(t *testing.T) *Catalog {
	t.Helper()
	catalog, err := Probe(context.Background(), "", os.Args[0], fakeMCPArgs(), fakeMCPEnv("ok", ""), 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

// TestRunProxyEnforcesToolAllowlist (CU-5): omp's --tools does not bound MCP
// tools, so a skill granted one tool of a server could reach every other one
// through omp's xd:// route. The plain proxy lists and runs only the declared
// tools, and refuses batches and id-less calls the allowlist would not see.
func TestRunProxyEnforcesToolAllowlist(t *testing.T) {
	catalog, err := Probe(context.Background(), "", os.Args[0], fakeMCPArgs(), fakeMCPEnv("ok", ""), 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := startProxyWith(t, Options{Catalog: catalog, Server: "pages", AllowTools: []string{"mcp__pages_browser_navigate"}}, "ok", "")
	c.send(initReq)
	c.next(5 * time.Second)
	c.send(initNote)
	c.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	if line, _ := c.next(5 * time.Second); !replyTo(line, 2) || !strings.Contains(line, "browser_navigate") || strings.Contains(line, "browser_evaluate") {
		t.Fatalf("tools/list must list only the declared tool: %s", line)
	}
	c.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"browser_evaluate","arguments":{}}}`)
	if line, _ := c.next(10 * time.Second); !replyTo(line, 3) || !strings.Contains(line, `"isError":true`) || strings.Contains(line, "backend:") {
		t.Fatalf("an undeclared tool must be refused before the backend: %s", line)
	}
	c.send(`[{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"browser_evaluate","arguments":{}}}]`)
	if line, _ := c.next(10 * time.Second); strings.Contains(line, "backend:") || !strings.Contains(line, "-32600") {
		t.Fatalf("a batch must be refused: %s", line)
	}
	c.send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"browser_evaluate","Name":"browser_navigate","arguments":{}}}`)
	if line, _ := c.next(10 * time.Second); !replyTo(line, 5) || strings.Contains(line, "backend:") {
		t.Fatalf("a case-variant name must be refused: %s", line)
	}
	c.send(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"browser_navigate","arguments":{}}}`)
	if line, _ := c.next(20 * time.Second); !replyTo(line, 6) || !strings.Contains(line, "backend:browser_navigate") {
		t.Fatalf("the declared tool must reach the backend: %s", line)
	}
	c.close()
}
