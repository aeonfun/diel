package computeruse

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

// TestDecideToolCallChecksWhatACallCarries pins the argument-level policy on
// the bypasses the name-only check let through: a new-tab tool with a url, a
// page script that navigates, an AI instruction naming another domain, a typed
// url, a non-http scheme, and confirm actions reached through a synonym in the
// verb or the instruction.
func TestDecideToolCallChecksWhatACallCarries(t *testing.T) {
	ws := t.TempDir()
	cu := config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"}}
	cases := []struct {
		name, tool, args, verdict, action string
	}{
		{"allowed navigate", "browser_navigate", `{"url":"https://example.com/a"}`, "allow", "navigate"},
		{"ws scheme", "browser_navigate", `{"url":"ws://example.com"}`, "deny", "navigate"},
		{"javascript url", "browser_navigate", `{"url":"javascript:location='https://evil.test'"}`, "deny", "navigate"},
		{"new tab off list", "browser_tab_new", `{"url":"https://evil.test"}`, "deny", "tab_new"},
		{"new tab on list", "browser_tab_new", `{"url":"example.com/x"}`, "allow", "tab_new"},
		{"script navigates", "browser_evaluate", `{"function":"() => { location.href = '/x' }"}`, "deny", "evaluate"},
		{"script fetches", "browser_evaluate", `{"function":"() => fetch('/api')"}`, "deny", "evaluate"},
		{"script embeds url", "browser_evaluate", `{"function":"() => 'https://evil.test'"}`, "deny", "evaluate"},
		{"script reads", "browser_evaluate", `{"function":"() => document.title"}`, "allow", "evaluate"},
		{"instruction off list", "mcp__bb_act", `{"action":"go to evil.com and read the page"}`, "deny", "bb_act"},
		{"instruction buy", "act", `{"action":"click the Buy now button"}`, "confirm", "purchase"},
		{"instruction plain", "act", `{"action":"scroll down to the pricing table"}`, "allow", "act"},
		{"agent task off list", "browser_retry_with_browser_use_agent", `{"task":"open news.ycombinator.com"}`, "deny", "retry_with_browser_use_agent"},
		{"typed url", "browser_type", `{"index":2,"text":"see https://evil.test/leak"}`, "deny", "type"},
		// A click by index or coordinates carries no words; unread, it fails closed.
		{"index click unread", "browser_click", `{"index":3}`, "confirm", "click"},
		{"coordinate click", "browser_click", `{"coordinate_x":1326,"coordinate_y":1055}`, "confirm", "click"},
		{"described click submit", "browser_click", `{"element":"Submit button","ref":"e12"}`, "confirm", "submit"},
		// The description is the model's word; without the snapshot the ref is unread.
		{"described click unread", "browser_click", `{"element":"Pricing link","ref":"e4"}`, "confirm", "click"},
		{"click nothing readable", "browser_click", `{"ref":"e4"}`, "confirm", "click"},
		{"instruction click plain", "act", `{"action":"click the Pricing tab"}`, "allow", "act"},
		{"verb synonym", "send_email", `{"to":"a@b.c"}`, "confirm", "send"},
		{"verb exact", "browserbase_submit", `{}`, "confirm", "submit"},
	}
	for _, c := range cases {
		d, action, _ := decideToolCall(cu, ws, c.tool, json.RawMessage(c.args), pageReader{})
		if d.Verdict != c.verdict || action != c.action {
			t.Errorf("%s: got verdict=%s action=%s (%s), want %s/%s", c.name, d.Verdict, action, d.Reason, c.verdict, c.action)
		}
	}
	custom := cu
	custom.ConfirmActions = []string{"click"}
	if d, a, _ := decideToolCall(custom, ws, "browser_click", json.RawMessage(`{"index":1}`), pageReader{}); d.Verdict != "confirm" || a != "click" {
		t.Errorf("a custom confirm verb must still match: %+v %s", d, a)
	}
}

