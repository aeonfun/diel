package computeruse

import (
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/aeonfun/aeon-next/internal/config"
)

// The per-call policy looks at what a tool call carries, not only at its name.
// Browser backends reach a page in many ways besides a tool called "navigate": a
// Playwright evaluate script, a new-tab tool with a url, a Stagehand act
// instruction ("go to evil.com"), browser-use's autonomous agent with its own
// allowed_domains. So every call is checked the same way:
//
//   - every URL in any argument must be http(s) on the allowlist;
//   - a script argument must not navigate, open windows or send data, and one
//     that touches navigation or network names, or hides what it touches
//     (computed property access, Reflect, eval), needs confirmation;
//   - a free-text instruction must not name an off-allowlist host, in any TLD,
//     as an IP or localhost with a port, or with a defanged dot ([.], "dot");
//   - an allowed_domains argument is pinned to the configured allowlist;
//   - a confirm-set action matches the tool verb or the instruction text through
//     its synonyms ("purchase" also covers buy, checkout, pay, order), and, since
//     that vocabulary can never be complete, an activating call on a control
//     whose label names an amount of money is confirmed as a fail-safe
//     (confirmMatch);
//   - a click is always matched on the element it hits (instruction text can
//     only add a confirm), and one that cannot be read (coordinates, an
//     unresolved ref) needs confirmation (click.go);
//   - a key press or typed text that presses Enter or Space is matched on the
//     element it lands on like a click, and Enter in a form field, whose form
//     cannot be read, needs confirmation (submit.go).
//
// This is argument-level, plus what the page says about the element a click or
// key press hits: a link the page shows going off the allowlist is denied
// before the click (click.go). A server redirect, a script-driven click
// handler, a <base href> or a script-free form submit can still move the page
// without any URL in the call; the post-call page check (postcheck.go) catches
// those on every backend, and the local backend's browser-level allowlist
// (ProvisionBrowserUse) catches them too. Neither stops that off-list request
// itself, or a subresource (an image, a script) an allowed page loads from
// another host, from leaving the browser.

// urlKeys are argument names that hold a navigation target even without a
// scheme ("example.com/x").
var urlKeys = []string{"url", "href", "link", "uri", "location", "target_url", "page_url", "website"}

// scriptKeys are argument names that hold code run in the page.
var scriptKeys = []string{"script", "code", "expression", "function", "js", "javascript"}

// instructionKeys are argument names that hold a free-text instruction for an
// AI-driven browser step (Stagehand act/observe/extract, a browser-use task).
var instructionKeys = []string{"instruction", "action", "task", "prompt", "goal"}

// confirmSynonyms maps each built-in confirm action to the words that mean it.
// A custom confirm action matches only itself. The lists are deliberately wide:
// a model that means to commit an irreversible action reaches for many verbs, so
// money movement (wire, transfer, withdraw, deposit, trade, swap), granting or
// revoking access (authorize, approve, grant, revoke), and destructive lifecycle
// verbs (deactivate, terminate, disable, wipe) all route to the nearest built-in
// action. Enumeration still cannot be exhaustive, which is what the fail-safe in
// confirmMatch is for; these lists only make the common cases cheap to catch. A
// word is matched whole (confirmMatch), so an inflection ("transfers") or a
// compound ("marketplace") does not match.
var confirmSynonyms = map[string][]string{
	"publish":  {"publish", "post", "tweet", "share", "release", "broadcast", "deploy"},
	"purchase": {"purchase", "buy", "checkout", "pay", "order", "subscribe", "wire", "transfer", "withdraw", "deposit", "trade", "swap", "charge", "invest", "bid", "donate"},
	"send":     {"send", "email", "message", "reply", "dm", "transmit"},
	"delete":   {"delete", "remove", "destroy", "erase", "revoke", "deactivate", "unsubscribe", "terminate", "disable", "wipe"},
	"submit":   {"submit", "confirm", "signup", "register", "apply", "authorize", "approve", "execute", "grant", "place", "enroll", "activate", "finalize", "ship"},
}

