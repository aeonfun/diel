package format

import (
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Rich-path polish: compact footer, host-labeled links, outcome quote, title
// emoji and bold list leads. Everything here is used by the Telegram rich path
// only; the HTML and Slack renderers never call it.

var richBareURL = regexp.MustCompile(`https?://[^\s<>"]+`)

// richLinkify splits a literal run so each bare http(s) URL becomes a url text
// labeled with its host only (the full URL stays the link target). Trailing
// sentence punctuation and an unbalanced closing bracket stay outside the link.
// An odd URL (no host, unparsable) is left as plain text.
func richLinkify(s string) []any {
	locs := richBareURL.FindAllStringIndex(s, -1)
	if locs == nil {
		return []any{s}
	}
	var out []any
	pos := 0
	for _, l := range locs {
		raw := s[l[0]:l[1]]
		for raw != "" {
			c := raw[len(raw)-1]
			if strings.IndexByte(".,;:!?'", c) >= 0 ||
				(c == ')' && strings.Count(raw, ")") > strings.Count(raw, "(")) ||
				(c == ']' && strings.Count(raw, "]") > strings.Count(raw, "[")) {
				raw = raw[:len(raw)-1]
				continue
			}
			break
		}
		u, err := url.Parse(raw)
		if err != nil || raw == "" || u.Hostname() == "" {
			continue
		}
		if l[0] > pos {
			out = append(out, s[pos:l[0]])
		}
		out = append(out, map[string]any{"type": "url", "text": u.Hostname(), "url": raw})
		pos = l[0] + len(raw)
	}
	if pos < len(s) {
		out = append(out, s[pos:])
	}
	return out
}

// richItemLead bolds the words before the first " - " or " : " of a list item
// (markdown in, markdown out). An item with no separator, an empty or very long
// lead, or a lead that already carries markdown or a link is returned as is.
func richItemLead(text string) string {
	i := -1
	for _, sep := range []string{" - ", " : "} {
		if j := strings.Index(text, sep); j >= 0 && (i < 0 || j < i) {
			i = j
		}
	}
	if i <= 0 {
		return text
	}
	lead := strings.TrimSpace(text[:i])
	if lead == "" || utf8.RuneCountInString(lead) > 100 ||
		strings.ContainsAny(lead, "*_`[]<>\\\x00\x01\x02\x03") || strings.Contains(lead, "://") {
		return text
	}
	return "**" + lead + "**" + text[i:]
}

// RichFooterBudget is the most visible characters (an emoji counts 2) the
// compacted usage line may take, so it stays on one line in a narrow chat.
const RichFooterBudget = 46

// richWidth counts visible characters: an emoji is 2, a variation selector 0.
func richWidth(s string) int {
	n := 0
	for _, r := range s {
		switch {
		case r == 0xFE0F || r == 0x200D:
		case r >= 0x2300:
			n += 2
		default:
			n++
		}
	}
	return n
}

var richKTokens = regexp.MustCompile(`^(\d{3,})\.\d+([kM])$`)

var richFooterKeys = []string{"📥", "📤", "♻️", "💵", "⏳"}

// RichCompactFooter shortens the usage footer line for the rich card and
// returns its lines: one stats line (separators and wording dropped, the tag
// emoji dropped, tokens of 100k or more without decimals, the quota as a bare
// percent) and each warning (a part starting with the warning sign) whole on
// its own line. When the stats line is wider than RichFooterBudget, items go in
// a fixed order (quota, cache, output tokens, input tokens, cost) until it
// fits; the instance name is always kept. A line with a part it does not know
// is returned as it came.
func RichCompactFooter(text string) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	var alerts []string
	named := map[string]string{}
	var name string
	for _, part := range strings.Split(text, " · ") {
		part = strings.TrimSpace(part)
		switch {
		case part == "":
		case strings.HasPrefix(part, "⚠"):
			alerts = append(alerts, part)
		case strings.HasPrefix(part, "🏷"):
			name = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(part, "🏷"), "️"))
		default:
			var key, val string
			for _, k := range richFooterKeys {
				if strings.HasPrefix(part, k) {
					key, val = k, strings.TrimSpace(strings.TrimPrefix(part, k))
				}
			}
			f := strings.Fields(val)
			if key == "" || len(f) == 0 {
				return []string{text}
			}
			val = f[0]
			switch key {
			case "📥", "📤":
				val = richKTokens.ReplaceAllString(val, "$1$2")
			case "💵":
				if len(f) > 1 && f[1] == "est" {
					val = "~" + val
				}
			case "⏳":
				val = f[len(f)-1]
			}
			named[key] = val
		}
	}
	build := func() string {
		var ps []string
		for _, k := range richFooterKeys {
			if v, ok := named[k]; ok {
				ps = append(ps, k+" "+v)
			}
		}
		if name != "" {
			ps = append(ps, name)
		}
		return strings.Join(ps, " ")
	}
	for _, drop := range []string{"⏳", "♻️", "📤", "📥", "💵"} {
		if richWidth(build()) <= RichFooterBudget {
			break
		}
		delete(named, drop)
	}
	var out []string
	if line := build(); line != "" {
		out = append(out, line)
	}
	return append(out, alerts...)
}