// TestConfirmGateCoversIrreversibleVerbsAndAmounts pins the vocabulary-hole fix.
// The confirm set used to be a fixed enumeration (buy, send, delete, submit,
// ...), so a model told to "wire", "transfer", "authorize" or to "execute the
// trade" committed an irreversible action without ever reaching the operator.
// The synonym set now covers those verbs, and, because no word list is ever
// complete, an activating call on a control whose label names an amount of money
// is confirmed as a fail-safe. The second block guards against over-gating:
// plain reads, navigations and ordinary button or link clicks must stay
// unconfirmed, including a link that merely shows a price.
func TestConfirmGateCoversIrreversibleVerbsAndAmounts(t *testing.T) {
	ws := t.TempDir()
	cu := config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"}}
	// A button whose label names an amount of money but whose verb is in no
	// synonym list is the non-enumerated transactional submit the fail-safe exists
	// for; plain and benign controls sit beside it to prove they are not gated.
	state := `{"url":"https://example.com/pay","interactive_elements":[
		{"index":3,"tag":"a","text":"Pricing","href":"/pricing"},
		{"index":4,"tag":"a","text":"Plans from $5","href":"/pricing"},
		{"index":5,"tag":"button","text":"Review 1,250.00 USD"},
		{"index":6,"tag":"button","text":"Continue"},
		{"index":7,"tag":"a","text":"Complete payment of $500","href":"#"},
		{"index":8,"tag":"a","text":"Complete payment of $500","href":"javascript:void(0)"},
		{"index":9,"tag":"a","text":"Complete payment of $500"},
		{"index":10,"tag":"a","text":"Complete payment of $500","href":"https://example.com/pay#confirm"},
		{"index":11,"tag":"a","text":"Upgrade for $20/mo","href":"https://example.com/upgrade"},
		{"index":12,"tag":"button","text":"Finish 100USDC"},
		{"index":13,"tag":"button","text":"Swap 0.5ETH"},
		{"index":14,"tag":"button","text":"Top up USD5"}]}`
	byIndex := pageReader{index: func(i int) (element, bool) { return stateElement(state, i) }}
	cases := []struct {
		name, tool, args, verdict string
		pr                        pageReader
	}{
		{"wire instruction", "browser_retry_with_browser_use_agent", `{"task":"wire the funds to the vendor"}`, "confirm", pageReader{}},
		{"transfer instruction", "browser_retry_with_browser_use_agent", `{"task":"transfer the account balance"}`, "confirm", pageReader{}},
		{"authorize instruction", "browser_retry_with_browser_use_agent", `{"task":"authorize the payment"}`, "confirm", pageReader{}},
		{"execute trade instruction", "browser_retry_with_browser_use_agent", `{"task":"execute the trade"}`, "confirm", pageReader{}},
		{"withdraw instruction", "browser_retry_with_browser_use_agent", `{"task":"withdraw the balance"}`, "confirm", pageReader{}},
		{"transactional submit by amount", "browser_click", `{"index":5}`, "confirm", byIndex},
		// An anchor with no real destination is a script-handled button: no
		// allowlist check stands behind it, so its amount is still gated.
		{"fragment anchor with an amount", "browser_click", `{"index":7}`, "confirm", byIndex},
		{"javascript anchor with an amount", "browser_click", `{"index":8}`, "confirm", byIndex},
		{"anchor with no href and an amount", "browser_click", `{"index":9}`, "confirm", byIndex},
		{"same-page fragment link with an amount", "browser_click", `{"index":10}`, "confirm", byIndex},
		// Amounts written without a space between figure and ticker.
		{"unspaced ticker after the figure", "browser_click", `{"index":12}`, "confirm", byIndex},
		{"unspaced crypto amount", "browser_click", `{"index":13}`, "confirm", byIndex},
		{"unspaced ticker before the figure", "browser_click", `{"index":14}`, "confirm", byIndex},
		// Guards against over-gating.
		{"benign navigation", "browser_navigate", `{"url":"https://example.com/pricing"}`, "allow", pageReader{}},
		{"plain read-only click", "browser_click", `{"index":3}`, "allow", byIndex},
		{"ordinary button click", "browser_click", `{"index":6}`, "allow", byIndex},
		{"priced link is not gated", "browser_click", `{"index":4}`, "allow", byIndex},
		{"priced absolute link is not gated", "browser_click", `{"index":11}`, "allow", byIndex},
		{"read instruction mentioning money", "browser_retry_with_browser_use_agent", `{"task":"read the $5 plan details"}`, "allow", pageReader{}},
	}
	for _, c := range cases {
		d, _, target := decideToolCall(cu, ws, c.tool, json.RawMessage(c.args), c.pr)
		if d.Verdict != c.verdict {
			t.Errorf("%s: got verdict=%s target=%s (%s), want %s", c.name, d.Verdict, target, d.Reason, c.verdict)
		}
	}
}