// commonTLDs are the endings a spelled-out dot ("example dot org") must be
// followed by to be read as a domain, so ordinary prose ("the red dot on the
// map") is left alone.
const commonTLDs = `com|org|net|io|ai|dev|app|co|xyz|gov|edu|info|me|us|uk|de|fr|ru|cn|jp|in|br|biz|site|online|tech|so|sh|gg|tv|ly|to|fm|cc|eu|ca|au|nl|ch|es|it|se|no|pl|page|link|top|click|live|news|zip|mov`

// fileExts are name endings that are far more often a file than a top-level
// domain, so "notes.txt" or "Node.js" in an instruction is not read as a host.
var fileExts = map[string]bool{
	"txt": true, "pdf": true, "js": true, "ts": true, "json": true, "html": true, "htm": true,
	"css": true, "png": true, "jpg": true, "jpeg": true, "gif": true, "svg": true, "webp": true,
	"csv": true, "xml": true, "yaml": true, "yml": true, "toml": true, "log": true, "gz": true,
	"tar": true, "exe": true, "docx": true, "xlsx": true, "pptx": true, "mp3": true, "mp4": true,
	"go": true, "java": true, "jsx": true, "tsx": true, "lock": true, "cfg": true, "ini": true,
}

var (
	schemeURL = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"'<>()\x60]+`)
	// textHost finds a host named in free text: dotted labels ending in any
	// alphabetic top-level domain (any script, so a homoglyph "exаmple.org" is
	// read whole), an IPv4 address, or localhost, each with an optional port.
	textHost = regexp.MustCompile(`(?i)(?:[\p{L}\p{N}][\p{L}\p{N}-]*\.)+\p{L}[\p{L}\p{N}-]+(?::\d{1,5})?|\b(?:\d{1,3}\.){3}\d{1,3}(?::\d{1,5})?|\blocalhost(?::\d{1,5})?\b`)
	// defangedDot and spelledDot find the ways a dot is hidden to slip a domain
	// past a text check: example[.]org, example(.)org, example[dot]org,
	// example dot org, and full-width or ideographic dots.
	defangedDot = regexp.MustCompile(`(?i)\s*(?:\[\s*(?:\.|dot)\s*\]|\(\s*(?:\.|dot)\s*\)|\{\s*(?:\.|dot)\s*\})\s*|[\x{3002}\x{FF0E}\x{FF61}]`)
	spelledDot  = regexp.MustCompile(`(?i)([\p{L}\p{N}-])\s+dot\s+(` + commonTLDs + `)\b`)
	// scriptEscape finds page code that navigates, opens a window, sends data
	// off the page, or clicks programmatically. A match is denied.
	scriptEscape = regexp.MustCompile(`(?i)(location\s*(\.href\s*)?=[^=]|location\.(assign|replace)\s*\(|window\.open\s*\(|\bopen\s*\(|\bfetch\s*\(|xmlhttprequest|sendbeacon|websocket|eventsource|\.submit\s*\(|\.click\s*\(|\bimport\s*\(|document\.cookie|\.src\s*=|\.action\s*=|\.href\s*=)`)
	// scriptRisky finds page code that touches navigation or network names, or
	// hides what it touches (computed property access, Reflect, eval, escapes),
	// in a way scriptEscape cannot prove harmless: window['loc'+'ation'],
	// Reflect.set(top,'location',...), a computed url assigned to src. Rather
	// than parse JavaScript, a match needs confirmation.
	scriptRisky = regexp.MustCompile(`(?i)(\blocation\b|\bsrc\b|\bhref\b|\bfetch\b|\bopen\b|\breflect\b|\beval\b|\bimport\b|\bsetattribute\b|\bpostmessage\b|\bnavigator\b|\bopener\b|\bformaction\b|\batob\b|fromcharcode|new\s+function\b|\\x[0-9a-f]{2}|\\u\{?[0-9a-f]{2,6}|[\w$)\]]\s*\[\s*(?:[^\]\s\d]|\d+\s*[^\]\d\s]))`)
	// scriptFunction finds the Function constructor, which compiles a string
	// into code. It is case-sensitive so an ordinary function expression passes.
	scriptFunction = regexp.MustCompile(`\bFunction\s*\(`)
)

