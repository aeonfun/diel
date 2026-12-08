package computeruse

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/mcpproxy"
)

// The argument checks cannot see where a click, a redirect or a script-free form
// submit takes the page. So after every allowed call the interceptor asks the
// backend where its tabs really are. A tab off the allowlist is reset to
// about:blank (other off-list tabs are closed) and the call's result is replaced
// with an error, so no content from the off-list page reaches the model. When
// every tab is fine, the real open pages are added to the result: browser-use's
// get_state keeps reporting the old URL after its own watchdog blanks a page, so
// without this the model is told the wrong page.

// backendLink sends the proxy's own requests to the backend and routes their
// replies (and the replies of calls being checked) away from the client.
type backendLink struct {
	mu     sync.Mutex // serializes writes to the backend
	write  func([]byte)
	routes sync.Map // raw JSON id -> chan []byte
	seq    atomic.Int64
	gone   <-chan struct{} // closed once the backend's output has ended
}

func (l *backendLink) send(b []byte) {
	l.mu.Lock()
	l.write(b)
	l.mu.Unlock()
}

// expect registers id so its reply is delivered to the returned channel instead
// of the client. It must be called before the request is written.
func (l *backendLink) expect(id json.RawMessage) chan []byte {
	ch := make(chan []byte, 1)
	l.routes.Store(string(bytes.TrimSpace(id)), ch)
	return ch
}

// route delivers a backend line to a waiting caller. It reports whether the
// line was taken (and so must not be forwarded to the client).
func (l *backendLink) route(line []byte) bool {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(bytes.TrimSpace(line), &m) != nil || len(m.ID) == 0 || m.Method != "" {
		return false
	}
	v, ok := l.routes.LoadAndDelete(string(bytes.TrimSpace(m.ID)))
	if !ok {
		return false
	}
	v.(chan []byte) <- line
	return true
}

// call runs one tools/call of the proxy's own and returns its text content.
func (l *backendLink) call(tool string, args map[string]any, timeout time.Duration) (string, error) {
	id := json.RawMessage(fmt.Sprintf(`"aeon-check-%d"`, l.seq.Add(1)))
	ch := l.expect(id)
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args}})
	l.send(append(b, '\n'))
	select {
	case line := <-ch:
		return resultText(line), nil
	case <-l.gone:
		l.routes.Delete(string(id))
		select {
		case line := <-ch: // routed just before the backend's output ended
			return resultText(line), nil
		default:
		}
		return "", fmt.Errorf("%s: the tool server exited", tool)
	case <-time.After(timeout):
		l.routes.Delete(string(id))
		return "", fmt.Errorf("%s: no answer within %s", tool, timeout)
	}
}