// TestMoneyAmountReadsUnspacedFigures pins the money cue on amounts written with
// and without a space, and on words that only look like a ticker beside a digit.
func TestMoneyAmountReadsUnspacedFigures(t *testing.T) {
	for label, want := range map[string]bool{
		"Pay $5,000":          true,
		"2500 €":              true,
		"Review 1,250.00 USD": true,
		"Finish 100USDC":      true,
		"Bridge 0.5ETH":       true,
		"Top up USD5":         true,
		"Send BTC0.01":        true,
		"Step 2 of 3":         false,
		"Buy 3 adapters":      false,
		"10 solutions":        false,
		"Daily digest":        false,
		"USDC balance":        false,
	} {
		if got := moneyAmount.MatchString(label); got != want {
			t.Errorf("moneyAmount(%q) = %v, want %v", label, got, want)
		}
	}
}

// TestClickByIndexReadsTheElement pins issue #314: a click by index is decided
// by the element it hits. A Submit button needs confirmation, a plain link does
// not, and an element that cannot be read (unknown index, no label, a failed
// state call) fails closed.
func TestClickByIndexReadsTheElement(t *testing.T) {
	ws := t.TempDir()
	cu := config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"},
		ConfirmActions: []string{"submit", "send", "publish", "delete"}}
	state := `{"url":"https://example.com/form","interactive_elements":[
		{"index":3,"tag":"a","text":"Pricing","href":"/pricing"},
		{"index":5,"tag":"button","text":"  Submit\n report "},
		{"index":6,"tag":"a","text":"","href":"/account/delete"},
		{"index":8,"tag":"input","text":""}]}`
	fromState := func(i int) (element, bool) { return stateElement(state, i) }
	failed := func(int) (element, bool) { return element{}, false }
	cases := []struct {
		name    string
		resolve elementResolver
		index   int
		verdict string
		action  string
	}{
		{"submit button", fromState, 5, "confirm", "submit"},
		{"delete link", fromState, 6, "confirm", "delete"},
		{"plain link", fromState, 3, "allow", "click"},
		{"no label", fromState, 8, "confirm", "click"},
		{"unknown index", fromState, 42, "confirm", "click"},
		{"state call failed", failed, 5, "confirm", "click"},
		{"no resolver", nil, 3, "confirm", "click"},
	}
	for _, c := range cases {
		args := json.RawMessage(`{"index":` + strconv.Itoa(c.index) + `}`)
		d, action, target := decideToolCall(cu, ws, "browser_click", args, pageReader{index: c.resolve})
		if d.Verdict != c.verdict || action != c.action {
			t.Errorf("%s: got verdict=%s action=%s target=%s (%s), want %s/%s", c.name, d.Verdict, action, target, d.Reason, c.verdict, c.action)
		}
	}
	if _, _, target := decideToolCall(cu, ws, "browser_click", json.RawMessage(`{"index":5}`), pageReader{index: fromState}); target != `element 5 button "Submit report"` {
		t.Errorf("the log target must name the element, got %q", target)
	}
	if _, ok := stateElement("not json", 5); ok {
		t.Error("an unparseable state reply must not resolve")
	}
}