// moneyCodes are the fiat and crypto tickers the money-amount cue recognizes
// beside a figure.
const moneyCodes = `usd|usdc|usdt|busd|dai|eur|gbp|jpy|cny|cad|aud|chf|eth|btc|sol|bnb|ada|xrp|ltc|matic`

// moneyAmount matches an amount of money on a control's label: a currency symbol
// next to a figure ("$5,000", "2500 €"), or a fiat or crypto ticker beside one
// ("1,250.00 USD", "0.5 ETH"), spaced or not ("100USDC", "USD5"). It is
// intentionally about figures, not bare currency words, so a page that merely
// mentions money is not read as a transaction; see transactionalFailSafe. The
// ticker is bounded only on its outer side: a digit and a letter are both word
// characters, so a \b between them would never match an unspaced amount.
var moneyAmount = regexp.MustCompile(`(?i)[$€£¥₿]\s*\d|\d\s*[$€£¥₿]|\b(?:` + moneyCodes + `)\s*\d|\d[\d.,]*\s*(?:` + moneyCodes + `)\b`)

// confirmWordRE holds a precompiled whole-word matcher for every built-in
// confirm synonym. confirmMatch runs on the per-tool-call hot path, so it must
// not recompile these on each call. A custom confirm action whose word is not a
// built-in synonym is compiled on demand by wordRE (the rare path).
var confirmWordRE = buildConfirmWordRE()

func buildConfirmWordRE() map[string]*regexp.Regexp {
	m := map[string]*regexp.Regexp{}
	add := func(w string) {
		if w == "" || m[w] != nil {
			return
		}
		m[w] = regexp.MustCompile(`\b` + regexp.QuoteMeta(w) + `\b`)
	}
	for action, words := range confirmSynonyms {
		add(action)
		for _, w := range words {
			add(w)
		}
	}
	return m
}

// wordRE returns the whole-word matcher for w, precompiled when w is a built-in
// synonym and compiled on demand otherwise.
func wordRE(w string) *regexp.Regexp {
	if re := confirmWordRE[w]; re != nil {
		return re
	}
	return regexp.MustCompile(`\b` + regexp.QuoteMeta(w) + `\b`)
}

// textHosts returns the hosts (lower case, port dropped) a free-text
// instruction names, after undoing defanged and spelled-out dots. A name whose
// last label is a common file extension ("notes.txt") is skipped.
func textHosts(text string) []string {
	t := defangedDot.ReplaceAllString(text, ".")
	t = spelledDot.ReplaceAllString(t, "$1.$2")
	var out []string
	for _, m := range textHost.FindAllString(t, -1) {
		h := strings.ToLower(m)
		if i := strings.LastIndex(h, ":"); i > 0 {
			h = h[:i]
		}
		if i := strings.LastIndex(h, "."); i >= 0 && fileExts[h[i+1:]] {
			continue
		}
		out = append(out, h)
	}
	return out
}

// callStrings walks decoded arguments and collects string values by key class.
type callStrings struct {
	urls, scripts, instructions, all []string
}

func collectStrings(v any, key string, out *callStrings) {
	switch x := v.(type) {
	case map[string]any:
		for k, vv := range x {
			collectStrings(vv, strings.ToLower(k), out)
		}
	case []any:
		for _, vv := range x {
			collectStrings(vv, key, out)
		}
	case string:
		out.all = append(out.all, x)
		switch {
		case slices.Contains(urlKeys, key):
			out.urls = append(out.urls, x)
		case slices.Contains(scriptKeys, key):
			out.scripts = append(out.scripts, x)
		case slices.Contains(instructionKeys, key):
			out.instructions = append(out.instructions, x)
		}
	}
}

