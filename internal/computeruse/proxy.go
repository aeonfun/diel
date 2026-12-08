package computeruse

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/mcpproxy"
)

// The interceptor (§8) sits between omp and the browser backend's MCP server as a
// mediating stdio proxy. omp speaks JSON-RPC to this proxy; the proxy speaks the
// same protocol to the real backend it spawns. Every tools/call is checked by
// decideToolCall before it reaches the backend: an allowed call is forwarded
// verbatim, a denied call is answered with an MCP tool error and never reaches
// the browser, and every decision is appended to the durable action log. This is
// the enforcement the domain allowlist and the confirm set need but that the
// injected prompt alone cannot provide, and it makes the action log truthful even
// when a backend tool would otherwise report a blocked navigation as success.
//
// The runner wires this proxy in automatically for a computer-use run
// (wrapComputerUseServers): omp launches `aeon computer-use proxy` in place of
// the backend's own MCP server. Two conditions make omp's print-mode tool
// discovery succeed through the wrapper: the run workspace must be a git
// repository (omp only reads a workspace .omp/mcp.json as project config inside
// one), and the proxy must answer initialize and tools/list inside omp's ~250ms
// startup window. The runner probes the backend before the run (Probe) and hands
// the result over as a Catalog, so the proxy answers both from it instantly and
// warms the real backend in the background. Without a catalog (the standalone
// CLI case) the proxy warms the backend first and answers initialize from that.

// ProxyOptions configures one interceptor run.
type ProxyOptions struct {
	RunID       string
	Interactive bool      // an operator TTY is available to resolve a confirm
	In          io.Reader // messages from omp (the client)
	Out         io.Writer // messages to omp (the client)
	// LogFile, when set, is where each action-log line is spooled. omp runs an
	// MCP server (this proxy) in a sandbox whose writes into the run workspace are
	// discarded, so the proxy cannot append the committed log itself; it spools to
	// this path outside the workspace and the runner ingests it after the run.
	// Empty falls back to writing LogPath(workspace) directly (the standalone CLI
	// case, outside any sandbox).
	LogFile string
	// Catalog, when set, is the backend's probed handshake and tool list. The
	// proxy answers omp's initialize and tools/list from it without waiting for
	// the backend, which is what lets omp discover the tools in time.
	Catalog *mcpproxy.Catalog
	// Server is the MCP server name omp mounts this proxy under, and AllowTools
	// the mounted tool names (mcp__<server>_<tool>) the skill declared. When
	// AllowTools is non-empty, only those tools are listed and callable: omp's
	// --tools list does not stop a model from reaching any other tool of a
	// mounted server (its xd:// device route bypasses it), so the proxy is where a
	// per-tool allowlist actually holds.
	Server     string
	AllowTools []string
	// ConfirmDir, when set, is the hand-off directory a ConfirmBroker watches: a
	// confirm-set action with no terminal is held there for the operator's tap
	// for up to ConfirmTimeout (see confirm.go), instead of being denied at once.
	ConfirmDir     string
	ConfirmTimeout time.Duration
	// ConfigDir is the run's browser config dir (BrowserUseDir), removed when
	// the proxy shuts its backend down.
	ConfigDir string
	// Key is the run's interceptor key (see seal.go): it checks the broker's
	// signed confirm answers and seals each spooled action-log line. Without it
	// a routed confirm is never allowed.
	Key []byte

	spool *spool
	latch *stopLatch
}

// allowsTool reports whether a raw backend tool name is on the per-tool
// allowlist. An empty allowlist allows every tool.
func (o ProxyOptions) allowsTool(raw string) bool {
	if len(o.AllowTools) == 0 {
		return true
	}
	mount := mcpproxy.MountName(o.Server, raw)
	for _, a := range o.AllowTools {
		if a == mount {
			return true
		}
	}
	return false
}