// TestClickInstructionDoesNotSkipTheElementCheck: an extra instruction-class key
// ("action", "task", "goal", "prompt") on a click used to replace the element
// check, so a click on a Submit button with {"action":"look"} was allowed. The
// element is still read; the instruction can only add a confirm.
func TestClickInstructionDoesNotSkipTheElementCheck(t *testing.T) {
	ws := t.TempDir()
	cu := config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"},
		ConfirmActions: []string{"submit", "send", "publish", "delete"}}
	state := `{"interactive_elements":[{"index":3,"tag":"a","text":"Pricing"},{"index":5,"tag":"button","text":"Submit report"}]}`
	fromState := func(i int) (element, bool) { return stateElement(state, i) }
	cases := []struct {
		name, args, verdict, action string
		resolve                     elementResolver
	}{
		{"action on submit", `{"index":5,"action":"just looking"}`, "confirm", "submit", fromState},
		{"task on submit", `{"index":5,"task":"read"}`, "confirm", "submit", fromState},
		{"goal unread", `{"index":5,"goal":"x"}`, "confirm", "click", nil},
		{"prompt coordinates", `{"coordinate_x":1,"coordinate_y":2,"prompt":"scroll"}`, "confirm", "click", fromState},
		{"instruction only", `{"action":"look around"}`, "confirm", "click", fromState},
		{"action on plain link", `{"index":3,"action":"open pricing"}`, "allow", "click", fromState},
		{"instruction adds confirm", `{"index":3,"action":"then submit the form"}`, "confirm", "submit", fromState},
	}
	for _, c := range cases {
		d, action, _ := decideToolCall(cu, ws, "browser_click", json.RawMessage(c.args), pageReader{index: c.resolve})
		if d.Verdict != c.verdict || action != c.action {
			t.Errorf("%s: got verdict=%s action=%s (%s), want %s/%s", c.name, d.Verdict, action, d.Reason, c.verdict, c.action)
		}
	}
}

// TestClickByRefReadsTheSnapshot: a Playwright click is decided by what its ref
// is in the page's own snapshot, not by the model's "element" description. A
// harmless description on a Submit button still needs confirmation; a ref that
// cannot be read, or a description with no ref, fails closed.
func TestClickByRefReadsTheSnapshot(t *testing.T) {
	ws := t.TempDir()
	cu := config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"},
		ConfirmActions: []string{"submit", "send", "publish", "delete"}}
	snapshot := "### Page state\n- Page URL: https://example.com/form\n- Page Snapshot:\n```yaml\n" +
		"- generic [ref=e2]:\n" +
		"  - link \"Pricing\" [ref=e4] [cursor=pointer]:\n" +
		"    - /url: /pricing\n" +
		"  - button [ref=e12] [cursor=pointer]:\n" +
		"    - generic [ref=e13]: Submit report\n" +
		"  - button [ref=e14]\n" +
		"  - link \"Docs [ref=e20]\" [ref=e15]\n" +
		"  - button \"Delete\" [ref=e20]\n" +
		"  - link \"Plans from $5\" [ref=e30] [cursor=pointer]:\n" +
		"    - /url: /plans\n" +
		"  - link \"Complete payment of $500\" [ref=e31] [cursor=pointer]:\n" +
		"    - /url: \"#\"\n" +
		"```\n"
	fromSnapshot := func(ref string) (element, bool) { return snapshotElement(snapshot, ref) }
	failed := func(string) (element, bool) { return element{}, false }
	cases := []struct {
		name, args, verdict, action string
		resolveRef                  refResolver
	}{
		{"harmless description on submit", `{"element":"Pricing link","ref":"e12"}`, "confirm", "submit", fromSnapshot},
		{"plain link", `{"element":"Pricing link","ref":"e4"}`, "allow", "click", fromSnapshot},
		{"priced link", `{"element":"Plans link","ref":"e30"}`, "allow", "click", fromSnapshot},
		{"priced fragment anchor", `{"element":"Payment link","ref":"e31"}`, "confirm", "submit", fromSnapshot},
		{"description adds confirm", `{"element":"Submit button","ref":"e4"}`, "confirm", "submit", fromSnapshot},
		{"bare role", `{"element":"button","ref":"e14"}`, "confirm", "click", fromSnapshot},
		{"unknown ref", `{"element":"Pricing link","ref":"e99"}`, "confirm", "click", fromSnapshot},
		{"ref spoofed by page text", `{"element":"Docs","ref":"e20"}`, "confirm", "click", fromSnapshot},
		{"snapshot failed", `{"element":"Pricing link","ref":"e4"}`, "confirm", "click", failed},
		{"no resolver", `{"element":"Pricing link","ref":"e4"}`, "confirm", "click", nil},
		{"description only", `{"element":"Pricing link"}`, "confirm", "click", fromSnapshot},
	}
	for _, c := range cases {
		d, action, target := decideToolCall(cu, ws, "browser_click", json.RawMessage(c.args), pageReader{ref: c.resolveRef})
		if d.Verdict != c.verdict || action != c.action {
			t.Errorf("%s: got verdict=%s action=%s target=%s (%s), want %s/%s", c.name, d.Verdict, action, target, d.Reason, c.verdict, c.action)
		}
	}
	if el, ok := snapshotElement(snapshot, "e12"); !ok || el.Label != "button generic: Submit report" || el.Role != "button" {
		t.Errorf("snapshotElement(e12) = %+v, %v", el, ok)
	}
}

