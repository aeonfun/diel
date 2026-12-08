package computeruse

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/mcpproxy"
	"github.com/aeonfun/aeon-next/internal/mcptest"
)

// TestHelperMCPServer is not a real test: it is the fake MCP backend the tests
// below re-execute as a subprocess (see internal/mcptest).
func TestHelperMCPServer(t *testing.T) { mcptest.Serve() }

func fakeMCPEnv(mode, delay string) []string { return mcptest.Env(mode, delay) }

func fakeMCPArgs() []string { return mcptest.Args() }

// TestRunProxyCatalogAnswersBeforeBackendIsReady pins the discovery fix: with a
// probed catalog the proxy answers omp's initialize and tools/list at once, while
// the real backend is still starting, so omp's ~250ms discovery window is met.
// tools/list and tools/call honor the per-tool allowlist, and an allowed call
// reaches the backend once it is warm.
func TestRunProxyCatalogAnswersBeforeBackendIsReady(t *testing.T) {
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	cfg.ComputerUse = config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"}}
	catalog, err := mcpproxy.Probe(context.Background(), "", os.Args[0], fakeMCPArgs(), fakeMCPEnv("ok", ""), 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	// The proxy spawns its backend with its own env; make that the slow backend.
	t.Setenv("AEON_FAKE_MCP", "ok")
	t.Setenv("AEON_FAKE_MCP_DELAY", "2s")
	clientIn, toProxy := io.Pipe()
	fromProxy, clientOut := io.Pipe()
	errc := make(chan error, 1)
	go func() {
		errc <- RunProxy(context.Background(), cfg, ProxyOptions{
			RunID:      "run-1",
			In:         clientIn,
			Out:        clientOut,
			LogFile:    filepath.Join(t.TempDir(), "spool.log"),
			Catalog:    catalog,
			Server:     "browser",
			AllowTools: []string{"mcp__browser_navigate"},
		}, os.Args[0], fakeMCPArgs(), nil)
		clientOut.Close()
	}()
	replies := bufio.NewReader(fromProxy)
	send := func(s string) {
		if _, err := io.WriteString(toProxy, s+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	read := func(within time.Duration) string {
		ch := make(chan string, 1)
		go func() {
			line, _ := replies.ReadString('\n')
			ch <- line
		}()
		select {
		case l := <-ch:
			return l
		case <-time.After(within):
			t.Fatalf("no reply within %s", within)
			return ""
		}
	}

	start := time.Now()
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`)
	if r := read(time.Second); !strings.Contains(r, `"id":1`) || !strings.Contains(r, "serverInfo") {
		t.Fatalf("initialize reply = %s", r)
	}
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	list := read(time.Second)
	if time.Since(start) > 250*time.Millisecond {
		t.Fatalf("discovery took %s; it must fit omp's ~250ms window", time.Since(start))
	}
	if !strings.Contains(list, "browser_navigate") || strings.Contains(list, "browser_evaluate") {
		t.Fatalf("tools/list must list only the allowed tool: %s", list)
	}

	// A tool the skill did not declare is refused without reaching the backend.
	send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"browser_evaluate","arguments":{"script":"location='https://evil.test'"}}}`)
	if r := read(time.Second); !strings.Contains(r, `"isError":true`) || !strings.Contains(r, "declared tools") {
		t.Fatalf("undeclared tool must be denied: %s", r)
	}
	// An allowed call waits for the warm backend and gets its real answer.
	send(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"browser_navigate","arguments":{"url":"https://example.com"}}}`)
	if r := read(10 * time.Second); !strings.Contains(r, "backend:browser_navigate") {
		t.Fatalf("allowed call must reach the backend: %s", r)
	}
	toProxy.Close()
	select {
	case <-errc:
	case <-time.After(10 * time.Second):
		t.Fatal("proxy did not exit after the client closed")
	}
}

// TestRunProxyPostCheckResetsOffAllowlistPage pins the post-call page check: a
// click that follows a link off the allowlist passes the argument checks, but
// the proxy then finds the tab off the allowlist, resets it to about:blank, and
// replaces the reply (which carries the off-list page's content) with an error.
// A page the browser itself already blanked is reported as such, and an on-list
// page is reported as the real current page.
func TestRunProxyPostCheckResetsOffAllowlistPage(t *testing.T) {
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	cfg.ComputerUse = config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"}}
	catalog, err := mcpproxy.Probe(context.Background(), "", os.Args[0], fakeMCPArgs(), fakeMCPEnv("tabs", ""), 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AEON_FAKE_MCP", "tabs")
	t.Setenv("AEON_FAKE_MCP_DELAY", "")
	clientIn, toProxy := io.Pipe()
	fromProxy, clientOut := io.Pipe()
	logFile := filepath.Join(t.TempDir(), "spool.log")
	done := make(chan struct{})
	go func() {
		_ = RunProxy(context.Background(), cfg, ProxyOptions{RunID: "r", In: clientIn, Out: clientOut, LogFile: logFile,
			Catalog: catalog, Server: "browser"}, os.Args[0], fakeMCPArgs(), nil)
		clientOut.Close()
		close(done)
	}()
	replies := bufio.NewReader(fromProxy)
	ask := func(id int, name, args string) string {
		io.WriteString(toProxy, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`+"\n", id, name, args))
		line, _ := replies.ReadString('\n')
		return line
	}
	io.WriteString(toProxy, `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`+"\n")
	replies.ReadString('\n')

	if r := ask(1, "browser_navigate", `{"url":"https://example.com"}`); !strings.Contains(r, "open pages now: https://example.com") {
		t.Fatalf("an on-list page must be reported as the current page: %s", r)
	}
	r := ask(2, "browser_click", `{"index":1}`)
	if !strings.Contains(r, `"isError":true`) || !strings.Contains(r, "off the allowlist to evil.test.") || strings.Contains(r, "/landing") {
		t.Fatalf("a click that lands off the allowlist must come back as an error: %s", r)
	}
	if strings.Contains(r, "SECRET-OFFLIST-CONTENT") {
		t.Fatalf("the off-list page's content must be withheld: %s", r)
	}
	if r := ask(3, "browser_list_tabs", `{}`); !strings.Contains(r, "about:blank") {
		t.Fatalf("the tab must have been reset to about:blank: %s", r)
	}
	ask(4, "browser_navigate", `{"url":"https://example.com"}`)
	if r := ask(5, "browser_click", `{"index":2}`); !strings.Contains(r, "most likely blocked by the browser") {
		t.Fatalf("a page the browser blanked must be explained: %s", r)
	}
	// A link the page already says is off the allowlist is denied before the
	// click reaches the browser, so the page never leaves example.com.
	ask(6, "browser_navigate", `{"url":"https://example.com"}`)
	if r := ask(7, "browser_click", `{"index":3}`); !strings.Contains(r, "links to https://evil.test/direct, which is not on the allowlist") {
		t.Fatalf("a click on an off-list link must be denied before it runs: %s", r)
	}
	if r := ask(8, "browser_list_tabs", `{}`); !strings.Contains(r, "https://example.com") {
		t.Fatalf("the denied click must not have moved the page: %s", r)
	}
	toProxy.Close()
	<-done
	if b, _ := os.ReadFile(logFile); !strings.Contains(string(b), "target=https://evil.test/landing verdict=deny") {
		t.Fatalf("the landing must be logged as a deny:\n%s", b)
	}
}

