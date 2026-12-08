package format

import (
	"fmt"
	"html"
	"strings"
	"unicode/utf8"
)

// EscapeHTML escapes the three characters Telegram's HTML parse mode treats as
// markup. Quotes need no escaping outside an attribute.
func EscapeHTML(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func escapeAttr(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

var telegramInline = dialect{
	esc:    EscapeHTML,
	bold:   func(s string) string { return "<b>" + s + "</b>" },
	italic: func(s string) string { return "<i>" + s + "</i>" },
	strike: func(s string) string { return "<s>" + s + "</s>" },
	code:   func(s string) string { return "<code>" + EscapeHTML(s) + "</code>" },
	link: func(label, url string) string {
		return `<a href="` + escapeAttr(url) + `">` + label + "</a>"
	},
}

// MarkdownToTelegramHTML converts markdown to Telegram's HTML subset: <b>, <i>,
// <s>, <code>, <pre>, <a href>, and <blockquote>. Headings become bold lines,
// bullets "•" (nested "◦", indented), tables an aligned <pre> block (or one
// line per row when too wide, see TableMaxWidth), and every other character is
// escaped, so raw HTML in the markdown shows as text.
func MarkdownToTelegramHTML(md string) string {
	return telegramBlocks(parse(md), false)
}

func telegramBlocks(blocks []block, quoted bool) string {
	var out []string
	for _, b := range blocks {
		switch b.kind {
		case blankBlock:
			out = append(out, "")
		case paraBlock:
			out = append(out, indent(b.depth)+inline(b.text, telegramInline))
		case headingBlock:
			if b.text != "" {
				out = append(out, "<b>"+inline(b.text, telegramInline)+"</b>")
			}
		case ruleBlock:
			out = append(out, rule)
		case itemBlock:
			out = append(out, indent(b.depth)+bullet(b)+" "+inline(b.text, telegramInline))
		case fenceBlock:
			if quoted {
				// Telegram does not nest a code block in a quote; keep the lines.
				out = append(out, EscapeHTML(b.code))
				continue
			}
			if lang := langRe.ReplaceAllString(b.lang, ""); lang != "" {
				out = append(out, `<pre><code class="language-`+lang+`">`+EscapeHTML(b.code)+"</code></pre>")
			} else {
				out = append(out, "<pre>"+EscapeHTML(b.code)+"</pre>")
			}
		case quoteBlock:
			if quoted {
				out = append(out, telegramBlocks(b.inner, true))
				continue
			}
			out = append(out, "<blockquote>"+telegramBlocks(b.inner, true)+"</blockquote>")
		case tableBlock:
			if !quoted {
				if t, ok := alignedTable(b.rows, func(c string) string { return inline(c, plain(EscapeHTML)) }, html.UnescapeString); ok {
					out = append(out, "<pre>"+t+"</pre>")
					continue
				}
			}
			out = append(out, flatTable(b.rows, telegramInline)...)
		}
	}
	return strings.Join(out, "\n")
}

// flatTable renders a table as one line per row: the header cells in bold, then
// each row's cells joined by " | ".
func flatTable(rows [][]string, d dialect) []string {
	var out []string
	for r, row := range rows {
		cells := make([]string, len(row))
		for c, v := range row {
			cells[c] = inline(v, d)
			if r == 0 && cells[c] != "" {
				cells[c] = d.bold(cells[c])
			}
		}
		out = append(out, strings.Join(cells, " | "))
	}
	return out
}

// TelegramPlain turns Telegram HTML back into plain text: tags dropped and
// entities decoded. It is the fallback body when Telegram refuses a part's
// markup, so the message still arrives readable instead of not at all.
func TelegramPlain(h string) string {
	var b strings.Builder
	for _, t := range tokenize(h) {
		if t.tag == "" {
			b.WriteString(t.s)
		}
	}
	return html.UnescapeString(b.String())
}

// SplitTelegramHTML splits Telegram HTML into ordered parts of at most n bytes.
// A part never ends inside a tag, an entity, or a UTF-8 rune, and stays
// balanced: tags open at the cut are closed at the end of the part and opened
// again at the start of the next, so a code block or quote split across
// messages renders in both. It prefers to cut at a blank line, then a newline,
// then a space, in the back half of a part. Each part of a multi-part message
// ends with an "(i/N)" marker so the reader can see it continues.
func SplitTelegramHTML(h string, n int) []string {
	if len(h) <= n {
		return []string{h}
	}
	// Leave room for the "\n(i/N)" marker appended below.
	budget := n - 16
	toks := tokenize(h)
	var parts []string
	var open []token // tags open at the start of the current part
	for start := 0; start < len(toks); {
		prefix := tagText(open)
		size := len(prefix)
		stack := open
		type cut struct {
			at    int
			stack []token
		}
		var line, para, space *cut
		end := start
		for ; end < len(toks); end++ {
			t := toks[end]
			next := push(stack, t)
			if end > start && size+len(t.s)+closeLen(next) > budget {
				break
			}
			if end > start && size >= budget/2 && !toks[end-1].opening() {
				switch t.s {
				case "\n":
					if toks[end-1].s == "\n" && line != nil && line.at == end-1 {
						para = line
					} else {
						line = &cut{at: end, stack: stack}
					}
				case " ":
					space = &cut{at: end, stack: stack}
				}
			}
			size += len(t.s)
			stack = next
		}
		if end == len(toks) {
			parts = append(parts, prefix+joinTok(toks[start:end])+closeTags(stack))
			break
		}
		c, skip := cut{at: end, stack: stack}, ""
		switch {
		case para != nil:
			c, skip = *para, "\n"
		case line != nil:
			c, skip = *line, "\n"
		case space != nil:
			c, skip = *space, " "
		}
		parts = append(parts, prefix+joinTok(toks[start:c.at])+closeTags(c.stack))
		// The break itself (the newlines or space cut at) is dropped, so a part
		// neither ends nor starts with it.
		start, open = c.at, c.stack
		for skip != "" && start < len(toks) && toks[start].s == skip {
			start++
		}
	}
	for i := range parts {
		parts[i] += fmt.Sprintf("\n(%d/%d)", i+1, len(parts))
	}
	return parts
}

// token is one indivisible piece of Telegram HTML: a tag, an entity, or a rune.
// tag is the lower-case tag name for a tag, "/name" for a closing tag.
type token struct {
	s   string
	tag string
}

func (t token) opening() bool { return t.tag != "" && t.tag[0] != '/' }

func tokenize(h string) []token {
	var out []token
	for i := 0; i < len(h); {
		switch h[i] {
		case '<':
			if j := strings.IndexByte(h[i:], '>'); j > 0 {
				s := h[i : i+j+1]
				out = append(out, token{s: s, tag: tagName(s)})
				i += j + 1
				continue
			}
		case '&':
			if j := strings.IndexByte(h[i:], ';'); j > 1 && j <= 10 && !strings.ContainsAny(h[i+1:i+j], " &<") {
				out = append(out, token{s: h[i : i+j+1]})
				i += j + 1
				continue
			}
		}
		_, w := utf8.DecodeRuneInString(h[i:])
		out = append(out, token{s: h[i : i+w]})
		i += w
	}
	return out
}

func tagName(s string) string {
	s = strings.TrimSuffix(strings.TrimPrefix(s, "<"), ">")
	closing := strings.HasPrefix(s, "/")
	s = strings.TrimPrefix(s, "/")
	if i := strings.IndexAny(s, " \t\n/"); i >= 0 {
		s = s[:i]
	}
	s = strings.ToLower(s)
	if s == "" {
		s = "?"
	}
	if closing {
		return "/" + s
	}
	return s
}

// push returns the open-tag stack after t. It never modifies stack in place, so
// a saved stack stays valid.
func push(stack []token, t token) []token {
	switch {
	case t.tag == "":
		return stack
	case t.tag[0] == '/':
		for i := len(stack) - 1; i >= 0; i-- {
			if "/"+stack[i].tag == t.tag {
				return stack[:i:i]
			}
		}
		return stack
	default:
		return append(stack[:len(stack):len(stack)], t)
	}
}

func closeTags(stack []token) string {
	var b strings.Builder
	for i := len(stack) - 1; i >= 0; i-- {
		b.WriteString("</" + stack[i].tag + ">")
	}
	return b.String()
}

func closeLen(stack []token) int {
	n := 0
	for _, t := range stack {
		n += len(t.tag) + 3
	}
	return n
}

func tagText(stack []token) string { return joinTok(stack) }

func joinTok(ts []token) string {
	var b strings.Builder
	for _, t := range ts {
		b.WriteString(t.s)
	}
	return b.String()
}