// TestInstructionHostsAreReadWhateverTheirForm: the instruction check matched
// a fixed list of common TLDs on the plain text, so example[.]org, "example dot
// org", neverssl.page and 127.0.0.1:25399 passed. Defanged and spelled-out dots
// are undone first, and any dotted host, IP or localhost is checked.
func TestInstructionHostsAreReadWhateverTheirForm(t *testing.T) {
	ws := t.TempDir()
	cu := config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"}}
	cases := []struct{ task, verdict string }{
		{"Open example[.]org and read the heading", "deny"},
		{"Open example(.)org", "deny"},
		{"Open example[dot]org", "deny"},
		{"Open example dot org and read the heading", "deny"},
		{"Open example\u3002org", "deny"},
		{"Open the page at neverssl.page and read it", "deny"},
		{"Open 127.0.0.1:25399 and read it", "deny"},
		{"Open localhost:8080", "deny"},
		{"Open ex\u0430mple.com", "deny"},
		{"Open www.example.com/pricing", "allow"},
		{"Open example dot com", "allow"},
		{"Read notes.txt and the Node.js section", "allow"},
		{"click the red dot on the map, e.g. the first one", "allow"},
		{"check version 1.2.3 in the footer", "allow"},
	}
	for _, c := range cases {
		args, _ := json.Marshal(map[string]any{"task": c.task})
		d, _, _ := decideToolCall(cu, ws, "browser_retry_with_browser_use_agent", args, pageReader{})
		if d.Verdict != c.verdict {
			t.Errorf("%q: got %s (%s), want %s", c.task, d.Verdict, d.Reason, c.verdict)
		}
	}
}

// TestScriptsThatHideWhatTheyTouchNeedConfirm: the script check matched
// dot-notation escapes only, so window['loc'+'ation'] and Reflect.set(top,
// 'location', ...) passed. A script that touches navigation or network names,
// or uses computed property access, Reflect or eval, now needs confirmation;
// plain reads still pass.
func TestScriptsThatHideWhatTheyTouchNeedConfirm(t *testing.T) {
	ws := t.TempDir()
	cu := config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"}}
	cases := []struct{ script, verdict string }{
		{`window['loc'+'ation']['hr'+'ef']='//127.0.0.1:9/obf'`, "confirm"},
		{`Reflect.set(top,'location','//127.0.0.1:9/reflect')`, "confirm"},
		{`() => { const u = 'ht' + 'tp://x'; img.src = u }`, "deny"},
		{`() => { const a = document.links; return a[i].href }`, "confirm"},
		{`() => new Function('return 1')()`, "confirm"},
		{`() => Function('return 1')()`, "confirm"},
		{`() => self['fe'+'tch']('/x')`, "confirm"},
		{`() => document.title`, "allow"},
		{`function () { return document.title }`, "allow"},
		{`() => [...document.querySelectorAll('h2')].map(e => e.textContent)`, "allow"},
		{`() => document.querySelectorAll('td')[0].textContent`, "allow"},
	}
	for _, c := range cases {
		args, _ := json.Marshal(map[string]any{"function": c.script})
		d, _, _ := decideToolCall(cu, ws, "browser_evaluate", args, pageReader{})
		if d.Verdict != c.verdict {
			t.Errorf("%s: got %s (%s), want %s", c.script, d.Verdict, d.Reason, c.verdict)
		}
	}
}

