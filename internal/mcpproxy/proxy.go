package mcpproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
)

// RunProxy is the plain proxy the runner puts in front of a tool server that has
// no capability to enforce. It exists for discovery alone: omp's headless -p mode
// snapshots a server's tool list about 250ms after spawning it, so a server that
// starts slower is missing from the only prompt the run gets - and when the skill
// declares that server's tools, omp rejects the --tools list and the run never
// starts. The runner probes the backend first (Probe) and hands the result over,
// so this answers omp's initialize and tools/list from the catalog at once while
// the real backend warms in the background. Everything else is forwarded
// verbatim, and a message that must reach the backend waits for it, except
// that a tools/call is checked against the skill's declared tools first:
// omp's --tools list does not bound MCP tools (its xd:// device route reaches
// any tool of a mounted server), so the per-tool allowlist holds here.
//
// A computer-use server runs behind computeruse.RunProxy instead: same discovery,
// plus the policy, the confirm and the action log.

// Options configures one proxy run.
type Options struct {
	In  io.Reader // messages from omp (the client)
	Out io.Writer // messages to omp (the client)
	// Catalog, when set, is the backend's probed handshake and tool list. Without
	// one the proxy warms the backend first and answers initialize from that, so
	// a run still works, slowly, if the probe was skipped.
	Catalog *Catalog
	// Server is the name omp mounts this server under, and AllowTools the
	// mounted tool names (mcp__<server>_<tool>) the skill declared. When
	// AllowTools is non-empty only those tools are listed and callable.
	Server     string
	AllowTools []string
}

// allows reports whether a raw backend tool name is on the per-tool allowlist.
// An empty allowlist allows every tool (the skill declared the whole server).
func (o Options) allows(raw string) bool {
	if len(o.AllowTools) == 0 {
		return true
	}
	mount := MountName(o.Server, raw)
	for _, a := range o.AllowTools {
		if a == mount {
			return true
		}
	}
	return false
}

