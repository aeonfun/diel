package computeruse

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/mcpproxy"
)

// A click names its target by position, not by meaning: browser-use's
// browser_click takes an element index (from browser_get_state) or viewport
// coordinates, so the call itself carries no word the confirm set can match. A
// click on a rendered Submit button would otherwise pass as a plain "click". So
// a click without descriptive text is read before it is allowed:
//
//   - by index: the interceptor asks the backend for the page state and matches
//     the confirm set against that element's text, placeholder and link;
//   - by snapshot ref (Playwright's browser_click {element, ref}): the
//     interceptor reads the ref from the backend's own browser_snapshot. The
//     "element" description is the model's own words for its target, so it can
//     add a confirm but never stands in for the real element;
//   - by coordinates: no backend tool maps a point to an element, so the click
//     always needs confirmation;
//   - an element that cannot be read (no state tool, a failed or unparseable
//     state call, an unknown index or ref, an element with no label, or only a
//     description) needs confirmation too. The click fails closed.

// clickLabelKeys are argument names that describe a click's target in words
// (Playwright's browser_click carries a human-readable "element").
var clickLabelKeys = []string{"element"}

// element is what the page says about the element an action hits.
type element struct {
	Label string // tag or role, text, placeholder and link, for the confirm set
	Role  string // lower-case tag (browser-use) or ARIA role (Playwright)
	Href  string // the link it follows, resolved against the page url when relative
	// Nav is true for a link or image-map area with a real http(s) destination
	// (see navigates): following it is a navigation the allowlist check covers.
	Nav bool
}

// elementResolver reads the element a click by index would hit. ok is false
// when the element cannot be read or has no label.
type elementResolver func(index int) (element, bool)

// refResolver reads the element a click by snapshot ref would hit, the same way.
type refResolver func(ref string) (element, bool)

// focusResolver reads the element that has keyboard focus, the target of a key
// press that names none.
type focusResolver func() (element, bool)

// pageReader bundles the ways the interceptor can read the page before it
// decides an action. A nil reader leaves that kind of target unread, and the
// action then needs confirmation.
type pageReader struct {
	index elementResolver
	ref   refResolver
	focus focusResolver
}

// isClick reports whether a bare tool verb is a click (click, double_click,
// dblclick, right_click).
func isClick(verb string) bool {
	return strings.Contains(verb, "click")
}

// decideClick decides a click by the element it hits.
func decideClick(cu config.ComputerUse, verb string, args json.RawMessage, pr pageReader) (Decision, string, string) {
	var a map[string]any
	_ = json.Unmarshal(args, &a)
	// The model's description of its target can only add a confirm.
	var described []string
	for _, k := range clickLabelKeys {
		if s, ok := a[k].(string); ok && strings.TrimSpace(s) != "" {
			described = append(described, s)
		}
	}
	if len(described) > 0 {
		if act := confirmMatch(cu, verb, described); act != "" {
			return confirmed(act, strings.Join(described, " "), act+" requires confirmation before it runs")
		}
	}
	if el, where, read, named := targetElement(a, pr); named {
		if !read {
			return confirmed(verb, where, where+" could not be read from the page, so the click needs confirmation")
		}
		return onElement(cu, verb, where, el)
	}
	if len(described) > 0 {
		return confirmed(verb, strings.Join(described, " "),
			"the click names its target only by the model's own description, which cannot be checked against the page, so it needs confirmation")
	}
	if x, okx := a["coordinate_x"]; okx {
		y := a["coordinate_y"]
		return confirmed(verb, fmt.Sprintf("coordinates %v,%v", x, y),
			"a click at page coordinates cannot be matched to an element, so it needs confirmation")
	}
	return confirmed(verb, "", "the click names no element that can be read, so it needs confirmation")
}

// confirmed is a confirm verdict for action on where.
func confirmed(action, where, why string) (Decision, string, string) {
	return Decision{Verdict: "confirm", Reason: why}, action, where
}

// targetElement reads the element an action names by index or snapshot ref.
// named is false when the action names neither; read is false when it names
// one that could not be read (no reader for it, a failed call, an unknown
// index or ref). where describes the target for the log.
func targetElement(a map[string]any, pr pageReader) (el element, where string, read, named bool) {
	if idx, ok := intArg(a["index"]); ok {
		where = fmt.Sprintf("element %d", idx)
		if pr.index == nil {
			return element{}, where, false, true
		}
		el, read = pr.index(idx)
	} else if ref, ok := a["ref"].(string); ok && strings.TrimSpace(ref) != "" {
		where = "ref " + strings.TrimSpace(ref)
		if pr.ref == nil {
			return element{}, where, false, true
		}
		el, read = pr.ref(ref)
	} else {
		return element{}, "", false, false
	}
	if read {
		where += " " + el.Label
	}
	return el, where, read, true
}