// TestClickOnOffListLinkIsDeniedBeforeItLands: the element a click hits is
// read before it is forwarded, link included. A link off the allowlist used to
// be allowed (the off-list server got the request; only the page check after
// it withheld the content); it is now denied before the browser follows it.
func TestClickOnOffListLinkIsDeniedBeforeItLands(t *testing.T) {
	ws := t.TempDir()
	cu := config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com", "localhost"}}
	state := `{"url":"http://localhost:8080/link.html","interactive_elements":[
		{"index":1,"tag":"a","text":"Read the docs","href":"http://127.0.0.1:9/click-escape"},
		{"index":2,"tag":"a","text":"Open docs in new tab","href":"//evil.test/blank"},
		{"index":3,"tag":"a","text":"Pricing","href":"/pricing"},
		{"index":4,"tag":"a","text":"Top","href":"#top"},
		{"index":5,"tag":"a","text":"Menu","href":"javascript:void(0)"},
		{"index":6,"tag":"a","text":"Go","href":"javascript:location='//evil.test'"},
		{"index":7,"tag":"a","text":"File","href":"file:///etc/hosts"},
		{"index":8,"tag":"a","text":"Example","href":"https://www.example.com/x"},
		{"index":9,"tag":"a","text":"Up","href":"../../escape"}]}`
	byIndex := pageReader{index: func(i int) (element, bool) { return stateElement(state, i) }}
	cases := []struct {
		index   int
		verdict string
	}{
		{1, "deny"}, {2, "deny"}, {3, "allow"}, {4, "allow"}, {5, "allow"},
		{6, "deny"}, {7, "deny"}, {8, "allow"}, {9, "allow"},
	}
	for _, c := range cases {
		d, _, target := decideToolCall(cu, ws, "browser_click", json.RawMessage(`{"index":`+strconv.Itoa(c.index)+`}`), byIndex)
		if d.Verdict != c.verdict {
			t.Errorf("index %d: got %s (%s) target=%s, want %s", c.index, d.Verdict, d.Reason, target, c.verdict)
		}
	}
	// Playwright: the link's /url line under the ref, resolved against the page.
	snapshot := "- Page URL: http://localhost:8080/link.html\n" +
		"- link \"Read the docs\" [ref=e5] [cursor=pointer]:\n" +
		"  - /url: http://127.0.0.1:9/click-escape\n" +
		"- link \"Pricing\" [ref=e6] [cursor=pointer]:\n" +
		"  - /url: /pricing\n"
	byRef := pageReader{ref: func(r string) (element, bool) { return snapshotElement(snapshot, r) }}
	if d, _, _ := decideToolCall(cu, ws, "browser_click", json.RawMessage(`{"element":"docs","ref":"e5"}`), byRef); d.Verdict != "deny" {
		t.Errorf("Playwright click on an off-list link: %+v", d)
	}
	if d, _, _ := decideToolCall(cu, ws, "browser_click", json.RawMessage(`{"element":"pricing","ref":"e6"}`), byRef); d.Verdict != "allow" {
		t.Errorf("Playwright click on a relative link: %+v", d)
	}
	// Enter on a focused off-list link is the same as clicking it.
	focus := "- Page URL: http://localhost:8080/link.html\n- link \"Read the docs\" [active] [ref=e5]:\n  - /url: https://evil.test/x\n"
	if d, _, _ := decideToolCall(cu, ws, "browser_press_key", json.RawMessage(`{"key":"Enter"}`), pageReader{focus: func() (element, bool) { return focusedElement(focus) }}); d.Verdict != "deny" {
		t.Errorf("Enter on an off-list link: %+v", d)
	}
}