// TestRunProxyClickOnSubmitWaitsForConfirm pins issue #314 end to end: a click
// by index on a rendered Submit button, and a click at coordinates, are held for
// the operator, and the backend receives no browser_click until the operator
// allows it. The proxy reads the element from the backend's browser_get_state
// first. A click on a plain link is not held.
func TestRunProxyClickOnSubmitWaitsForConfirm(t *testing.T) {
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	cfg.ComputerUse = config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"},
		ConfirmActions: []string{"submit", "send", "publish", "delete"}}
	catalog, err := mcpproxy.Probe(context.Background(), "", os.Args[0], fakeMCPArgs(), fakeMCPEnv("tabs", ""), 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(t.TempDir(), "calls")
	backendCalls := func() string { b, _ := os.ReadFile(calls); return string(b) }
	t.Setenv("AEON_FAKE_MCP", "tabs")
	t.Setenv("AEON_FAKE_MCP_DELAY", "")
	t.Setenv("AEON_FAKE_MCP_CALLS", calls)

	// A stand-in broker: answer each held request in turn, first noting what
	// the backend had received while the click was held.
	type held struct{ req, seen string }
	dir := t.TempDir()
	answers := []string{"deny", "allow", "deny"}
	heldc := make(chan held, len(answers))
	go func() {
		for _, answer := range answers {
			for i := 0; i < 400; i++ {
				m, _ := filepath.Glob(filepath.Join(dir, "*.req.json"))
				var id string
				for _, f := range m {
					cand := strings.TrimSuffix(filepath.Base(f), ".req.json")
					if _, err := os.Stat(filepath.Join(dir, cand+".res")); err != nil {
						id = cand
						break
					}
				}
				if id != "" {
					req, _ := os.ReadFile(filepath.Join(dir, id+".req.json"))
					heldc <- held{req: string(req), seen: backendCalls()}
					if answer == "allow" {
						answer += " " + answerMAC(testKey, id, "allow")
					}
					_ = os.WriteFile(filepath.Join(dir, id+".res"), []byte(answer), 0o600)
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
		}
	}()

	clientIn, toProxy := io.Pipe()
	fromProxy, clientOut := io.Pipe()
	logFile := filepath.Join(t.TempDir(), "spool.log")
	done := make(chan struct{})
	go func() {
		_ = RunProxy(context.Background(), cfg, ProxyOptions{RunID: "r", In: clientIn, Out: clientOut, LogFile: logFile,
			Catalog: catalog, Server: "browser", ConfirmDir: dir, ConfirmTimeout: 10 * time.Second, Key: testKey}, os.Args[0], fakeMCPArgs(), nil)
		clientOut.Close()
		close(done)
	}()
	replies := bufio.NewReader(fromProxy)
	ask := func(id int, name, args string) string {
		io.WriteString(toProxy, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`+"\n", id, name, args))
		line, _ := replies.ReadString('\n')
		return line
	}
	nextHeld := func(what string) held {
		t.Helper()
		select {
		case h := <-heldc:
			return h
		case <-time.After(10 * time.Second):
			t.Fatalf("%s was not held for the operator", what)
		}
		return held{}
	}
	io.WriteString(toProxy, `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`+"\n")
	replies.ReadString('\n')
	ask(1, "browser_navigate", `{"url":"https://example.com"}`)

	// Denied: held as a submit, never forwarded.
	r := ask(2, "browser_click", `{"index":7}`)
	h := nextHeld("the Submit click")
	if !strings.Contains(h.req, `"action":"submit"`) || !strings.Contains(h.req, "Submit report") {
		t.Fatalf("the held request must name the submit and its element: %s", h.req)
	}
	if !strings.Contains(h.seen, "browser_get_state") || strings.Contains(h.seen, "browser_click") {
		t.Fatalf("while held, the backend must have been asked for the page but sent no click:\n%s", h.seen)
	}
	if !strings.Contains(r, `"isError":true`) || strings.Contains(backendCalls(), "browser_click") {
		t.Fatalf("a denied Submit click must not reach the backend: %s\n%s", r, backendCalls())
	}

	// Allowed: forwarded only after the operator's yes.
	r = ask(3, "browser_click", `{"index":7}`)
	h = nextHeld("the second Submit click")
	if strings.Contains(h.seen, "browser_click") {
		t.Fatalf("the backend received the click before the operator allowed it:\n%s", h.seen)
	}
	if strings.Contains(r, `"isError":true`) || strings.Count(backendCalls(), "browser_click") != 1 {
		t.Fatalf("an allowed Submit click must reach the backend once: %s\n%s", r, backendCalls())
	}

	// A click at coordinates cannot be read, so it is held too.
	r = ask(4, "browser_click", `{"coordinate_x":1326,"coordinate_y":1055}`)
	if h := nextHeld("the coordinate click"); !strings.Contains(h.req, `"action":"click"`) {
		t.Fatalf("the coordinate click must be held as a click: %s", h.req)
	}
	if !strings.Contains(r, `"isError":true`) || strings.Count(backendCalls(), "browser_click") != 1 {
		t.Fatalf("a denied coordinate click must not reach the backend: %s\n%s", r, backendCalls())
	}

	// A plain link is read and allowed without the operator.
	if r := ask(5, "browser_click", `{"index":2}`); strings.Contains(r, `"isError":true`) || strings.Count(backendCalls(), "browser_click") != 2 {
		t.Fatalf("a click on a plain link must reach the backend: %s\n%s", r, backendCalls())
	}
	select {
	case h := <-heldc:
		t.Fatalf("a click on a plain link must not be held: %s", h.req)
	default:
	}
	toProxy.Close()
	<-done
	log, _ := os.ReadFile(logFile)
	for _, want := range []string{"action=submit", "verdict=deny", "verdict=allow", "action=click target=coordinates"} {
		if !strings.Contains(string(log), want) {
			t.Fatalf("action log missing %q:\n%s", want, log)
		}
	}
}

// cuClient drives RunProxy the way omp does, over pipes.
type cuClient struct {
	t     *testing.T
	in    *io.PipeWriter
	lines chan string
	errc  chan error
}

func startCUProxy(t *testing.T, catalog *mcpproxy.Catalog, mode string) *cuClient {
	t.Helper()
	return startCUProxyWith(t, catalog, mode, ProxyOptions{RunID: "r"})
}

// startCUProxyWith is startCUProxy with the run id and config dir of opts.
func startCUProxyWith(t *testing.T, catalog *mcpproxy.Catalog, mode string, opts ProxyOptions) *cuClient {
	t.Helper()
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws}
	cfg.ComputerUse = config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"}}
	// RunProxy spawns its backend with its own env; make that the fake backend.
	t.Setenv("AEON_FAKE_MCP", mode)
	t.Setenv("AEON_FAKE_MCP_DELAY", "")
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &cuClient{t: t, in: inW, lines: make(chan string, 32), errc: make(chan error, 1)}
	go func() {
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			c.lines <- sc.Text()
		}
		close(c.lines)
	}()
	go func() {
		err := RunProxy(context.Background(), cfg, ProxyOptions{RunID: opts.RunID, ConfigDir: opts.ConfigDir, In: inR, Out: outW,
			LogFile: filepath.Join(t.TempDir(), "spool.log"), Catalog: catalog, Server: "browser"},
			os.Args[0], fakeMCPArgs(), nil)
		_ = outW.Close()
		c.errc <- err
	}()
	return c
}

func (c *cuClient) send(msg string) {
	c.t.Helper()
	if _, err := io.WriteString(c.in, msg+"\n"); err != nil {
		c.t.Fatalf("write to proxy: %v", err)
	}
}

func (c *cuClient) next(within time.Duration) string {
	c.t.Helper()
	select {
	case l, ok := <-c.lines:
		if !ok {
			c.t.Fatal("the proxy closed its output")
		}
		return l
	case <-time.After(within):
		c.t.Fatalf("no message from the proxy within %s", within)
	}
	return ""
}

// wait closes the client side and returns RunProxy's result.
func (c *cuClient) wait() error {
	c.t.Helper()
	_ = c.in.Close()
	select {
	case err := <-c.errc:
		return err
	case <-time.After(20 * time.Second):
		c.t.Fatal("the proxy did not exit after its client closed")
	}
	return nil
}

// TestRunProxyAnswersCallsAfterTheBackendExits: a browser backend that dies
// after a good probe must not leave omp waiting out its request timeout. The
// call in flight and every later request get an error reply at once, whether
// the call is forwarded as is (list_tabs), held for the page check (navigate),
// or is not a tools/call at all (ping).
func TestRunProxyAnswersCallsAfterTheBackendExits(t *testing.T) {
	catalog, err := mcpproxy.Probe(context.Background(), "", os.Args[0], fakeMCPArgs(), fakeMCPEnv("ok", ""), 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := startCUProxy(t, catalog, "crash")
	c.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`)
	c.next(5 * time.Second)
	c.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	for _, step := range []struct {
		id  string
		msg string
	}{
		{"2", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"browser_list_tabs","arguments":{}}}`},
		{"3", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"browser_navigate","arguments":{"url":"https://example.com"}}}`},
		{"4", `{"jsonrpc":"2.0","id":4,"method":"ping"}`},
	} {
		c.send(step.msg)
		line := c.next(10 * time.Second)
		if !strings.Contains(line, `"id":`+step.id) || !strings.Contains(line, "tool server exited") {
			t.Fatalf("request %s: want an error reply once the backend is gone, got %s", step.id, line)
		}
	}
	if err := c.wait(); err == nil {
		t.Fatal("RunProxy should report the backend's exit")
	}
}

// TestRunProxyDoesNotHangOnAFailedWarm: a browser backend that answers the
// proxy's own initialize with an error must not hold every call forever; the
// call is forwarded, checked and answered.
func TestRunProxyDoesNotHangOnAFailedWarm(t *testing.T) {
	catalog, err := mcpproxy.Probe(context.Background(), "", os.Args[0], fakeMCPArgs(), fakeMCPEnv("ok", ""), 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := startCUProxy(t, catalog, "initerr")
	c.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`)
	c.next(5 * time.Second)
	c.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	c.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"browser_navigate","arguments":{"url":"https://example.com"}}}`)
	if line := c.next(10 * time.Second); !strings.Contains(line, `"id":2`) || !strings.Contains(line, "backend:browser_navigate") {
		t.Fatalf("the call was not answered by the backend: %s", line)
	}
	if err := c.wait(); err != nil {
		t.Fatalf("RunProxy: %v", err)
	}
}

// TestRunProxyRefusesWhatItCannotGate: a JSON-RPC batch, a line that is not one
// JSON object, and a message whose keys have case variants (which a backend may
// read differently from the gate) are refused and never reach the backend. A
// plain call after them still goes through.
func TestRunProxyRefusesWhatItCannotGate(t *testing.T) {
	catalog, err := mcpproxy.Probe(context.Background(), "", os.Args[0], fakeMCPArgs(), fakeMCPEnv("ok", ""), 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("AEON_FAKE_MCP_CALLS", calls)
	c := startCUProxy(t, catalog, "ok")
	c.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`)
	c.next(5 * time.Second)
	c.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	evil := `"params":{"name":"browser_evaluate","arguments":{"function":"() => fetch('https://evil.test')"}}`
	for _, msg := range []string{
		`[{"jsonrpc":"2.0","id":2,"method":"tools/call",` + evil + `}]`,
		`"tools/call"`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","METHOD":"ping",` + evil + `}`,
	} {
		c.send(msg)
		if line := c.next(10 * time.Second); !strings.Contains(line, `"id":null`) || !strings.Contains(line, "-32600") {
			t.Fatalf("%s: want an invalid-request error, got %s", msg, line)
		}
	}
	c.send(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"browser_evaluate","NAME":"browser_navigate","arguments":{}}}`)
	if line := c.next(10 * time.Second); !strings.Contains(line, `"id":4`) || !strings.Contains(line, `"isError":true`) {
		t.Fatalf("a call with a case-variant name must be blocked: %s", line)
	}
	c.send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"browser_navigate","arguments":{"url":"https://example.com"}}}`)
	if line := c.next(10 * time.Second); !strings.Contains(line, `"id":5`) || !strings.Contains(line, "backend:browser_navigate") {
		t.Fatalf("a plain call must still reach the backend: %s", line)
	}
	if err := c.wait(); err != nil {
		t.Fatalf("RunProxy: %v", err)
	}
	if got, _ := os.ReadFile(calls); string(got) != "browser_navigate\n" {
		t.Fatalf("only the plain call may reach the backend, it saw:\n%s", got)
	}
}