// listedTools renders a tools/list result from the catalog, keeping only the
// tools the allowlist permits.
func (o ProxyOptions) listedTools() json.RawMessage {
	tools := []json.RawMessage{}
	for _, t := range o.Catalog.Tools {
		var v struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(t, &v) == nil && o.allowsTool(v.Name) {
			tools = append(tools, t)
		}
	}
	b, err := json.Marshal(map[string]any{"tools": tools})
	if err != nil {
		return json.RawMessage(`{"tools":[]}`)
	}
	return b
}

// logAction records one decision. It spools to o.LogFile when set (the wired
// case, where a direct workspace write would be swallowed by omp's tool sandbox),
// sealed with o.Key, otherwise it writes the durable log directly. Errors are
// intentionally dropped: a logging failure must not break the gate or the run.
func (o ProxyOptions) logAction(workspace, action, target string, d Decision, now time.Time) {
	if o.LogFile != "" {
		sp := o.spool
		if sp == nil {
			sp = &spool{path: o.LogFile, chain: o.Server, key: o.Key}
		}
		sp.append(ActionLine(o.RunID, action, target, d, now))
		return
	}
	_ = LogAction(workspace, o.RunID, action, target, d, now)
}

// RunProxy mediates between omp (on opts.In/opts.Out) and a backend MCP server
// spawned as realCmd with realArgs. Once the backend has exited, every request
// is answered with an error. When the client closes the stream the proxy shuts
// the backend and everything it started down (mcpproxy.Backend.Shutdown),
// removes the run's browser config dir (opts.ConfigDir), and returns, so no
// browser outlives omp. When ctx ends first, the backend is killed and RunProxy
// returns ctx's error without waiting for the client. now supplies the
// action-log timestamp (defaults to time.Now).
func RunProxy(ctx context.Context, cfg *config.File, opts ProxyOptions, realCmd string, realArgs []string, now func() time.Time) error {
	if now == nil {
		now = time.Now
	}
	// One sealed chain for this interceptor's spool, and the stop latched for
	// its whole life.
	if opts.LogFile != "" {
		opts.spool = &spool{path: opts.LogFile, chain: opts.Server, key: opts.Key}
	}
	opts.latch = &stopLatch{}
	backend, err := mcpproxy.StartBackend(realCmd, realArgs)
	if err != nil {
		return err
	}
	defer context.AfterFunc(ctx, backend.Kill)()
	defer removeRunConfigDir(opts.ConfigDir, opts.RunID)
	toServer := backend.Stdin

	// Serialize every write to the client: the server->client pump and a deny
	// response both target opts.Out, and interleaving them would corrupt a frame.
	var outMu sync.Mutex
	writeOut := func(b []byte) {
		outMu.Lock()
		_, _ = opts.Out.Write(b)
		outMu.Unlock()
	}

	// Requests forwarded to the backend whose reply goes straight to the client,
	// not yet answered. Once the backend is gone each of them, and every request
	// after, gets an error reply at once instead of waiting out omp's request
	// timeout. A call held for the page check is answered by its own goroutine.
	var pendMu sync.Mutex
	pending := map[string]json.RawMessage{}
	gone := false

	serverReader := bufio.NewReader(backend.Stdout)
	done := make(chan struct{})
	link := &backendLink{write: func(b []byte) { _, _ = toServer.Write(b) }, gone: done}
	loc := locatorFor(opts.Catalog)

	// server -> client: forward each newline-delimited message untouched. Read by
	// line (not io.Copy) so a write is one whole frame under the lock; ReadBytes
	// grows for large payloads (page HTML, screenshots).
	pump := func() {
		defer close(done)
		for {
			line, rerr := serverReader.ReadBytes('\n')
			if len(line) > 0 && !link.route(line) {
				var m struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
				}
				if json.Unmarshal(bytes.TrimSpace(line), &m) == nil && len(m.ID) > 0 && m.Method == "" {
					pendMu.Lock()
					delete(pending, string(bytes.TrimSpace(m.ID)))
					pendMu.Unlock()
				}
				writeOut(line)
			}
			if rerr != nil {
				break
			}
		}
		pendMu.Lock()
		gone = true
		ids := pending
		pending = nil
		pendMu.Unlock()
		for _, id := range ids {
			writeOut(mcpproxy.BackendGone(id))
		}
	}

	// Pre-warm the backend and keep its initialize result so omp's own initialize
	// is answered instantly instead of racing the backend's cold start. With a
	// probed catalog the answer is already known, so the warm runs in the
	// background and only messages that must reach the backend wait for it.
	var cachedInit json.RawMessage
	ready := make(chan struct{})
	if opts.Catalog != nil {
		cachedInit = opts.Catalog.Init
		go func() {
			mcpproxy.WarmBackend(toServer, serverReader)
			close(ready)
			pump()
		}()
	} else {
		cachedInit = mcpproxy.WarmBackend(toServer, serverReader)
		close(ready)
		go pump()
	}
	// toBackend forwards one message once the backend is warm. id is set for a
	// request whose reply the pump passes to the client, so it can be answered
	// if the backend goes away first.
	toBackend := func(b []byte, id json.RawMessage) {
		<-ready
		if len(id) > 0 {
			pendMu.Lock()
			if gone {
				pendMu.Unlock()
				writeOut(mcpproxy.BackendGone(id))
				return
			}
			pending[string(bytes.TrimSpace(id))] = id
			pendMu.Unlock()
		}
		link.send(b)
	}

	// pr.index reads the element a click by index would hit, before the click is
	// decided: the page-state tool is asked for the page as it is now, and the
	// element's text is matched against the confirm set. It runs on this loop, so
	// no later call reaches the backend before the click is decided. Any failure
	// leaves the element unread, and the click then needs confirmation.
	var pr pageReader
	if stateTool := stateToolFor(opts.Catalog); stateTool != "" {
		pr.index = func(index int) (element, bool) {
			<-ready
			text, err := link.call(stateTool, map[string]any{}, 15*time.Second)
			if err != nil {
				return element{}, false
			}
			return stateElement(text, index)
		}
	}
	// pr.ref does the same for a Playwright click by snapshot ref: the page's own
	// accessibility snapshot says what the ref is, not the model's "element"
	// description of it. pr.focus reads the focused element from the same
	// snapshot, for a key press that names no target.
	if snapTool := snapshotToolFor(opts.Catalog); snapTool != "" {
		snapshot := func() (string, bool) {
			<-ready
			text, err := link.call(snapTool, map[string]any{}, 15*time.Second)
			return text, err == nil
		}
		pr.ref = func(ref string) (element, bool) {
			if text, ok := snapshot(); ok {
				return snapshotElement(text, ref)
			}
			return element{}, false
		}
		pr.focus = func() (element, bool) {
			if text, ok := snapshot(); ok {
				return focusedElement(text)
			}
			return element{}, false
		}
	}

	// Calls whose reply is held for the page check. RunProxy waits for them so
	// nothing is written to the client after it returns.
	var held sync.WaitGroup

	// client -> server: answer initialize (and, with a catalog, tools/list) from
	// cache, swallow the paired initialized notification (the backend already got
	// ours), gate tools/call, and forward everything else verbatim.
	clientGone := make(chan struct{})
	go func() {
		defer close(clientGone)
		cr := bufio.NewReader(opts.In)
		for {
			line, rerr := cr.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 {
				env, ok := decodeEnvelope(line)
				switch {
				case !ok:
					// A JSON-RPC batch (an array) or a line that is not one JSON
					// object is never forwarded: the backend could read a tools/call
					// in it that the gate never saw. omp sends one message per line,
					// so this only refuses what omp would not send.
					writeOut(rpcError(nil, -32600, "Aeon Next accepts one JSON-RPC message per line; batches and unparseable messages are refused"))
				case cachedInit != nil && env.Method == "initialize" && len(env.ID) > 0:
					writeOut(initResponse(env.ID, cachedInit))
				case cachedInit != nil && strings.HasPrefix(env.Method, "notifications/initialized"):
					// swallow: the backend was already told it is initialized
				case opts.Catalog != nil && env.Method == "tools/list" && len(env.ID) > 0:
					writeOut(initResponse(env.ID, opts.listedTools()))
				case env.Method == "tools/call" && len(env.ID) == 0:
					// A tools/call notification has no reply to hold for the gate, so
					// it is dropped rather than forwarded ungated.
				case env.Method == "tools/call":
					resp, blocked := interceptClientLine(cfg, opts, line, now, pr)
					if blocked {
						writeOut(resp)
						break
					}
					fwd := line
					if resp != nil {
						fwd = resp // the call, with its arguments clamped
					}
					name, _, _ := decodeCallParams(env.Params)
					verb := toolVerb(name)
					if skipPostCheck(verb) {
						toBackend(fwd, env.ID)
						break
					}
					// Hold the reply until the page check below has run on it.
					ch := link.expect(env.ID)
					toBackend(fwd, nil)
					held.Add(1)
					go func(id json.RawMessage) {
						defer held.Done()
						var reply []byte
						select {
						case reply = <-ch:
						case <-done:
							// The pump routes a reply before it stops, so one that
							// arrived is already waiting; otherwise none will come.
							select {
							case reply = <-ch:
							default:
								link.routes.Delete(string(bytes.TrimSpace(id)))
								writeOut(mcpproxy.BackendGone(id))
								return
							}
						}
						writeOut(postCheck(cfg.ComputerUse, link, loc, verb, reply, func(u, why string) {
							opts.logAction(cfg.WorkspaceDir, verb, u,
								Decision{Verdict: "deny", Reason: why}, now())
						}))
					}(env.ID)
				case env.Method != "" && len(env.ID) > 0:
					toBackend(line, env.ID)
				default:
					toBackend(line, nil)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()
	select {
	case <-clientGone:
	case <-ctx.Done():
		// The client loop may still be adding held calls, so they are not
		// waited for: the caller is exiting on a signal.
		_ = backend.Shutdown(done)
		<-ready
		return ctx.Err()
	}
	err = backend.Shutdown(done)
	<-ready
	held.Wait()
	return err
}

// removeRunConfigDir removes the per-run browser config dir the runner wrote
// for this run (BrowserUseDir), once the backend that read it is gone, so an
// orphaned run does not leave it behind. Any other path is left alone.
func removeRunConfigDir(dir, runID string) {
	if dir == "" || runID == "" || filepath.Base(dir) != filepath.Base(BrowserUseDir(runID)) {
		return
	}
	_ = os.RemoveAll(dir)
}

// initResponse renders omp's initialize reply from the cached backend result,
// carrying omp's own request id.
func initResponse(id, result json.RawMessage) []byte {
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	if err != nil {
		return []byte("\n")
	}
	return append(b, '\n')
}

type rpcEnvelope = mcpproxy.Envelope

func decodeEnvelope(line []byte) (rpcEnvelope, bool) { return mcpproxy.DecodeEnvelope(line) }

func decodeCallParams(params json.RawMessage) (string, json.RawMessage, bool) {
	return mcpproxy.DecodeCallParams(params)
}

func rpcError(id json.RawMessage, code int, msg string) []byte {
	return mcpproxy.RPCError(id, code, msg)
}

// interceptClientLine decides one client message. It returns (response, true)
// when the call is blocked and response must be sent to the client instead of
// forwarding, (rewritten, false) when a rewritten call should be forwarded in
// place of the line, or (nil, false) when the line should be forwarded as is.
//
// pr reads the element a click or key press hits (by index, by snapshot ref,
// or the focused one) from the backend; a nil reader makes every such action
// need confirmation.
func interceptClientLine(cfg *config.File, opts ProxyOptions, line []byte, now func() time.Time, pr pageReader) ([]byte, bool) {
	m, ok := decodeEnvelope(line)
	if !ok {
		// Not one message: refused, never forwarded (see RunProxy).
		return rpcError(nil, -32600, "Aeon Next accepts one JSON-RPC message per line"), true
	}
	// Only requests (with an id) for tools/call are gated; notifications and other
	// methods pass through so the handshake and listing are untouched.
	if m.Method != "tools/call" || len(m.ID) == 0 {
		return nil, false
	}
	var p struct {
		Name      string
		Arguments json.RawMessage
	}
	if p.Name, p.Arguments, ok = decodeCallParams(m.Params); !ok {
		return toolError(m.ID, "Aeon Next blocked this call: its params could not be read"), true
	}

	if !opts.allowsTool(p.Name) {
		opts.logAction(cfg.WorkspaceDir, toolVerb(p.Name), "", Decision{Verdict: "deny"}, now())
		return toolError(m.ID, "Aeon Next blocked this action ("+p.Name+"): the tool is not in this skill's declared tools"), true
	}
	if opts.latch.engaged(cfg.WorkspaceDir) {
		opts.logAction(cfg.WorkspaceDir, toolVerb(p.Name), "", Decision{Verdict: "deny", Reason: "emergency stop engaged"}, now())
		return toolError(m.ID, "Aeon Next blocked this action ("+p.Name+"): emergency stop engaged"), true
	}
	dec, action, target := decideToolCall(cfg.ComputerUse, cfg.WorkspaceDir, p.Name, p.Arguments, pr)
	verdict := dec.Verdict
	if verdict == "confirm" {
		switch {
		case opts.Interactive && promptOperator(action, target):
			verdict = "allow"
			dec.Reason = "operator allowed at the terminal"
		case !opts.Interactive && opts.ConfirmDir != "":
			req := ConfirmRequest{Action: action, Tool: p.Name, Target: target, Detail: string(p.Arguments)}
			ok, why := AwaitConfirm(context.Background(), opts.ConfirmDir, opts.Key, req, opts.ConfirmTimeout)
			verdict, dec.Reason = "deny", why
			if ok {
				verdict = "allow"
			}
		default:
			verdict = "deny"
			dec.Reason = action + " requires confirmation and no operator is attached"
		}
	}
	opts.logAction(cfg.WorkspaceDir, action, target, Decision{Verdict: verdict, Reason: dec.Reason}, now())
	if verdict == "allow" {
		// An allowed call is forwarded as is, except that an allowed_domains
		// argument is pinned to the configured allowlist first.
		if clamped, changed := ClampArgs(cfg.ComputerUse, p.Arguments); changed {
			if line, ok := withArguments(line, clamped); ok {
				return line, false
			}
		}
		return nil, false
	}
	reason := dec.Reason
	if reason == "" {
		reason = "not permitted by the computer-use policy"
	}
	return toolError(m.ID, "Aeon Next blocked this action ("+action+"): "+reason), true
}

// decideToolCall maps one backend tool call to a policy verdict (see policy.go).
// The emergency stop blocks everything. Every URL the call carries must be
// http(s) on the allowlist, a page script must not navigate or send data, and a
// free-text instruction must not name an off-allowlist domain. A navigation must
// carry an allowed target. A call whose verb or instruction amounts to a
// confirm-set action (through its synonyms) needs confirmation. It returns the
// verdict plus the action verb and target used for the log.
//
// A click is always decided by what it hits (see click.go); instruction text on
// it can only add a confirm. A key press or typed text that presses Enter or
// Space is decided the same way, by the element it lands on (see submit.go).
// pr reads the element a click by index or by snapshot ref hits, or the focused
// one; a nil reader fails such an action closed (confirm), and a click at
// coordinates always needs confirmation.
func decideToolCall(cu config.ComputerUse, workspace, tool string, args json.RawMessage, pr pageReader) (Decision, string, string) {
	verb := toolVerb(tool)
	if Stopped(workspace) {
		return Decision{Verdict: "deny", Reason: "emergency stop engaged"}, verb, ""
	}
	var decoded any
	_ = json.Unmarshal(args, &decoded)
	var strs callStrings
	collectStrings(decoded, "", &strs)
	action := verb
	target := ""
	if isNavigation(tool) {
		action = "navigate"
		target = urlArg(args)
		if d := Decide(cu, "navigate", target); d.Verdict == "deny" {
			return d, action, target
		}
	}
	if d, bad, ok := checkArgs(cu, strs); !ok {
		if bad != "" {
			target = bad
		}
		return d, action, target
	}
	if target == "" && len(strs.urls) > 0 {
		target = strs.urls[0] // log where a non-navigation call points
	}
	if a := confirmMatch(cu, verb, strs.instructions); a != "" {
		return Decision{Verdict: "confirm", Reason: a + " requires confirmation before it runs"}, a, target
	}
	// Extra instruction text ("action", "task", ...) on a click must not stand in
	// for reading its target: it can add a confirm above, never skip this check.
	if isClick(verb) {
		return decideClick(cu, verb, args, pr)
	}
	if a, ok := decoded.(map[string]any); ok {
		if intent := keyIntent(verb, a); intent != "" {
			return decideKeySubmit(cu, verb, args, intent, pr)
		}
	}
	return Decision{Verdict: "allow"}, action, target
}

// isNavigation reports whether a backend tool name is a page navigation, across
// the browser-use and Browserbase naming conventions.
func isNavigation(tool string) bool {
	t := strings.ToLower(strings.TrimSpace(tool))
	return strings.Contains(t, "navigate") || strings.Contains(t, "goto") ||
		strings.Contains(t, "go_to") || strings.Contains(t, "open_url")
}

// toolVerb strips the common server prefixes so the confirm set matches on the
// bare verb ("browser_click" -> "click", "browserbase_type" -> "type").
func toolVerb(tool string) string {
	v := strings.ToLower(strings.TrimSpace(tool))
	v = strings.TrimPrefix(v, "mcp__")
	for _, p := range []string{"browser_", "browserbase_", "browsing_"} {
		v = strings.TrimPrefix(v, p)
	}
	return v
}

// urlArg pulls the navigation target from a tool call's arguments, tolerating the
// argument names different backends use.
func urlArg(args json.RawMessage) string {
	var a map[string]any
	if err := json.Unmarshal(args, &a); err != nil {
		return ""
	}
	for _, k := range []string{"url", "href", "link", "location", "uri"} {
		if v, ok := a[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// withArguments returns the tools/call line with params.arguments replaced.
func withArguments(line []byte, args json.RawMessage) ([]byte, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimSpace(line), &m) != nil {
		return nil, false
	}
	var params map[string]json.RawMessage
	if json.Unmarshal(m["params"], &params) != nil {
		return nil, false
	}
	params["arguments"] = args
	pb, err := json.Marshal(params)
	if err != nil {
		return nil, false
	}
	m["params"] = pb
	b, err := json.Marshal(m)
	if err != nil {
		return nil, false
	}
	return append(b, '\n'), true
}

// toolError renders a blocked call as an MCP tool error (see mcpproxy.ToolError).
func toolError(id json.RawMessage, msg string) []byte { return mcpproxy.ToolError(id, msg) }

// promptOperator asks the operator to allow a confirm-gated action on the
// controlling terminal (stdin is the protocol channel, so it cannot be used).
// It returns false when no terminal is available, keeping an unattended run
// fail-closed.
func promptOperator(action, target string) bool {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer tty.Close()
	where := target
	if where == "" {
		where = "the current page"
	}
	fmt.Fprintf(tty, "\n[Aeon Next] Allow computer-use action %q on %s? [y/N] ", action, where)
	return confirmReply(tty)
}

// confirmReply reads one line and reports whether it is an affirmative. Only an
// explicit yes allows; anything else (including a read error or EOF) denies, so a
// confirm defaults closed.
func confirmReply(r io.Reader) bool {
	line, _ := bufio.NewReader(r).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	default:
		return false
	}
}