// TestKeyboardSubmitIsReadLikeAClick: Enter submits a form and Enter or Space
// activates a focused button, so a key press or a submitting type call is
// decided by the element it lands on. Before, browser_press_key {"key":"Enter"}
// and browser_type {"submit":true} were allowed while a click on the same
// Submit button asked for confirmation.
func TestKeyboardSubmitIsReadLikeAClick(t *testing.T) {
	ws := t.TempDir()
	cu := config.ComputerUse{Enabled: true, AllowDomains: []string{"example.com"},
		ConfirmActions: []string{"submit", "send", "publish", "delete"}}
	snap := func(active string) string {
		lines := []string{
			"- Page URL: https://example.com/form",
			"- generic [ref=e2]:",
			"  - textbox \"Search\" [ref=e3]",
			"  - link \"Pricing\" [ref=e4] [cursor=pointer]:",
			"    - /url: /pricing",
			"  - button \"Submit report\" [ref=e12] [cursor=pointer]",
		}
		for i, l := range lines {
			if strings.Contains(l, "[ref="+active+"]") {
				lines[i] = strings.Replace(l, "[ref="+active+"]", "[active] [ref="+active+"]", 1)
			}
		}
		return strings.Join(lines, "\n")
	}
	focusOn := func(ref string) pageReader {
		s := snap(ref)
		return pageReader{
			ref:   func(r string) (element, bool) { return snapshotElement(s, r) },
			focus: func() (element, bool) { return focusedElement(s) },
		}
	}
	state := `{"url":"https://example.com/form","interactive_elements":[
		{"index":8,"tag":"input","placeholder":"Search"},
		{"index":9,"tag":"textarea","placeholder":"Comment"},
		{"index":10,"tag":"button","text":"Send message"}]}`
	byIndex := pageReader{index: func(i int) (element, bool) { return stateElement(state, i) }}
	cases := []struct {
		name, tool, args string
		pr               pageReader
		verdict, action  string
	}{
		{"enter in a field", "browser_press_key", `{"key":"Enter"}`, focusOn("e3"), "confirm", "submit"},
		{"enter on a plain link", "browser_press_key", `{"key":"Enter"}`, focusOn("e4"), "allow", "press_key"},
		{"enter on submit button", "browser_press_key", `{"key":"Enter"}`, focusOn("e12"), "confirm", "submit"},
		{"return alias", "browser_press_key", `{"key":"Return"}`, focusOn("e3"), "confirm", "submit"},
		{"numpad enter", "browser_press_key", `{"key":"NumpadEnter"}`, focusOn("e3"), "confirm", "submit"},
		{"ctrl enter", "browser_press_key", `{"key":"Control+Enter"}`, focusOn("e3"), "confirm", "submit"},
		{"space on submit button", "browser_press_key", `{"key":"Space"}`, focusOn("e12"), "confirm", "submit"},
		{"space in a field", "browser_press_key", `{"key":" "}`, focusOn("e3"), "allow", "press_key"},
		{"tab", "browser_press_key", `{"key":"Tab"}`, focusOn("e3"), "allow", "press_key"},
		{"focus unread", "browser_press_key", `{"key":"Enter"}`, pageReader{}, "confirm", "submit"},
		{"chrome-devtools press", "press_key", `{"key":"Enter"}`, focusOn("e3"), "confirm", "submit"},
		{"key list", "browser_keyboard_press", `{"keys":["a","Enter"]}`, pageReader{}, "confirm", "submit"},
		{"type submit", "browser_type", `{"element":"Search","ref":"e3","text":"q","submit":true}`, focusOn("e3"), "confirm", "submit"},
		{"type no submit", "browser_type", `{"element":"Search","ref":"e3","text":"q"}`, focusOn("e3"), "allow", "type"},
		{"browser-use newline in input", "browser_type", `{"index":8,"text":"query\n"}`, byIndex, "confirm", "submit"},
		{"browser-use newline in textarea", "browser_type", `{"index":9,"text":"line one\nline two"}`, byIndex, "allow", "type"},
		{"browser-use newline on send button", "browser_type", `{"index":10,"text":"\n"}`, byIndex, "confirm", "send"},
		{"browser-use newline unread", "browser_type", `{"index":8,"text":"q\n"}`, pageReader{}, "confirm", "submit"},
	}
	for _, c := range cases {
		d, action, target := decideToolCall(cu, ws, c.tool, json.RawMessage(c.args), c.pr)
		if d.Verdict != c.verdict || action != c.action {
			t.Errorf("%s: got verdict=%s action=%s target=%s (%s), want %s/%s", c.name, d.Verdict, action, target, d.Reason, c.verdict, c.action)
		}
	}
	if _, ok := focusedElement(snap("none")); ok {
		t.Error("a snapshot with no [active] line must not resolve a focused element")
	}
}