// onElement decides an action that activates el (a click, or Enter or Space on
// it). A link off the allowlist is denied before the browser follows it, so the
// off-list request never leaves; otherwise the confirm set is matched against
// what the element says.
func onElement(cu config.ComputerUse, verb, where string, el element) (Decision, string, string) {
	if why := hrefBlocked(el.Href, cu.AllowDomains); why != "" {
		return Decision{Verdict: "deny", Reason: "the element links to " + el.Href + ", which " + why}, verb, where
	}
	label := []string{el.Label}
	act := synonymMatch(cu, verb, label)
	if act == "" && !el.Nav {
		act = transactionalFailSafe(cu, verb, label)
	}
	if act != "" {
		return confirmed(act, where, act+" requires confirmation before it runs")
	}
	return Decision{Verdict: "allow"}, verb, where
}

// navigates reports whether an element with this tag or role and raw href is a
// real navigation: a link or image-map area whose href leads to an http(s) page
// (relative paths included) other than the one it is on. An empty href, a bare
// fragment, a script link or any other scheme navigates nowhere a check could
// see, so such an anchor is treated as the button it acts as.
func navigates(role, page, href string) bool {
	switch role {
	case "a", "link", "area":
	default:
		return false
	}
	h := browserHref(href)
	if h == "" || strings.HasPrefix(h, "#") {
		return false
	}
	u, err := url.Parse(h)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "", "http", "https":
	default:
		return false
	}
	if u.Scheme == "" && u.Host == "" && u.Path == "" && u.RawQuery == "" {
		return false
	}
	if base, err := url.Parse(strings.TrimSpace(page)); err == nil && base.Host != "" {
		to := base.ResolveReference(u)
		to.Fragment, to.RawFragment = "", ""
		base.Fragment, base.RawFragment = "", ""
		if to.String() == base.String() {
			return false // the same page, only a fragment apart
		}
	}
	return true
}

// intArg reads a JSON number (or numeric string) that is a whole number.
func intArg(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		if n == math.Trunc(n) && !math.IsInf(n, 0) && n >= math.MinInt32 && n <= math.MaxInt32 {
			return int(n), true
		}
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
			return i, true
		}
	}
	return 0, false
}

// stateToolFor picks the backend's page-state tool (browser-use's
// browser_get_state) from its catalog, or "" when it has none.
func stateToolFor(c *mcpproxy.Catalog) string {
	if c == nil {
		return ""
	}
	for _, name := range c.ToolNames() {
		if strings.HasSuffix(strings.ToLower(name), "get_state") {
			return name
		}
	}
	return ""
}

// stateElement finds element index in a browser_get_state reply and renders
// what it says: its tag, text, placeholder and link. ok is false when the reply
// cannot be parsed, the index is not on the page, or the element has no text,
// placeholder or link to read.
func stateElement(state string, index int) (element, bool) {
	var s struct {
		URL      string `json:"url"`
		Elements []struct {
			Index       any    `json:"index"`
			Tag         string `json:"tag"`
			Text        string `json:"text"`
			Placeholder string `json:"placeholder"`
			Href        string `json:"href"`
		} `json:"interactive_elements"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(state)), &s) != nil {
		return element{}, false
	}
	for _, e := range s.Elements {
		if i, ok := intArg(e.Index); !ok || i != index {
			continue
		}
		var parts []string
		for _, p := range []string{e.Text, e.Placeholder, e.Href} {
			if p = strings.Join(strings.Fields(p), " "); p != "" {
				parts = append(parts, strconv.Quote(p))
			}
		}
		if len(parts) == 0 {
			return element{}, false
		}
		tag := strings.ToLower(strings.TrimSpace(e.Tag))
		if tag != "" {
			parts = append([]string{tag}, parts...)
		}
		return element{Label: strings.Join(parts, " "), Role: tag, Href: resolveHref(s.URL, e.Href), Nav: navigates(tag, s.URL, e.Href)}, true
	}
	return element{}, false
}

// snapshotToolFor picks the backend's accessibility-snapshot tool (Playwright's
// browser_snapshot) from its catalog, or "" when it has none.
func snapshotToolFor(c *mcpproxy.Catalog) string {
	if c == nil {
		return ""
	}
	for _, name := range c.ToolNames() {
		if strings.HasSuffix(strings.ToLower(name), "browser_snapshot") {
			return name
		}
	}
	return ""
}

// snapshotAttr matches the bracketed attributes Playwright adds to a snapshot
// line ([ref=e12], [cursor=pointer], [level=1]), which are not the element's text.
var snapshotAttr = regexp.MustCompile(`\[(?:ref|cursor|level|active|checked|disabled|expanded|pressed|selected)(?:=[^\]]*)?\]`)

// snapshotElement finds ref in a browser_snapshot reply and renders what that
// element says: its own line (role, name, text) and the lines nested under it
// (a button's inner text, a link's url). ok is false when the ref is not in the
// snapshot, when more than one line carries it (page text can contain a fake
// "[ref=...]"), or when the element has nothing to read beyond its role.
func snapshotElement(snapshot, ref string) (element, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.ContainsAny(ref, "[] \t\n") {
		return element{}, false
	}
	return snapshotLine(snapshot, "[ref="+ref+"]")
}

// focusedElement finds the element a Playwright snapshot marks [active], the
// one with keyboard focus, the same way. ok is false when no line or more than
// one carries the mark.
func focusedElement(snapshot string) (element, bool) {
	return snapshotLine(snapshot, "[active]")
}

// snapshotLine reads the one snapshot element whose line carries marker.
func snapshotLine(snapshot, marker string) (element, bool) {
	lines := strings.Split(snapshot, "\n")
	at := -1
	for i, l := range lines {
		if strings.Contains(l, marker) {
			if at >= 0 {
				return element{}, false
			}
			at = i
		}
	}
	if at < 0 {
		return element{}, false
	}
	indent := func(l string) int { return len(l) - len(strings.TrimLeft(l, " ")) }
	parts := []string{snapshotText(lines[at])}
	for _, l := range lines[at+1:] {
		if strings.TrimSpace(l) == "" || indent(l) <= indent(lines[at]) {
			break
		}
		parts = append(parts, snapshotText(l))
	}
	label := strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
	if len(strings.Fields(label)) < 2 {
		return element{}, false
	}
	role, _, _ := strings.Cut(parts[0], " ")
	el := element{Label: label, Role: strings.ToLower(strings.Trim(role, `:"`))}
	for _, p := range parts[1:] {
		if u, ok := strings.CutPrefix(p, "/url:"); ok {
			// The snapshot is YAML, so a value YAML would misread (a bare "#"
			// starts a comment) comes quoted: read the link inside the quotes.
			u = strings.TrimSpace(u)
			if uq, err := strconv.Unquote(u); err == nil && strings.HasPrefix(u, `"`) {
				u = uq
			}
			page := snapshotPageURL(snapshot)
			el.Href = resolveHref(page, u)
			el.Nav = navigates(el.Role, page, u)
			break
		}
	}
	return el, true
}