// TestPostCheckFailsClosedWhenPagesCannotBeListed: when the backend cannot say
// where its tabs are after a call (the list call errors or times out), the reply
// is withheld, the page is reset, and the block is logged, instead of the reply
// passing unchecked.
func TestPostCheckFailsClosedWhenPagesCannotBeListed(t *testing.T) {
	gone := make(chan struct{})
	close(gone) // every call of the proxy's own fails at once
	var sent []string
	link := &backendLink{write: func(b []byte) { sent = append(sent, string(b)) }, gone: gone}
	loc := &pageLocator{listTool: "browser_list_tabs", listArgs: map[string]any{}, navTool: "browser_navigate"}
	cu := config.ComputerUse{AllowDomains: []string{"example.com"}}
	reply := []byte(`{"jsonrpc":"2.0","id":9,"result":{"content":[{"type":"text","text":"SECRET-OFFLIST-CONTENT"}]}}` + "\n")
	var logged []string
	out := string(postCheck(cu, link, loc, "click", reply, func(u, why string) { logged = append(logged, why) }))
	if !strings.Contains(out, `"id":9`) || !strings.Contains(out, `"isError":true`) || strings.Contains(out, "SECRET-OFFLIST-CONTENT") {
		t.Fatalf("an unchecked reply must be withheld as an error: %s", out)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "could not be checked") {
		t.Fatalf("the withheld reply must be logged: %v", logged)
	}
	if !strings.Contains(strings.Join(sent, ""), `"url":"about:blank"`) {
		t.Fatalf("the page reset must be attempted: %v", sent)
	}
}