// navigable reports whether a URL may be opened: http(s) (or about:blank) on
// the allowlist.
func navigable(target string, allow []string) (bool, string) {
	t := strings.TrimSpace(target)
	if t == "" {
		return true, ""
	}
	if strings.EqualFold(t, "about:blank") {
		return true, ""
	}
	if strings.Contains(t, "://") {
		u, err := url.Parse(t)
		if err != nil {
			return false, "unparseable url"
		}
		if s := strings.ToLower(u.Scheme); s != "http" && s != "https" {
			return false, "scheme " + s + " is not allowed"
		}
	}
	host := hostOf(t)
	if host == "" || !domainAllowed(host, allow) {
		return false, "domain " + host + " is not on the allowlist"
	}
	return true, ""
}

// checkArgs applies the URL, script and instruction rules to one call. It
// returns a deny (or, for a script it cannot prove harmless, a confirm)
// decision and the offending target, or ok=true.
func checkArgs(cu config.ComputerUse, s callStrings) (Decision, string, bool) {
	var urls []string
	urls = append(urls, s.urls...)
	for _, str := range s.all {
		urls = append(urls, schemeURL.FindAllString(str, -1)...)
	}
	for _, u := range urls {
		if ok, why := navigable(u, cu.AllowDomains); !ok {
			return Decision{Verdict: "deny", Reason: why}, u, false
		}
	}
	for _, code := range s.scripts {
		if m := scriptEscape.FindString(code); m != "" {
			return Decision{Verdict: "deny", Reason: "page script may navigate or send data off the page (" + strings.TrimSpace(m) + ")"}, "", false
		}
	}
	for _, text := range s.instructions {
		for _, h := range textHosts(text) {
			if !domainAllowed(h, cu.AllowDomains) {
				return Decision{Verdict: "deny", Reason: "instruction names domain " + h + ", which is not on the allowlist"}, h, false
			}
		}
	}
	for _, code := range s.scripts {
		m := scriptRisky.FindString(code)
		if m == "" {
			m = scriptFunction.FindString(code)
		}
		if m != "" {
			return Decision{Verdict: "confirm", Reason: "page script touches navigation or network names, or hides what it touches (" + strings.TrimSpace(m) + "), so it needs confirmation"}, "", false
		}
	}
	return Decision{}, "", true
}

// confirmMatch returns the confirm action a call amounts to, from the tool verb,
// its instruction text, or (as a fail-safe) an amount of money on the control it
// hits, or "". instructions carries the free-text instruction, the model's own
// description of a click target, or the rendered label of the element an action
// activates, depending on the caller.
func confirmMatch(cu config.ComputerUse, verb string, instructions []string) string {
	if a := synonymMatch(cu, verb, instructions); a != "" {
		return a
	}
	return transactionalFailSafe(cu, verb, instructions)
}

// synonymMatch is confirmMatch without the fail-safe: the confirm action whose
// word or synonym the verb or the instruction text names, or "".
func synonymMatch(cu config.ComputerUse, verb string, instructions []string) string {
	tokens := strings.FieldsFunc(strings.ToLower(verb), func(r rune) bool { return r == '_' || r == '-' || r == '.' })
	text := strings.ToLower(strings.Join(instructions, " "))
	for _, a := range ConfirmActions(cu) {
		a = strings.ToLower(strings.TrimSpace(a))
		if a == "" {
			continue
		}
		words := confirmSynonyms[a]
		if !slices.Contains(words, a) {
			words = append([]string{a}, words...)
		}
		for _, w := range words {
			if slices.Contains(tokens, w) || strings.EqualFold(verb, w) {
				return a
			}
			if text != "" && wordRE(w).MatchString(text) {
				return a
			}
		}
	}
	return ""
}