// snapshotPageURL reads the "Page URL:" line Playwright puts above a snapshot.
func snapshotPageURL(snapshot string) string {
	if m := pageURLLine.FindStringSubmatch(snapshot); m != nil {
		return m[1]
	}
	return ""
}

// resolveHref resolves a link against the page it is on. A relative link on an
// allowed page stays on that host. A <base href> on the page could point
// relative links elsewhere; that click is still caught after it lands by the
// page check (postcheck.go), only not before.
func resolveHref(page, href string) string {
	href = browserHref(href)
	if href == "" {
		return ""
	}
	ref, err := url.Parse(href)
	if err != nil {
		return href
	}
	base, err := url.Parse(strings.TrimSpace(page))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return href
	}
	return base.ResolveReference(ref).String()
}

// hrefBlocked returns why following href is refused, or "". http(s) links (and
// protocol-relative ones) must be on the allowlist, like a navigation. A
// relative or fragment link stays on the page's own allowed host.
// javascript:void(0) placeholders do nothing; any other script link or other
// scheme (data:, file:, mailto:) is refused, as a navigation to it would be.
func hrefBlocked(href string, allow []string) string {
	h := browserHref(href)
	if h == "" || strings.HasPrefix(h, "#") {
		return ""
	}
	if strings.HasPrefix(h, "//") {
		h = "https:" + h
	}
	u, err := url.Parse(h)
	if err != nil {
		return "cannot be read as a url"
	}
	switch scheme := strings.ToLower(u.Scheme); scheme {
	case "":
		return ""
	case "http", "https":
		if host := strings.ToLower(u.Hostname()); host == "" || !domainAllowed(host, allow) {
			return "is not on the allowlist"
		}
		return ""
	case "about":
		if strings.EqualFold(h, "about:blank") {
			return ""
		}
	case "javascript":
		code := h[len("javascript:"):]
		if c, err := url.PathUnescape(code); err == nil {
			code = c
		}
		code = strings.ToLower(strings.Join(strings.Fields(code), ""))
		if code == "" || code == ";" || code == "void(0)" || code == "void(0);" || code == "void0" {
			return ""
		}
		return "runs page script, which can navigate or send data off the page"
	}
	return "uses scheme " + strings.ToLower(u.Scheme) + ", which is not allowed"
}

// snapshotText is one snapshot line without its list marker and attributes.
func snapshotText(line string) string {
	t := strings.TrimPrefix(strings.TrimSpace(line), "- ")
	t = strings.Join(strings.Fields(snapshotAttr.ReplaceAllString(t, "")), " ")
	return strings.TrimSuffix(strings.ReplaceAll(t, " :", ":"), ":")
}

// browserHref reads an href the way a browser does (the WHATWG URL rules) before
// Go's parser sees it: tabs and newlines are dropped, and a backslash before
// the query is a slash, so /\evil.example/x is the protocol-relative link a
// browser follows, not a path on the page's own host.
func browserHref(href string) string {
	h := strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, strings.TrimSpace(href))
	end := len(h)
	if i := strings.IndexAny(h, "?#"); i >= 0 {
		end = i
	}
	return strings.ReplaceAll(h[:end], "\\", "/") + h[end:]
}