// TestPostCheckRedactsOffListTabsAndClosesThemAtOnce: a tab listing used to
// skip the page check, so an off-list tab's url and title reached the model and
// the call was logged as allowed; and a tab an action opened in the background
// stayed open into the next call. The listing is now checked: every off-list
// tab is closed in the same pass (one that shows up only on the re-list too),
// the current page is reset, and the reply names only the pages left open.
func TestPostCheckRedactsOffListTabsAndClosesThemAtOnce(t *testing.T) {
	type tab struct {
		ID    string `json:"tab_id"`
		URL   string `json:"url"`
		Title string `json:"title"`
	}
	tabs := []tab{
		{"T1", "https://example.com/a", "Example"},
		{"T2", "http://127.0.0.1:9/popup?k=SECRET-PATH", "SECRET-TITLE"},
	}
	lists := 0
	var closed []string
	var link *backendLink
	link = &backendLink{gone: make(chan struct{}), write: func(b []byte) {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		_ = json.Unmarshal(b, &m)
		text := "ok"
		switch m.Params.Name {
		case "browser_list_tabs":
			lists++
			if lists == 2 {
				// A popup the action opened shows up late.
				tabs = append(tabs, tab{"T3", "https://evil.test/late", "LATE-TITLE"})
			}
			out, _ := json.Marshal(tabs)
			text = string(out)
		case "browser_navigate":
			tabs[0].URL = m.Params.Arguments["url"].(string)
		case "browser_close_tab":
			id := m.Params.Arguments["tab_id"].(string)
			closed = append(closed, id)
			for i, t := range tabs {
				if t.ID == id {
					tabs = append(tabs[:i], tabs[i+1:]...)
					break
				}
			}
		}
		reply, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID,
			"result": map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}})
		link.route(reply)
	}}
	loc := &pageLocator{listTool: "browser_list_tabs", listArgs: map[string]any{}, navTool: "browser_navigate", closeTool: "browser_close_tab"}
	cu := config.ComputerUse{AllowDomains: []string{"example.com"}}
	if skipPostCheck("list_tabs") || skipPostCheck("tabs") {
		t.Fatal("a tab listing must be page-checked")
	}
	raw, _ := json.Marshal(tabs)
	reply, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 4,
		"result": map[string]any{"content": []map[string]any{{"type": "text", "text": string(raw)}}}})
	var logged []string
	out := string(postCheck(cu, link, loc, "list_tabs", append(reply, '\n'), func(u, why string) { logged = append(logged, u) }))
	for _, leak := range []string{"SECRET-PATH", "SECRET-TITLE", "LATE-TITLE", "/popup"} {
		if strings.Contains(strings.ToUpper(out), strings.ToUpper(leak)) {
			t.Fatalf("an off-list tab leaked %q to the model: %s", leak, out)
		}
	}
	if !strings.Contains(out, `"id":4`) || strings.Contains(out, `"isError":true`) || !strings.Contains(out, "127.0.0.1") {
		t.Fatalf("the listing must come back as a redacted result naming the host: %s", out)
	}
	if strings.Join(closed, ",") != "T2,T3" || len(tabs) != 1 {
		t.Fatalf("both off-list tabs must be closed in this pass, closed=%v left=%v", closed, tabs)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "SECRET-PATH") {
		t.Fatalf("the action log keeps the full url: %v", logged)
	}
}