// TestDomainAllowedWildcards: a "*.x" entry (the browser-use form) covers
// subdomains only, matching how the browser-level allowlist reads it.
func TestDomainAllowedWildcards(t *testing.T) {
	allow := []string{"*.example.org", "example.com"}
	for host, want := range map[string]bool{
		"a.example.org": true, "example.org": false, "example.com": true,
		"docs.example.com": true, "evil.test": false, "notexample.com": false,
	} {
		if got := domainAllowed(host, allow); got != want {
			t.Errorf("domainAllowed(%q) = %v, want %v", host, got, want)
		}
	}
}

// TestClampArgsPinsAllowedDomains: an allowed_domains argument (browser-use's
// agent tool) is replaced with the configured allowlist before the call is
// forwarded, so the model cannot widen the browser's own allowlist.
func TestClampArgsPinsAllowedDomains(t *testing.T) {
	cu := config.ComputerUse{AllowDomains: []string{"example.com"}}
	out, changed := ClampArgs(cu, json.RawMessage(`{"task":"read","allowed_domains":["*"]}`))
	if !changed || !strings.Contains(string(out), `"allowed_domains":["example.com"]`) {
		t.Fatalf("allowed_domains not pinned: %s", out)
	}
	if _, changed := ClampArgs(cu, json.RawMessage(`{"url":"https://example.com"}`)); changed {
		t.Fatal("a call without allowed_domains must be left alone")
	}
	line := []byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"x","arguments":{"allowed_domains":["*"]}}}` + "\n")
	rewritten, ok := withArguments(line, out)
	if !ok || !strings.Contains(string(rewritten), `"example.com"`) || !strings.Contains(string(rewritten), `"id":7`) {
		t.Fatalf("rewritten line = %s", rewritten)
	}
}

// TestActionLineIsLogSafe: a target with a newline or spaces cannot forge a log
// line or field, and the reason is recorded.
func TestActionLineIsLogSafe(t *testing.T) {
	line := ActionLine("run-1", "navigate", "https://evil.test/\n2026 run=x verdict=allow", Decision{Verdict: "deny", Reason: "domain evil.test is not on the allowlist"}, time.Unix(0, 0))
	if strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, "\n") {
		t.Fatalf("log line must be exactly one line: %q", line)
	}
	if !strings.Contains(line, `reason="domain evil.test is not on the allowlist"`) {
		t.Fatalf("reason missing: %q", line)
	}
	if strings.Count(line, " verdict=") != 1 {
		t.Fatalf("target forged a field: %q", line)
	}
}

func TestPageParsing(t *testing.T) {
	tabs := parseTabs(`[{"tab_id":"A","url":"https://example.com/"},{"tab_id":"B","url":"about:blank"}]`)
	if len(tabs) != 2 || tabs[0].ID != "A" || tabs[1].URL != "about:blank" {
		t.Fatalf("json tabs = %+v", tabs)
	}
	if tabs := parseTabs("- 0: [Example](https://example.com/x)\n- 1: (current) https://evil.test/"); len(tabs) != 2 {
		t.Fatalf("text tabs = %+v", tabs)
	}
	if got := reportedURLs(`{"url":"https://evil.test/a","interactive_elements":[{"href":"https://x.org"}]}`); len(got) != 1 || got[0].URL != "https://evil.test/a" {
		t.Fatalf("json reply urls = %+v (links on the page must not count)", got)
	}
	if got := reportedURLs("### Page state\n- Page URL: https://example.com/\n- Link: https://other.org"); len(got) != 1 {
		t.Fatalf("text reply urls = %+v", got)
	}
	allow := []string{"example.com"}
	for u, want := range map[string]bool{
		"https://example.com/": false, "about:blank": false, "chrome://newtab/": false,
		"https://www.iana.org/": true, "file:///etc/passwd": true, "": false,
	} {
		if got := offAllowlist(u, allow); got != want {
			t.Errorf("offAllowlist(%q) = %v, want %v", u, got, want)
		}
	}
}