// transactionalFailSafe widens the confirm set past its enumerated vocabulary.
// No word list can be complete: a model told to commit an irreversible action in
// words none of the lists carry, or to click a button whose text is none of
// them, would otherwise slip the strongest control there is. So when an
// activating call (a click, a keyboard submit, a typed submit) targets a control
// whose readable label names an amount of money, the action is confirmed even
// though no synonym matched.
//
// Its boundaries are deliberate, so ordinary browsing is untouched:
//   - only an activating verb qualifies; a read, a scroll or a navigation never
//     does, so a page that merely shows a price is not gated;
//   - a real navigation (a link or image-map area with an http(s) destination)
//     is skipped: its destination is already checked against the allowlist
//     before the click (onElement in click.go), and gating link clicks is the
//     thing we must not do. That is decided from the element read off the page
//     (element.Nav), never from label text, so a script-handled anchor (href
//     "#", "javascript:", or none) labelled "Complete payment of $500" is still
//     gated: it navigates nowhere, so no allowlist check stands behind it;
//   - the cue is an amount of money, not a bare transactional word, to keep
//     false positives low.
//
// The residual gaps are real and covered elsewhere: a submit control with no
// money on its face (a bare "Go" on a payment form) is caught by the keyboard
// submit check (submit.go) when reached by Enter, and otherwise relies on the
// synonyms; a free-text instruction that moves money without a listed verb or a
// figure is not caught here. The fail-safe maps to the purchase or submit action,
// so an operator who removes both from confirm_actions opts out of it, exactly as
// they opt out of the matching synonyms.
func transactionalFailSafe(cu config.ComputerUse, verb string, fragments []string) string {
	act := failSafeAction(cu)
	if act == "" || !isActivatingVerb(verb) {
		return ""
	}
	for _, f := range fragments {
		if strings.TrimSpace(f) == "" {
			continue
		}
		if moneyAmount.MatchString(f) {
			return act
		}
	}
	return ""
}

// failSafeAction is the confirm action the transactional fail-safe reports: the
// money-movement action (purchase) when it is in the effective set, else the
// generic commit action (submit), else "" (the operator has opted out of both).
func failSafeAction(cu config.ComputerUse) string {
	for _, want := range []string{"purchase", "submit"} {
		for _, a := range ConfirmActions(cu) {
			if strings.EqualFold(strings.TrimSpace(a), want) {
				return want
			}
		}
	}
	return ""
}

// isActivatingVerb reports whether a verb activates a control: a click, a key
// press, or a typed submit. These are the calls that can commit an action, so
// only they are subject to the money-amount fail-safe.
func isActivatingVerb(verb string) bool {
	v := strings.ToLower(verb)
	for _, s := range []string{"click", "press", "key", "submit", "type", "fill"} {
		if strings.Contains(v, s) {
			return true
		}
	}
	return false
}

// ClampArgs pins every allowed_domains argument (browser-use's autonomous agent
// accepts one, which would override the profile allowlist) to the configured
// allowlist. It returns the rewritten arguments and whether anything changed.
func ClampArgs(cu config.ComputerUse, args json.RawMessage) (json.RawMessage, bool) {
	var v any
	if err := json.Unmarshal(args, &v); err != nil {
		return args, false
	}
	changed := false
	var walk func(any)
	walk = func(x any) {
		switch m := x.(type) {
		case map[string]any:
			for k, vv := range m {
				if strings.EqualFold(k, "allowed_domains") {
					list := make([]any, 0, len(cu.AllowDomains))
					for _, d := range cu.AllowDomains {
						list = append(list, d)
					}
					m[k] = list
					changed = true
					continue
				}
				walk(vv)
			}
		case []any:
			for _, vv := range m {
				walk(vv)
			}
		}
	}
	walk(v)
	if !changed {
		return args, false
	}
	b, err := json.Marshal(v)
	if err != nil {
		return args, false
	}
	return b, true
}

// logSafe makes a value safe for one space-delimited action-log field: control
// characters and spaces are percent-encoded, so a model-supplied URL cannot
// forge extra log lines or fields.
func logSafe(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r <= ' ' || r == 0x7f {
			b.WriteString(url.QueryEscape(string(r)))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