// resultText joins the text items of a tools/call reply.
func resultText(line []byte) string {
	var m struct {
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	_ = json.Unmarshal(bytes.TrimSpace(line), &m)
	var parts []string
	for _, c := range m.Result.Content {
		if c.Type == "text" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// tabInfo is one open page as the backend reports it.
type tabInfo struct {
	ID  string
	URL string
}

// pageLocator knows how to ask a backend for its open pages.
type pageLocator struct {
	listTool  string         // e.g. browser_list_tabs (browser-use)
	listArgs  map[string]any // e.g. {"action":"list"} for Playwright's browser_tabs
	navTool   string         // used to reset a tab to about:blank
	closeTool string         // closes an extra off-list tab by id
}

// locatorFor picks the backend's page-listing, navigate and close-tab tools from
// its catalog. It returns nil when the backend lists no pages.
func locatorFor(c *mcpproxy.Catalog) *pageLocator {
	if c == nil {
		return nil
	}
	loc := &pageLocator{}
	for _, name := range c.ToolNames() {
		n := strings.ToLower(name)
		switch {
		case strings.HasSuffix(n, "list_tabs"):
			loc.listTool, loc.listArgs = name, map[string]any{}
		case strings.HasSuffix(n, "browser_tabs") && loc.listTool == "":
			loc.listTool, loc.listArgs = name, map[string]any{"action": "list"}
		case strings.HasSuffix(n, "close_tab"):
			loc.closeTool = name
		case isNavigation(n) && loc.navTool == "":
			loc.navTool = name
		}
	}
	if loc.listTool == "" {
		return nil
	}
	return loc
}

var pageURLLine = regexp.MustCompile(`(?im)^\s*[-*]?\s*(?:page )?url:\s*(\S+)`)

// parseTabs reads open pages from a list-tabs reply: a JSON array of objects
// with url (and tab_id/id), or text lines carrying URLs.
func parseTabs(text string) []tabInfo {
	var arr []map[string]any
	if json.Unmarshal([]byte(strings.TrimSpace(text)), &arr) == nil {
		var out []tabInfo
		for _, t := range arr {
			u, _ := t["url"].(string)
			id, _ := t["tab_id"].(string)
			if id == "" {
				id, _ = t["id"].(string)
			}
			out = append(out, tabInfo{ID: id, URL: u})
		}
		return out
	}
	var out []tabInfo
	for _, u := range schemeURL.FindAllString(text, -1) {
		out = append(out, tabInfo{URL: strings.TrimRight(u, ".,;")})
	}
	if strings.Contains(text, "about:blank") {
		out = append(out, tabInfo{URL: "about:blank"})
	}
	return out
}

// reportedURLs reads the page URL a call's own reply states, for a backend with
// no page-listing tool: a top-level JSON "url" or "Page URL:" lines. Links on
// the page are not counted.
func reportedURLs(text string) []tabInfo {
	var obj map[string]any
	if json.Unmarshal([]byte(strings.TrimSpace(text)), &obj) == nil {
		if u, ok := obj["url"].(string); ok && u != "" {
			return []tabInfo{{URL: u}}
		}
		return nil
	}
	var out []tabInfo
	for _, m := range pageURLLine.FindAllStringSubmatch(text, -1) {
		out = append(out, tabInfo{URL: m[1]})
	}
	return out
}

// offAllowlist reports whether an open page is somewhere the run may not be.
// Browser-internal pages (about:, chrome:) are neutral; file: and any other
// scheme besides http(s) count as off the allowlist.
func offAllowlist(u string, allow []string) bool {
	t := strings.ToLower(strings.TrimSpace(u))
	switch {
	case t == "":
		return false
	case strings.HasPrefix(t, "about:"), strings.HasPrefix(t, "chrome:"), strings.HasPrefix(t, "chrome-error:"), strings.HasPrefix(t, "devtools:"):
		return false
	case strings.HasPrefix(t, "http://"), strings.HasPrefix(t, "https://"):
		return !domainAllowed(hostOf(t), allow)
	default:
		return true
	}
}

// skipPostCheck lists the calls that cannot move a page or report one, so they
// are not checked again. A tab listing (list_tabs, Playwright's tabs) is
// checked: its reply names every open tab's url and title.
func skipPostCheck(verb string) bool {
	for _, s := range []string{"list_sessions", "close_session", "close_all", "close_tab", "close", "end"} {
		if verb == s {
			return true
		}
	}
	return false
}

// postCheck is run on an allowed call's reply before it goes to the client. It
// returns the reply to send. onBlock logs each withheld reply with the page it
// landed on (empty when unknown) and the reason.
func postCheck(cu config.ComputerUse, link *backendLink, loc *pageLocator, verb string, reply []byte, onBlock func(url, why string)) []byte {
	const step = 15 * time.Second
	var tabs []tabInfo
	if loc != nil {
		text, err := link.call(loc.listTool, loc.listArgs, step)
		if err != nil {
			// Where the call left the browser is unknown, so it fails closed like
			// an off-list landing: try to reset the page, and withhold the reply
			// (it may carry an off-list page's content).
			onBlock("", "open pages could not be checked ("+err.Error()+"); reply withheld, page reset to about:blank")
			if loc.navTool != "" {
				_, _ = link.call(loc.navTool, map[string]any{"url": "about:blank"}, step)
			}
			return errorReply(reply, fmt.Sprintf("Aeon Next withheld the result of this action (%s): the browser's open pages could not be checked (%v), so its content was withheld and the page reset to about:blank. Navigate again to an allowed page: %s.",
				verb, err, strings.Join(cu.AllowDomains, ", ")))
		}
		tabs = parseTabs(text)
	} else {
		tabs = reportedURLs(resultText(reply))
	}
	var bad []tabInfo
	var urls []string
	for _, t := range tabs {
		urls = append(urls, t.URL)
		if offAllowlist(t.URL, cu.AllowDomains) {
			bad = append(bad, t)
		}
	}
	if len(bad) == 0 {
		// A clean tab listing already names the open pages.
		if loc == nil || len(urls) == 0 || tabListVerb(verb) {
			return reply
		}
		note := "Aeon Next: open pages now: " + strings.Join(urls, ", ") + "."
		if verb != "navigate" && strings.Contains(strings.Join(urls, " "), "about:blank") {
			note += " A page showing about:blank after this action was most likely blocked by the browser as off the allowlist; other page-state tools may still show its old URL."
		}
		return appendNote(reply, note)
	}
	// Off the allowlist: reset the page, close every off-list tab, and do not
	// pass the reply (it may carry that page's content, url or title) to the
	// model. The action log keeps the full url; the model is told the host only,
	// since an off-list url's path is text the off-list site chose.
	for _, t := range bad {
		onBlock(t.URL, "landed off the allowlist; page reset to about:blank")
	}
	open := clearOffList(cu, link, loc)
	if tabListVerb(verb) {
		msg := fmt.Sprintf("Aeon Next closed or reset %d tab(s) that were off the allowlist (on %s) and withheld their urls and titles.", len(bad), offListHosts(bad))
		if len(open) > 0 {
			msg += " Open pages now: " + strings.Join(open, ", ") + "."
		}
		return textReply(reply, msg)
	}
	return errorReply(reply, fmt.Sprintf("Aeon Next blocked this action (%s): it took the browser off the allowlist to %s. The page was reset to about:blank and its content withheld. Stay on: %s.",
		verb, offListHosts(bad), strings.Join(cu.AllowDomains, ", ")))
}

// tabListVerb reports whether a verb is a tab listing.
func tabListVerb(verb string) bool {
	return verb == "list_tabs" || verb == "tabs"
}

// clearOffList resets the current page to about:blank and closes every tab
// that is off the allowlist, in this one pass. The page is reset first (it may
// be one of the off-list tabs, and a backend may not close its last tab); then
// the tabs are listed again and each off-list one is closed, up to three
// rounds, so a tab the action opened in the background (a target=_blank link,
// a window.open) is closed now rather than lingering into the next call. It
// returns the pages left open, all on the allowlist.
func clearOffList(cu config.ComputerUse, link *backendLink, loc *pageLocator) []string {
	const step = 15 * time.Second
	if loc == nil || loc.navTool == "" {
		return nil
	}
	_, _ = link.call(loc.navTool, map[string]any{"url": "about:blank"}, step)
	var open []string
	for round := 0; round < 3; round++ {
		text, err := link.call(loc.listTool, loc.listArgs, step)
		if err != nil {
			return open
		}
		open = open[:0]
		left := 0
		for _, t := range parseTabs(text) {
			if !offAllowlist(t.URL, cu.AllowDomains) {
				open = append(open, t.URL)
				continue
			}
			left++
			if t.ID != "" && loc.closeTool != "" {
				_, _ = link.call(loc.closeTool, map[string]any{"tab_id": t.ID}, step)
			}
		}
		if left == 0 || loc.closeTool == "" {
			break
		}
	}
	return open
}

// offListHosts names the hosts of off-list pages, without their paths.
func offListHosts(tabs []tabInfo) string {
	seen := map[string]bool{}
	var out []string
	for _, t := range tabs {
		h := hostOf(t.URL)
		if h == "" {
			h = "a non-http page"
		}
		if !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return strings.Join(out, ", ")
}

// appendNote adds a text item to a tools/call reply's content.
func appendNote(reply []byte, note string) []byte {
	var m map[string]any
	if json.Unmarshal(bytes.TrimSpace(reply), &m) != nil {
		return reply
	}
	res, ok := m["result"].(map[string]any)
	if !ok {
		return reply
	}
	content, _ := res["content"].([]any)
	res["content"] = append(content, map[string]any{"type": "text", "text": note})
	b, err := json.Marshal(m)
	if err != nil {
		return reply
	}
	return append(b, '\n')
}

// textReply replaces a tools/call reply's result with one text item, keeping
// its id.
func textReply(reply []byte, text string) []byte {
	var m struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(bytes.TrimSpace(reply), &m)
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID,
		"result": map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}})
	if err != nil {
		return toolError(m.ID, text)
	}
	return append(b, '\n')
}

// errorReply replaces a tools/call reply's result with a tool error, keeping its id.
func errorReply(reply []byte, msg string) []byte {
	var m struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(bytes.TrimSpace(reply), &m)
	return toolError(m.ID, msg)
}
