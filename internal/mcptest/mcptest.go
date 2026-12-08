// Package mcptest is a minimal stdio MCP backend for tests. A test binary
// re-executes itself with AEON_FAKE_MCP set and calls Serve, which stands in
// for a real server: it waits AEON_FAKE_MCP_DELAY before reading its first
// message (a slow-starting backend), lists its tools, and answers a tools/call
// with "backend:<tool>". Mode "hang" never answers; mode "tabs" also tracks the
// page a call left open, for the post-call page check, and answers
// browser_get_state with a page of indexed elements; mode "initerr" answers
// initialize with an error; mode "crash" exits on its first tools/call; mode
// "linger" ignores the end of its stdin, the way a browser backend can, and
// starts two "sleep" children that hold its stdout, one in its own group and
// one in a session of its own (a browser it launched), writing its own pid and
// theirs to the file AEON_FAKE_MCP_PIDS names. When
// AEON_FAKE_MCP_CALLS names a file, every tools/call name is appended to it
// as it arrives, so a test can see what reached the backend and when. An
// "mcp-cfg-seen=<file>" argument writes the $GH_CONFIG_DIR it started with and
// whether that dir existed then.
package mcptest

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Args re-executes the calling test binary as the fake backend, configured by
// Env.
func Args() []string { return []string{"-test.run=^TestHelperMCPServer$"} }

// ArgsFor is Args with the mode and delay carried as arguments instead of
// environment, for a backend started with an environment the test does not
// control (the runner probes with the env omp hands its MCP servers).
func ArgsFor(mode, delay string) []string {
	args := append(Args(), "mcp-mode="+mode)
	if delay != "" {
		args = append(args, "mcp-delay="+delay)
	}
	return args
}

// argValue reads a "key=value" argument the test binary itself ignores.
func argValue(key string) string {
	for _, a := range os.Args[1:] {
		if strings.HasPrefix(a, key+"=") {
			return strings.TrimPrefix(a, key+"=")
		}
	}
	return ""
}

// Env is the environment that turns that re-execution into mode, starting after
// delay (a Go duration, or empty for none).
func Env(mode, delay string) []string {
	return append(os.Environ(), "AEON_FAKE_MCP="+mode, "AEON_FAKE_MCP_DELAY="+delay)
}

// Strict reports whether this backend rejects a request that arrives before the
// initialized notification, the way a spec-following server does. Set it with a
// "mcp-strict=1" argument.
func strictMode() bool {
	return argValue("mcp-strict") == "1" || os.Getenv("AEON_FAKE_MCP_STRICT") == "1"
}

// StrictArgs is ArgsFor plus that rejection.
func StrictArgs(mode, delay string) []string {
	return append(ArgsFor(mode, delay), "mcp-strict=1")
}