// RichOutcomeQuote turns the first paragraph of a card (the outcome line, after
// any leading headings) into a block quotation. Only a short paragraph that is
// followed by more blocks is quoted; anything else is returned unchanged.
func RichOutcomeQuote(b Rich) Rich {
	i := 0
	for i < len(b) && b[i]["type"] == "heading" {
		i++
	}
	if i >= len(b)-1 || b[i]["type"] != "paragraph" {
		return b
	}
	var m richMeasure
	m.walk(b[i]["text"], 0)
	if m.chars > 400 {
		return b
	}
	out := append(Rich(nil), b...)
	out[i] = map[string]any{"type": "blockquote", "blocks": []map[string]any{b[i]}}
	return out
}

var richTitleEmoji = map[string]string{
	"digest": "📰", "heartbeat": "💓", "github-monitor": "🐙", "changelog": "📝",
	"competitor-monitor": "🔭", "mention-radar": "📡", "fetch-tweets": "🐦",
	"followup-patrol": "🔁", "evolve": "🧬", "improve": "🛠️", "skill-health": "🩺",
	"memory-flush": "🧹",
}

func richHasEmoji(s string) bool {
	for _, r := range s {
		if r >= 0x2190 && r != 0xFE0F && r != 0x200D {
			return true
		}
	}
	return false
}

// RichTitleEmoji returns the emoji for a skill-named title (by its first word):
// from a small table, else a robot. It is "" when the title already has an
// emoji or is empty.
func RichTitleEmoji(title string) string {
	title = strings.TrimSpace(title)
	if title == "" || richHasEmoji(title) {
		return ""
	}
	key := strings.ToLower(title)
	if f := strings.FieldsFunc(key, func(r rune) bool { return r == ' ' || r == '·' || r == ':' }); len(f) > 0 {
		key = f[0]
	}
	if e, ok := richTitleEmoji[key]; ok {
		return e
	}
	return "🤖"
}

// RichPrefixHeading puts prefix and a space before the text of the first block
// when it is a heading with no emoji yet; otherwise it returns b as it came.
func RichPrefixHeading(b Rich, prefix string) Rich {
	if prefix == "" || len(b) == 0 || b[0]["type"] != "heading" {
		return b
	}
	var text any
	switch t := b[0]["text"].(type) {
	case string:
		if richHasEmoji(t) {
			return b
		}
		text = prefix + " " + t
	case []any:
		if len(t) > 0 {
			if s, ok := t[0].(string); ok && richHasEmoji(s) {
				return b
			}
		}
		text = append([]any{prefix + " "}, t...)
	case map[string]any:
		text = []any{prefix + " ", t}
	default:
		return b
	}
	out := append(Rich(nil), b...)
	h := map[string]any{}
	for k, v := range b[0] {
		h[k] = v
	}
	h["text"] = text
	out[0] = h
	return out
}