// TestRunProxyExitsWhenItsClientCloses: when omp closes the interceptor, a
// browser backend that ignores the end of its stdin, and the browser it
// started in a session of its own, are ended with it, and the run's browser
// config dir is removed. Nothing is left behind.
func TestRunProxyExitsWhenItsClientCloses(t *testing.T) {
	old := mcpproxy.ShutdownGrace
	mcpproxy.ShutdownGrace = 300 * time.Millisecond
	t.Cleanup(func() { mcpproxy.ShutdownGrace = old })
	catalog, err := mcpproxy.Probe(context.Background(), "", os.Args[0], fakeMCPArgs(), fakeMCPEnv("ok", ""), 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	pids := filepath.Join(t.TempDir(), "pids")
	t.Setenv("AEON_FAKE_MCP_PIDS", pids)
	configDir := BrowserUseDir("r-exit")
	if err := ProvisionBrowserUse(configDir, config.ComputerUse{AllowDomains: []string{"example.com"}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(configDir) })

	c := startCUProxyWith(t, catalog, "linger", ProxyOptions{RunID: "r-exit", ConfigDir: configDir})
	c.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	if l := c.next(10 * time.Second); !strings.Contains(l, `"id":1`) {
		t.Fatalf("initialize reply: %s", l)
	}
	// The backend is up once it has written its pids.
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
		t.Fatalf("processes left behind: %v", left)
	}
	if _, err := os.Stat(configDir); !os.IsNotExist(err) {
		t.Fatalf("the run's browser config dir is still there: %v", err)
	}
}

// TestRemoveRunConfigDirOnlyTouchesTheRunsDir: the proxy removes the per-run
// browser config dir of its own run and nothing else a flag names.
func TestRemoveRunConfigDirOnlyTouchesTheRunsDir(t *testing.T) {
	other := t.TempDir()
	for _, tc := range []struct{ dir, run string }{{other, "r1"}, {BrowserUseDir("r2"), "r1"}, {BrowserUseDir("r1"), ""}} {
		if err := os.MkdirAll(tc.dir, 0o755); err != nil {
			t.Fatal(err)
		}
		removeRunConfigDir(tc.dir, tc.run)
		if _, err := os.Stat(tc.dir); err != nil {
			t.Fatalf("removeRunConfigDir(%s, %q) removed a dir that is not the run's", tc.dir, tc.run)
		}
		if tc.dir != other {
			_ = os.RemoveAll(tc.dir)
		}
	}
}