// Serve runs the fake backend when AEON_FAKE_MCP is set, and returns at once
// when it is not (the ordinary test run).
func Serve() {
	mode := os.Getenv("AEON_FAKE_MCP")
	if mode == "" {
		mode = argValue("mcp-mode")
	}
	if mode == "" {
		return
	}
	if f := argValue("mcp-cfg-seen"); f != "" {
		dir, state := os.Getenv("GH_CONFIG_DIR"), "missing"
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			state = "exists"
		}
		_ = os.WriteFile(f, []byte(dir+"\n"+state+"\n"), 0o644)
	}
	delay := os.Getenv("AEON_FAKE_MCP_DELAY")
	if delay == "" {
		delay = argValue("mcp-delay")
	}
	if d, err := time.ParseDuration(delay); err == nil {
		time.Sleep(d)
	}
	if mode == "late-stderr" {
		_ = os.Stdout.Close()
		time.Sleep(100 * time.Millisecond)
		_, _ = os.Stderr.WriteString("late backend diagnostic\n")
		return
	}
	if mode == "hang" {
		time.Sleep(time.Hour)
	}
	if mode == "linger" {
		pids := []string{strconv.Itoa(os.Getpid())}
		for _, own := range []bool{false, true} {
			c := exec.Command("sleep", "3600")
			c.Stdout = os.Stdout
			c.SysProcAttr = &syscall.SysProcAttr{Setsid: own}
			if c.Start() == nil {
				pids = append(pids, strconv.Itoa(c.Process.Pid))
			}
		}
		if f := os.Getenv("AEON_FAKE_MCP_PIDS"); f != "" {
			_ = os.WriteFile(f, []byte(strings.Join(pids, "\n")+"\n"), 0o644)
		}
	}
	cur := "about:blank" // the "tabs" mode's single tab
	strict, initialized := strictMode(), false
	in := bufio.NewReader(os.Stdin)
	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			if mode == "linger" {
				time.Sleep(time.Hour)
			}
			os.Exit(0)
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		if strings.HasPrefix(m.Method, "notifications/initialized") {
			initialized = true
		}
		if len(m.ID) == 0 {
			continue
		}
		if strict && !initialized && m.Method != "initialize" {
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID,
				"error": map[string]any{"code": -32002, "message": "received a request before initialization completed"}})
			os.Stdout.Write(append(b, '\n'))
			continue
		}
		if mode == "initerr" && m.Method == "initialize" {
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID,
				"error": map[string]any{"code": -32603, "message": "initialize failed"}})
			os.Stdout.Write(append(b, '\n'))
			continue
		}
		if f := os.Getenv("AEON_FAKE_MCP_CALLS"); f != "" && m.Method == "tools/call" {
			if fh, err := os.OpenFile(f, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
				_, _ = fh.WriteString(m.Params.Name + "\n")
				_ = fh.Close()
			}
		}
		if mode == "crash" && m.Method == "tools/call" {
			os.Exit(3)
		}
		var result any
		switch {
		case m.Method == "initialize":
			result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "fake", "version": "1"}}
		case m.Method == "tools/list" && mode == "tabs":
			var tools []map[string]any
			for _, n := range []string{"browser_navigate", "browser_click", "browser_get_state", "browser_list_tabs", "browser_close_tab"} {
				tools = append(tools, map[string]any{"name": n, "inputSchema": map[string]any{"type": "object"}})
			}
			result = map[string]any{"tools": tools}
		case m.Method == "tools/call" && mode == "tabs":
			text := "ok"
			switch m.Params.Name {
			case "browser_navigate":
				cur, _ = m.Params.Arguments["url"].(string)
				text = "Navigated to: " + cur
			case "browser_click":
				// index 1 follows an on-list link that redirects off the
				// allowlist; index 2 is a link the browser's own watchdog
				// blanked; index 3 links off the allowlist outright (the proxy
				// denies it before it gets here); any other click stays put.
				switch m.Params.Arguments["index"] {
				case float64(1):
					cur = "https://evil.test/landing"
					text = "Clicked. Page says: SECRET-OFFLIST-CONTENT"
				case float64(2):
					cur = "about:blank"
					text = "Clicked"
				case float64(3):
					cur = "https://evil.test/direct"
					text = "Clicked. Page says: SECRET-OFFLIST-CONTENT"
				default:
					text = "Clicked"
				}
			case "browser_get_state":
				// browser-use's shape: indexed elements with tag, text and link.
				b, _ := json.Marshal(map[string]any{"url": cur, "interactive_elements": []map[string]any{
					{"index": 1, "tag": "a", "text": "Read more", "href": "/out?to=evil.test"},
					{"index": 2, "tag": "a", "text": "Docs"},
					{"index": 3, "tag": "a", "text": "Offsite", "href": "https://evil.test/direct"},
					{"index": 7, "tag": "button", "text": "Submit report"},
					{"index": 8, "tag": "input", "text": ""},
				}})
				text = string(b)
			case "browser_list_tabs":
				b, _ := json.Marshal([]map[string]string{{"tab_id": "T1", "url": cur}})
				text = string(b)
			}
			result = map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
		case m.Method == "tools/list":
			result = map[string]any{"tools": []map[string]any{
				{"name": "browser_navigate", "inputSchema": map[string]any{"type": "object"}},
				{"name": "browser_evaluate", "inputSchema": map[string]any{"type": "object"}},
			}}
		case m.Method == "tools/call":
			result = map[string]any{"content": []map[string]any{{"type": "text", "text": "backend:" + m.Params.Name}}}
		default:
			result = map[string]any{}
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
		os.Stdout.Write(append(b, '\n'))
	}
}

// Survivors reads the pids a "linger" backend wrote to file and returns those
// still running after within, so a test can check a proxy left nothing behind.
// It kills each survivor before it returns, so a failing test does not leak
// them.
func Survivors(file string, within time.Duration) []int {
	raw, _ := os.ReadFile(file)
	var pids []int
	for _, f := range strings.Fields(string(raw)) {
		if pid, err := strconv.Atoi(f); err == nil && pid > 0 {
			pids = append(pids, pid)
		}
	}
	deadline := time.Now().Add(within)
	for {
		var alive []int
		for _, pid := range pids {
			if syscall.Kill(pid, 0) == nil {
				alive = append(alive, pid)
			}
		}
		if len(alive) == 0 || time.Now().After(deadline) {
			for _, pid := range alive {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
			return alive
		}
		time.Sleep(50 * time.Millisecond)
	}
}