// RunProxy mediates between omp (on opts.In/opts.Out) and the backend MCP server
// spawned as realCmd with realArgs. Once the backend has exited, every request
// is answered with an error. When the client closes the stream the proxy shuts
// the backend down (Backend.Shutdown) and returns, so neither outlives omp.
// When ctx ends first, the backend is killed and RunProxy returns ctx's error
// without waiting for the client.
func RunProxy(ctx context.Context, opts Options, realCmd string, realArgs []string) error {
	backend, err := StartBackend(realCmd, realArgs)
	if err != nil {
		return err
	}
	defer context.AfterFunc(ctx, backend.Kill)()
	toServer := backend.Stdin

	// Serialize every write to the client: the server->client pump and an answer
	// from the catalog both target opts.Out, and interleaving them would corrupt
	// a frame.
	var outMu sync.Mutex
	writeOut := func(b []byte) {
		outMu.Lock()
		_, _ = opts.Out.Write(b)
		outMu.Unlock()
	}

	// Requests forwarded to the backend and not yet answered. Once the backend is
	// gone each of them, and every request after, gets an error reply at once
	// instead of waiting out omp's request timeout.
	var pendMu sync.Mutex
	pending := map[string]json.RawMessage{}
	gone := false

	serverReader := bufio.NewReader(backend.Stdout)
	// server -> client: forward each newline-delimited message untouched. Read by
	// line (not io.Copy) so a write is one whole frame under the lock; ReadBytes
	// grows for large payloads.
	done := make(chan struct{})
	pump := func() {
		defer close(done)
		for {
			line, rerr := serverReader.ReadBytes('\n')
			if len(line) > 0 {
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
			writeOut(BackendGone(id))
		}
	}

	var cachedInit json.RawMessage
	ready := make(chan struct{})
	if opts.Catalog != nil {
		cachedInit = opts.Catalog.Init
		go func() {
			WarmBackend(toServer, serverReader)
			close(ready)
			pump()
		}()
	} else {
		cachedInit = WarmBackend(toServer, serverReader)
		close(ready)
		go pump()
	}
	// The backend is mid-handshake until ready: a message sent before that is
	// answered while the warm is still reading for its own reply, and is lost.
	toBackend := func(b []byte, id json.RawMessage) {
		<-ready
		if len(id) > 0 {
			pendMu.Lock()
			if gone {
				pendMu.Unlock()
				writeOut(BackendGone(id))
				return
			}
			pending[string(bytes.TrimSpace(id))] = id
			pendMu.Unlock()
		}
		_, _ = toServer.Write(b)
	}

	// client -> server: answer initialize (and, with a catalog, tools/list) from
	// the catalog, swallow the paired initialized notification (the backend
	// already got the proxy's), and forward everything else.
	clientGone := make(chan struct{})
	go func() {
		defer close(clientGone)
		clientLoop(opts, writeOut, toBackend, cachedInit)
	}()
	select {
	case <-clientGone:
	case <-ctx.Done():
	}
	err = backend.Shutdown(done)
	<-ready
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// clientLoop reads the client's messages until its stream ends.
func clientLoop(opts Options, writeOut func([]byte), toBackend func([]byte, json.RawMessage), cachedInit json.RawMessage) {
	cr := bufio.NewReader(opts.In)
	for {
		line, rerr := cr.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			env, ok := DecodeEnvelope(line)
			switch {
			case !ok:
				// A batch or a line that is not one JSON object is never forwarded:
				// the backend could read a tools/call in it the allowlist never saw.
				writeOut(RPCError(nil, -32600, "Aeon Next accepts one JSON-RPC message per line; batches and unparseable messages are refused"))
			case env.Method == "tools/call":
				if len(env.ID) == 0 {
					break // a tools/call notification is dropped, never run unanswered
				}
				name, _, ok := DecodeCallParams(env.Params)
				if !ok {
					writeOut(ToolError(env.ID, "Aeon Next blocked this call: its params could not be read"))
					break
				}
				if !opts.allows(name) {
					writeOut(ToolError(env.ID, "Aeon Next blocked this call ("+name+"): the tool is not in this skill's declared tools"))
					break
				}
				toBackend(line, env.ID)
			case cachedInit != nil && env.Method == "initialize" && len(env.ID) > 0:
				writeOut(result(env.ID, cachedInit))
			case cachedInit != nil && strings.HasPrefix(env.Method, "notifications/initialized"):
				// swallow: the backend was already told it is initialized
			case opts.Catalog != nil && env.Method == "tools/list" && len(env.ID) > 0:
				writeOut(result(env.ID, opts.Catalog.listResult(opts.allows)))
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
}

// listResult renders the catalog's tools that allow permits as a tools/list
// result.
func (c *Catalog) listResult(allow func(string) bool) json.RawMessage {
	tools := []json.RawMessage{}
	for _, t := range c.Tools {
		var v struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(t, &v) == nil && allow(v.Name) {
			tools = append(tools, t)
		}
	}
	b, err := json.Marshal(map[string]any{"tools": tools})
	if err != nil {
		return json.RawMessage(`{"tools":[]}`)
	}
	return b
}

// result renders a JSON-RPC response carrying res for the client's request id.
func result(id, res json.RawMessage) []byte {
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": res})
	if err != nil {
		return []byte("\n")
	}
	return append(b, '\n')
}

// BackendGone renders the error reply for a request the backend can no longer
// answer because it exited. The computer-use interceptor sends the same one.
func BackendGone(id json.RawMessage) []byte {
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": -32000, "message": "the tool server exited"}})
	if err != nil {
		return []byte("\n")
	}
	return append(b, '\n')
}

// WarmBackend runs the MCP initialize handshake against the backend and returns
// its initialize result, or nil if the backend did not answer as expected (the
// proxy then forwards initialize live). An error reply ends the warm at once:
// waiting on for a result that will not come would hold every call forever.
// The computer-use interceptor warms its backend with it too.
func WarmBackend(toServer io.Writer, serverReader *bufio.Reader) json.RawMessage {
	const id = `"aeon-proxy-init"`
	req := `{"jsonrpc":"2.0","id":` + id + `,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"aeon-proxy","version":"1"}}}` + "\n"
	if _, err := toServer.Write([]byte(req)); err != nil {
		return nil
	}
	for {
		line, err := serverReader.ReadBytes('\n')
		if len(line) > 0 {
			var m struct {
				ID     json.RawMessage `json:"id"`
				Result json.RawMessage `json:"result"`
			}
			if json.Unmarshal(bytes.TrimSpace(line), &m) == nil && strings.TrimSpace(string(m.ID)) == id {
				if len(m.Result) == 0 {
					return nil
				}
				_, _ = toServer.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"))
				return m.Result
			}
		}
		if err != nil {
			return nil
		}
	}
}
