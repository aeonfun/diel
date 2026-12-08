package computeruse

import (
	"encoding/json"
	"strings"

	"github.com/aeonfun/aeon-next/internal/config"
)

// A form submits on a key as well as on a click: Enter in a text field submits
// its form, and Enter or Space on a focused button or link activates it. The
// call carries no word the confirm set can match ({"key":"Enter"}), so a
// keyboard submit is read like a click before it is allowed:
//
//   - Playwright's browser_press_key and chrome-devtools' press_key name no
//     target, so the focused element is read from the page's own snapshot
//     (the line Playwright marks [active]);
//   - a type call that submits (Playwright's browser_type {"submit":true}, or
//     text with a newline, which browser-use's browser_type and Playwright's
//     slow typing send as an Enter key) targets its index or ref;
//   - Enter or Space on a button or link is decided like a click on it;
//   - Enter in a form field submits a form whose purpose the field does not
//     say, and an element that cannot be read at all gives nothing to check,
//     so both need confirmation. A plain Enter in a textarea is a newline and
//     Space in a field is a space; those are allowed.

// keyIntent classifies what a call does on the keyboard.
const (
	keyEnter    = "enter"     // Enter, Return, NumpadEnter, or a typed newline
	keyModEnter = "mod-enter" // Enter with a modifier (Ctrl+Enter submits most comment boxes)
	keySpace    = "space"
)

// activatable are the tags and roles a click, Enter or Space activates.
var activatable = map[string]bool{
	"a": true, "link": true, "button": true, "summary": true, "menuitem": true,
	"option": true, "tab": true, "checkbox": true, "radio": true, "switch": true,
}

// keyIntent reports whether a call presses Enter or Space, and which. Press
// tools (press_key, send_keys, keyboard_press) are read from their key or keys
// argument; type tools (type, fill) submit with "submit": true or a newline in
// the text they type.
func keyIntent(verb string, a map[string]any) string {
	switch {
	case strings.Contains(verb, "press") || strings.Contains(verb, "key"):
		for _, k := range []string{"key", "keys"} {
			for _, s := range stringsOf(a[k]) {
				if in := pressIntent(s); in != "" {
					return in
				}
			}
		}
	case strings.Contains(verb, "type") || strings.Contains(verb, "fill"):
		if b, ok := a["submit"].(bool); ok && b {
			return keyEnter
		}
		if s, ok := a["submit"].(string); ok && strings.EqualFold(strings.TrimSpace(s), "true") {
			return keyEnter
		}
		for _, k := range []string{"text", "value", "keys"} {
			for _, s := range stringsOf(a[k]) {
				if strings.ContainsAny(s, "\r\n") {
					return keyEnter
				}
			}
		}
	}
	return ""
}

// pressIntent reads one key name or chord ("Enter", "Control+Enter", "ctrl+a",
// " ") as Enter, Enter with a modifier, Space, or "".
func pressIntent(key string) string {
	if strings.ContainsAny(key, "\r\n") {
		return keyEnter
	}
	if key == " " {
		return keySpace
	}
	parts := strings.Split(strings.ToLower(strings.TrimSpace(key)), "+")
	last := strings.TrimSpace(parts[len(parts)-1])
	switch last {
	case "enter", "return", "numpadenter", "kp_enter":
		if len(parts) > 1 {
			return keyModEnter
		}
		return keyEnter
	case "space", "spacebar", "":
		if last == "" && !strings.HasSuffix(key, " ") {
			return ""
		}
		return keySpace
	}
	return ""
}

// stringsOf reads a string or a list of strings.
func stringsOf(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		var out []string
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// decideKeySubmit decides a key press or typed text that presses Enter or
// Space, by the element it lands on.
func decideKeySubmit(cu config.ComputerUse, verb string, args json.RawMessage, intent string, pr pageReader) (Decision, string, string) {
	var a map[string]any
	_ = json.Unmarshal(args, &a)
	el, where, read, named := targetElement(a, pr)
	if !named {
		where = "the focused element"
		if pr.focus != nil {
			if el, read = pr.focus(); read {
				where += " " + el.Label
			}
		}
	}
	if !read {
		return confirmed("submit", where, "this key press can submit a form or activate a control, and "+where+" could not be read from the page, so it needs confirmation")
	}
	switch {
	case activatable[el.Role]:
		return onElement(cu, verb, where, el)
	case intent == keySpace:
		return Decision{Verdict: "allow"}, verb, where
	case intent == keyEnter && el.Role == "textarea":
		return Decision{Verdict: "allow"}, verb, where
	}
	return confirmed("submit", where, "Enter in a form field submits its form, and the field does not say what the form does, so it needs confirmation. Click the form's own button instead so its label can be checked")
}
